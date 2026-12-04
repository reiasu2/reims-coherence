package ws

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func connect(t *testing.T) (*Conn, *Conn) {
	t.Helper()
	accepted := make(chan *Conn, 1)
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "test" || r.Header.Get("Authorization") != "Bearer test" {
			http.Error(w, "missing test credentials", http.StatusBadRequest)
			return
		}
		server, err := Upgrade(w, r)
		if err != nil {
			t.Error(err)
		}
		accepted <- server
	}))
	t.Cleanup(httpServer.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	client, err := Dial(ctx, "ws"+strings.TrimPrefix(httpServer.URL, "http")+"/ws?token=test",
		http.Header{"Authorization": {"Bearer test"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	server := <-accepted
	t.Cleanup(func() { server.Close() })
	deadline, _ := ctx.Deadline()
	for _, conn := range []*Conn{client, server} {
		if err := conn.socket.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	return client, server
}

func TestFragmentedMessageAndControlFrames(t *testing.T) {
	client, server := connect(t)
	if err := client.writeFrame(Text, false, []byte{0xe4}); err != nil {
		t.Fatal(err)
	}
	if err := client.WriteMessage(Ping, []byte("probe")); err != nil {
		t.Fatal(err)
	}
	if err := client.writeFrame(continuation, true, []byte{0xbd, 0xa0}); err != nil {
		t.Fatal(err)
	}
	op, payload, err := server.ReadMessage()
	if err != nil || op != Text || string(payload) != "你" {
		t.Fatalf("text = %d, %q, %v", op, payload, err)
	}
	op, final, payload, err := client.readFrame(0)
	if err != nil || op != Pong || !final || string(payload) != "probe" {
		t.Fatalf("pong = %d, %t, %q, %v", op, final, payload, err)
	}
	binary := bytes.Repeat([]byte{0, 250, 255}, 25100)
	written := make(chan error, 1)
	go func() { written <- server.WriteMessage(Binary, binary) }()
	op, payload, err = client.ReadMessage()
	if err != nil || op != Binary || !bytes.Equal(payload, binary) {
		t.Fatalf("binary opcode = %d, size = %d, error = %v", op, len(payload), err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	closePayload := []byte{3, 232, 'b', 'y', 'e'}
	if err := client.WriteMessage(Close, closePayload); err != nil {
		t.Fatal(err)
	}
	for _, conn := range []*Conn{server, client} {
		_, _, err := conn.ReadMessage()
		var closed *CloseError
		if !errors.As(err, &closed) || closed.Code != 1000 || closed.Reason != "bye" {
			t.Fatalf("close = %v", err)
		}
	}
}

func TestConcurrentWrites(t *testing.T) {
	client, server := connect(t)
	const count = 12
	var wg sync.WaitGroup
	for i := range count {
		wg.Go(func() {
			payload := strings.Repeat(fmt.Sprintf("%02d", i), writeFrameBytes)
			if err := client.WriteMessage(Text, []byte(payload)); err != nil {
				t.Error(err)
			}
		})
	}
	seen := map[string]bool{}
	for range count {
		op, payload, err := server.ReadMessage()
		if err != nil || op != Text || len(payload) != writeFrameBytes*2 {
			t.Fatalf("message opcode = %d, size = %d, error = %v", op, len(payload), err)
		}
		key := string(payload[:2])
		if seen[key] || string(payload) != strings.Repeat(key, writeFrameBytes) {
			t.Fatalf("duplicate or interleaved message %q", key)
		}
		seen[key] = true
	}
	wg.Wait()
}

func TestRejectInvalidFrames(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		code uint16
	}{
		{"unmasked client frame", []byte{0x81, 0}, 1002},
		{"reserved flags", []byte{0xc1, 0x80}, 1002},
		{"reserved opcode", []byte{0x83, 0x80}, 1002},
		{"fragmented ping", []byte{0x09, 0x80}, 1002},
		{"oversized ping", []byte{0x89, 0xfe}, 1002},
		{"nonminimal length", []byte{0x82, 0xfe, 0, 125}, 1002},
		{"invalid 64-bit length", []byte{0x82, 0xff, 128, 0, 0, 0, 0, 0, 0, 0}, 1002},
		{"oversized message", []byte{0x82, 0xff, 0, 0, 0, 0, 4, 0, 0, 1}, 1009},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Conn{input: bufio.NewReader(bytes.NewReader(tc.raw))}
			_, _, _, err := c.readFrame(0)
			var closed *CloseError
			if !errors.As(err, &closed) || closed.Code != tc.code {
				t.Fatalf("close = %v", err)
			}
		})
	}
	client, server := connect(t)
	if err := client.WriteMessage(Close, []byte{0}); err == nil {
		t.Fatal("accepted incomplete close code")
	}
	if err := client.writeFrame(Text, true, []byte{0xff}); err != nil {
		t.Fatal(err)
	}
	_, _, err := server.ReadMessage()
	var closed *CloseError
	if !errors.As(err, &closed) || closed.Code != 1007 {
		t.Fatalf("invalid text close = %v", err)
	}
	op, _, payload, err := client.readFrame(0)
	if err != nil || op != Close || !bytes.Equal(payload, []byte{3, 239}) {
		t.Fatalf("error close response = %d, %v, %v", op, payload, err)
	}
}

func TestUpgradeHandshake(t *testing.T) {
	if got := acceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("accept key = %s", got)
	}
	for _, tc := range []struct {
		key, version string
		status       int
	}{
		{"bad key", "13", http.StatusBadRequest},
		{"dGhlIHNhbXBsZSBub25jZQ==", "12", http.StatusUpgradeRequired},
	} {
		req := httptest.NewRequest(http.MethodGet, "/ws", nil)
		req.Header.Set("Connection", "keep-alive, Upgrade")
		req.Header.Set("Upgrade", "WebSocket")
		req.Header.Set("Sec-WebSocket-Key", tc.key)
		req.Header.Set("Sec-WebSocket-Version", tc.version)
		res := httptest.NewRecorder()
		if _, err := Upgrade(res, req); err == nil || res.Code != tc.status {
			t.Errorf("status = %d, error = %v", res.Code, err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "websocket")
		w.Header().Set("Sec-WebSocket-Accept", "invalid")
		w.WriteHeader(http.StatusSwitchingProtocols)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil); err == nil {
		t.Fatal("accepted invalid response")
	}
}
