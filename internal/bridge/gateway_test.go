package bridge

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/reiasu2/reims-coherence/internal/agentembed"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/ws"
)

const testToken = "test-gateway-token"

func testGateway(t *testing.T, cb Callbacks) (*Gateway, context.Context) {
	t.Helper()
	g, err := Start(agentembed.InstallOptions{Token: testToken}, cb)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := g.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	return g, ctx
}

func receive[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func TestHTTPAuthorizationAndContent(t *testing.T) {
	g, ctx := testGateway(t, Callbacks{})
	for _, path := range []string{"/install", "/agent/bundle"} {
		t.Run(path, func(t *testing.T) {
			for _, token := range []string{"", "wrong", testToken} {
				address := fmt.Sprintf("http://127.0.0.1:%d%s?token=%s", g.Port(), path, token)
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
				if err != nil {
					t.Fatal(err)
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(res.Body)
				if err := errors.Join(err, res.Body.Close()); err != nil {
					t.Fatal(err)
				}
				if token != testToken {
					if res.StatusCode != http.StatusUnauthorized {
						t.Fatalf("invalid token returned %s", res.Status)
					}
					continue
				}
				if res.StatusCode != http.StatusOK {
					t.Fatalf("correct token returned %s", res.Status)
				}
				switch path {
				case "/install":
					want := agentembed.RenderInstallScript(agentembed.InstallOptions{Host: HostForGuest, Port: g.Port(), Token: token})
					if res.Header.Get("Content-Type") != "text/plain; charset=utf-8" || string(body) != want || !strings.HasPrefix(want, "#!/bin/sh") {
						t.Fatal("unexpected installer response")
					}
				case "/agent/bundle":
					if res.Header.Get("Content-Type") != "application/gzip" {
						t.Fatal(res.Header)
					}
					reader, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := reader.Close(); err != nil {
							t.Error(err)
						}
					})
					tarball := tar.NewReader(reader)
					for {
						header, err := tarball.Next()
						if err != nil {
							t.Fatalf("Package.swift missing from bundle: %v", err)
						}
						if strings.HasSuffix(header.Name, "/Package.swift") {
							break
						}
					}
				}
			}
		})
	}
}

func TestOccupiedPort(t *testing.T) {
	if got := (Options{}).bindRetryTimeout(); got != 7*time.Second {
		t.Fatalf("default bind retry timeout = %v, want 7s", got)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	port := listener.Addr().(*net.TCPAddr).Port
	g, err := StartWithOptions(t.Context(), Options{
		InstallOptions:   agentembed.InstallOptions{Token: testToken, Port: port},
		BindRetryTimeout: 100 * time.Millisecond,
	}, Callbacks{})
	if g != nil {
		t.Cleanup(func() { _ = g.Close() })
	}
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("port %d", port)) {
		t.Fatalf("wanted a listen error naming port %d, got %v", port, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("port retry ended before the deadline: %v", err)
	}
}

func TestGatewayTakesOverReleasedLoopbackPort(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	released := make(chan error, 1)
	time.AfterFunc(time.Second, func() { released <- listener.Close() })
	g, err := Start(agentembed.InstallOptions{Port: port}, Callbacks{})
	if closeErr := <-released; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if got := g.server.Addr; got != fmt.Sprintf("127.0.0.1:%d", port) {
		t.Fatalf("gateway bound to %s", got)
	}
}

func dialAgent(t *testing.T, ctx context.Context, address string, header http.Header) *ws.Conn {
	t.Helper()
	conn, err := ws.Dial(ctx, address, header)
	if err != nil {
		t.Fatal(err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	t.Cleanup(func() { stop(); _ = conn.Close() })
	return conn
}

func writeMessage(t *testing.T, conn *ws.Conn, msg protocol.Message) {
	t.Helper()
	raw, err := protocol.EncodeMessage(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(ws.Text, raw); err != nil {
		t.Fatal(err)
	}
}

func readMessage[T protocol.Message](t *testing.T, conn *ws.Conn) T {
	t.Helper()
	op, raw, err := conn.ReadMessage()
	if err != nil || op != ws.Text {
		t.Fatalf("read agent command: opcode %d, error %v", op, err)
	}
	msg, err := protocol.DecodeMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	result, ok := msg.(T)
	if !ok {
		t.Fatalf("unexpected command %T", msg)
	}
	return result
}

func TestWebSocketAuthorizationMessagesAndReplacement(t *testing.T) {
	connected, disconnected := make(chan *Session, 2), make(chan *Session, 2)
	messages := make(chan protocol.Message, 8)
	frames := make(chan protocol.FramePacket, 1)
	g, ctx := testGateway(t, Callbacks{
		OnConnect:    func(s *Session) { connected <- s },
		OnDisconnect: func(s *Session) { disconnected <- s },
		OnMessage:    func(_ *Session, msg protocol.Message) { messages <- msg },
		OnFrame:      func(_ *Session, frame protocol.FramePacket) { frames <- frame },
	})
	address := fmt.Sprintf("ws://127.0.0.1:%d/ws", g.Port())
	for _, suffix := range []string{"", "?token=wrong"} {
		conn, err := ws.Dial(ctx, address+suffix, nil)
		if conn != nil {
			_ = conn.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "401") {
			t.Fatalf("handshake with %q: %v", suffix, err)
		}
	}
	old := dialAgent(t, ctx, address+"?token="+testToken, nil)
	first := receive(t, ctx, connected)
	writeMessage(t, old, protocol.Hello{AgentInfo: protocol.AgentInfo{HostName: "guest"}})
	if msg, ok := receive(t, ctx, messages).(*protocol.Hello); !ok || msg.HostName != "guest" {
		t.Fatalf("unexpected hello: %+v", msg)
	}
	writeMessage(t, old, protocol.CursorChanged{Cursor: "pointer"})
	if msg, ok := receive(t, ctx, messages).(*protocol.CursorChanged); !ok || msg.Cursor != "pointer" {
		t.Fatalf("unexpected cursor message: %+v", msg)
	}
	frame := protocol.FramePacket{WindowID: 42, Width: 1, Height: 1, Format: protocol.FrameFormatPNG, Payload: []byte{11}}
	if err := old.WriteMessage(ws.Binary, protocol.EncodeFrame(frame)); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, ctx, frames); got.WindowID != 42 || len(got.Payload) != 1 || got.Payload[0] != 11 {
		t.Fatalf("unexpected frame: %+v", got)
	}

	apps := make(chan *protocol.AppsSnapshot, 1)
	errs := make(chan error, 2)
	go func() {
		got, err := first.RequestApps(ctx)
		apps <- got
		errs <- err
	}()
	req := readMessage[*protocol.ListApps](t, old)
	if !req.IncludeIcons || req.RequestID == "" {
		t.Fatalf("unexpected list_apps: %+v", req)
	}
	writeMessage(t, old, protocol.AppsSnapshot{RequestID: "unrelated"})
	writeMessage(t, old, protocol.AppsSnapshot{RequestID: req.RequestID, Apps: []protocol.GuestApp{{BundleID: "app"}}})
	if err := receive(t, ctx, errs); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, ctx, apps); len(got.Apps) != 1 || got.Apps[0].BundleID != "app" {
		t.Fatalf("unexpected apps: %+v", got)
	}

	go func() { errs <- first.SendPing(ctx) }()
	ping := readMessage[*protocol.Ping](t, old)
	writeMessage(t, old, protocol.Pong{TS: ping.TS})
	if err := receive(t, ctx, errs); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := first.RequestWindows(ctx)
		errs <- err
	}()
	_ = readMessage[*protocol.ListWindows](t, old)
	current := dialAgent(t, ctx, address, http.Header{"Authorization": {"Bearer " + testToken}})
	if receive(t, ctx, disconnected) != first || receive(t, ctx, connected) == first {
		t.Fatal("replacement did not transition sessions")
	}
	if err := receive(t, ctx, errs); !errors.Is(err, ErrDisconnected) {
		t.Fatalf("pending request after replacement: %v", err)
	}
	var closeErr *ws.CloseError
	if _, _, err := old.ReadMessage(); !errors.As(err, &closeErr) || closeErr.Code != 1000 {
		t.Fatalf("old session close: %v", err)
	}
	writeMessage(t, current, protocol.WindowClosed{WindowID: 42})
	_ = receive(t, ctx, messages)
	_ = receive(t, ctx, messages)
	if msg, ok := receive(t, ctx, messages).(*protocol.WindowClosed); !ok || msg.WindowID != 42 {
		t.Fatalf("unexpected close: %+v", msg)
	}
}

func TestMatchedLaunchErrorAndCanceledRequest(t *testing.T) {
	sessions := make(chan *Session, 1)
	g, ctx := testGateway(t, Callbacks{OnConnect: func(s *Session) { sessions <- s }})
	agent := dialAgent(t, ctx, fmt.Sprintf("ws://127.0.0.1:%d/ws?token=%s", g.Port(), testToken), nil)
	s := receive(t, ctx, sessions)
	done := make(chan error, 1)
	go func() {
		_, err := s.LaunchApp(ctx, "test.app", "", nil)
		done <- err
	}()
	launch := readMessage[*protocol.LaunchApp](t, agent)
	writeMessage(t, agent, protocol.Error{RequestID: launch.RequestID, Code: "launch_failed", Message: "no such application"})
	if err := receive(t, ctx, done); err == nil || !strings.Contains(err.Error(), "launch_failed") {
		t.Fatalf("launch result: %v", err)
	}

	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_, err := s.RequestWindows(requestCtx)
		done <- err
	}()
	_ = readMessage[*protocol.ListWindows](t, agent)
	cancel()
	if err := receive(t, ctx, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: %v", err)
	}
}
