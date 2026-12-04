package bridge

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/reiasu2/reims-coherence/internal/agentembed"
	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/ws"
)

const HostForGuest = "10.0.2.2"

const defaultBindRetryTimeout = 7 * time.Second

const wsaAddressInUse = syscall.Errno(10048)

var ErrDisconnected = errors.New("macOS agent disconnected")

type Callbacks struct {
	OnConnect        func(*Session)
	OnDisconnect     func(*Session)
	OnMessage        func(*Session, protocol.Message)
	OnFrame          func(*Session, protocol.FramePacket)
	OnShortcutLaunch func(context.Context, protocol.ShortcutLaunch) error
}

type Options struct {
	agentembed.InstallOptions
	ListenHost       string
	BindRetryTimeout time.Duration
}

func (opts Options) bindRetryTimeout() time.Duration {
	if opts.BindRetryTimeout == 0 {
		return defaultBindRetryTimeout
	}
	return opts.BindRetryTimeout
}

type Gateway struct {
	port   int
	server *http.Server
	done   chan struct{}
	cb     Callbacks

	lifecycle sync.Mutex
	closing   bool
	handlers  sync.WaitGroup
	closeOnce sync.Once
	closeErr  error

	// Session transitions and callbacks are ordered, including across replacements.
	events  sync.Mutex
	current *Session
}

type connectionKey struct{}

func Start(opts agentembed.InstallOptions, cb Callbacks) (*Gateway, error) {
	return StartWithOptions(context.Background(), Options{InstallOptions: opts}, cb)
}

func StartWithOptions(ctx context.Context, opts Options, cb Callbacks) (*Gateway, error) {
	if opts.ListenHost == "" {
		opts.ListenHost = "127.0.0.1"
	}
	address := net.JoinHostPort(opts.ListenHost, strconv.Itoa(opts.Port))
	listenCtx, cancel := context.WithTimeout(ctx, opts.bindRetryTimeout())
	defer cancel()
	listener, err := listenGateway(listenCtx, address)
	if err != nil {
		return nil, fmt.Errorf("listen for Coherence gateway on port %d: %w", opts.Port, err)
	}
	opts.Port = listener.Addr().(*net.TCPAddr).Port
	if opts.Host == "" {
		opts.Host = HostForGuest
	}
	g := &Gateway{port: opts.Port, done: make(chan struct{}), cb: cb}
	authenticated := func(token string) bool {
		return token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(opts.Token)) == 1
	}
	requireQueryToken := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !authenticated(r.URL.Query().Get("token")) {
				http.Error(w, "invalid gateway token", http.StatusUnauthorized)
				return
			}
			handler(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /install", requireQueryToken(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if _, err := io.WriteString(w, agentembed.RenderInstallScript(opts.InstallOptions)); err != nil {
			log.Printf("write Coherence installer: %v", err)
		}
	}))
	mux.HandleFunc("GET /agent/bundle", requireQueryToken(func(w http.ResponseWriter, _ *http.Request) {
		bundle, err := agentembed.BuildBundleTarGz()
		if err != nil {
			log.Printf("build Coherence agent bundle: %v", err)
			http.Error(w, "could not build agent bundle", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		if _, err := w.Write(bundle); err != nil {
			log.Printf("write Coherence agent bundle: %v", err)
		}
	}))
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !authenticated(r.URL.Query().Get("token")) &&
			!(strings.EqualFold(scheme, "Bearer") && authenticated(token)) {
			http.Error(w, "invalid gateway token", http.StatusUnauthorized)
			return
		}
		g.serveSession(w, r)
	})
	if cb.OnShortcutLaunch != nil {
		mux.HandleFunc("POST /shortcut/launch", func(w http.ResponseWriter, r *http.Request) {
			conn := r.Context().Value(connectionKey{}).(net.Conn)
			if !conn.RemoteAddr().(*net.TCPAddr).IP.IsLoopback() ||
				!conn.LocalAddr().(*net.TCPAddr).IP.IsLoopback() {
				http.NotFound(w, r)
				return
			}
			scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			if !strings.EqualFold(scheme, "Bearer") || !authenticated(token) {
				http.Error(w, "invalid gateway token", http.StatusUnauthorized)
				return
			}
			var args protocol.ShortcutLaunch
			if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if strings.TrimSpace(args.BundleID) == "" && strings.TrimSpace(args.Path) == "" {
				http.Error(w, "bundleId or path is required", http.StatusBadRequest)
				return
			}
			if err := cb.OnShortcutLaunch(r.Context(), args); err != nil {
				status := http.StatusInternalServerError
				if errors.Is(err, ErrDisconnected) {
					status = http.StatusServiceUnavailable
				}
				http.Error(w, err.Error(), status)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
	g.server = &http.Server{
		Addr: listener.Addr().String(), Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, connectionKey{}, conn)
		},
	}
	go func() {
		defer close(g.done)
		if err := g.server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			log.Printf("serve Coherence gateway: %v", err)
		}
	}()
	return g, nil
}

func listenGateway(ctx context.Context, address string) (net.Listener, error) {
	config := net.ListenConfig{}
	for {
		listener, err := config.Listen(ctx, "tcp4", address)
		if !errors.Is(err, syscall.EADDRINUSE) &&
			!(runtime.GOOS == "windows" && errors.Is(err, wsaAddressInUse)) {
			return listener, err
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(err, ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (g *Gateway) Port() int { return g.port }

func (g *Gateway) serveSession(w http.ResponseWriter, r *http.Request) {
	g.lifecycle.Lock()
	if g.closing {
		g.lifecycle.Unlock()
		http.Error(w, "gateway is shutting down", http.StatusServiceUnavailable)
		return
	}
	g.handlers.Add(1)
	g.lifecycle.Unlock()
	defer g.handlers.Done()

	socket, err := ws.Upgrade(w, r)
	if err != nil {
		log.Printf("upgrade Coherence WebSocket: %v", err)
		return
	}
	s := newSession(socket, r.Context().Value(connectionKey{}).(net.Conn))

	g.events.Lock()
	g.lifecycle.Lock()
	closing := g.closing
	g.lifecycle.Unlock()
	if closing {
		g.events.Unlock()
		s.stop(1001)
		return
	}
	if previous := g.current; previous != nil {
		previous.stop(1000)
		g.disconnect(previous)
	}
	g.current = s
	if g.cb.OnConnect != nil {
		g.cb.OnConnect(s)
	}
	g.events.Unlock()

	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		s.heartbeat()
	}()
	for {
		op, raw, err := socket.ReadMessage()
		if err != nil {
			var closeErr *ws.CloseError
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) &&
				(!errors.As(err, &closeErr) || closeErr.Code != 1000 && closeErr.Code != 1001 && closeErr.Code != 1005) {
				log.Printf("read Coherence WebSocket: %v", err)
			}
			break
		}
		g.events.Lock()
		if g.current != s {
			g.events.Unlock()
			break
		}
		g.dispatch(s, op, raw)
		g.events.Unlock()
	}
	s.stop(0)
	g.events.Lock()
	g.disconnect(s)
	g.events.Unlock()
	<-heartbeatDone
}

func (g *Gateway) disconnect(s *Session) {
	if g.current != s {
		return
	}
	g.current = nil
	if g.cb.OnDisconnect != nil {
		g.cb.OnDisconnect(s)
	}
}

func (g *Gateway) dispatch(s *Session, op ws.Opcode, raw []byte) {
	if op == ws.Binary {
		frame, err := protocol.DecodeFrame(raw)
		if err != nil {
			log.Printf("decode Coherence frame: %v", err)
		} else if g.cb.OnFrame != nil {
			g.cb.OnFrame(s, frame)
		}
		return
	}
	msg, err := protocol.DecodeMessage(raw)
	if err != nil {
		log.Printf("decode Coherence message: %v", err)
		return
	}
	switch msg.(type) {
	case *protocol.Hello, *protocol.AppsSnapshot, *protocol.WindowsSnapshot, *protocol.WindowClosed, *protocol.CursorChanged, *protocol.Error:
		if g.cb.OnMessage != nil {
			g.cb.OnMessage(s, msg)
		}
	}
	s.deliver(msg)
}

func (g *Gateway) Close() error {
	g.closeOnce.Do(func() {
		g.lifecycle.Lock()
		g.closing = true
		g.lifecycle.Unlock()

		g.events.Lock()
		if g.current != nil {
			g.current.stop(1001)
			g.disconnect(g.current)
		}
		g.events.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		g.closeErr = g.server.Shutdown(ctx)
		if g.closeErr != nil {
			g.closeErr = errors.Join(g.closeErr, g.server.Close())
		}
		<-g.done
		g.handlers.Wait()
	})
	return g.closeErr
}
