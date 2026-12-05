package bridge

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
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

const (
	maxDropFiles        = 10
	MaxDropFileBytes    = 32 << 20
	dropTransferTimeout = 60 * time.Second
)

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
	drops     map[string]registeredDrop // Guarded by lifecycle.
	closeOnce sync.Once
	closeErr  error

	// Session transitions and callbacks are ordered, including across replacements.
	events  sync.Mutex
	current *Session
}

type registeredDrop struct {
	paths []string
	timer *time.Timer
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
	g := &Gateway{port: opts.Port, done: make(chan struct{}), cb: cb, drops: make(map[string]registeredDrop)}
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
	mux.HandleFunc("GET /agent/drop/{dropId}/{index}", requireQueryToken(g.serveDrop))
	requireWebSocketToken := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
			if !authenticated(r.URL.Query().Get("token")) &&
				!(strings.EqualFold(scheme, "Bearer") && authenticated(token)) {
				http.Error(w, "invalid gateway token", http.StatusUnauthorized)
				return
			}
			handler(w, r)
		}
	}
	mux.HandleFunc("GET /ws", requireWebSocketToken(g.serveSession))
	mux.HandleFunc("GET /ws/frames", requireWebSocketToken(g.serveFrames))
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

type DropSkipReport struct {
	TooMany     int
	Directories int
	TooLarge    int
	Unreadable  int
}

func InspectDrop(paths []string) (valid []string, files []protocol.DroppedFile, report DropSkipReport) {
	limit := min(len(paths), maxDropFiles)
	report.TooMany = len(paths) - limit
	if report.TooMany != 0 {
		log.Printf("skip %d Coherence dropped paths: exceeds the 10-file limit", report.TooMany)
	}
	paths = paths[:limit]
	valid = make([]string, 0, len(paths))
	files = make([]protocol.DroppedFile, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		switch {
		case err != nil:
			report.Unreadable++
			log.Printf("skip Coherence dropped file: %v", err)
		case !info.Mode().IsRegular():
			report.Directories++
			log.Printf("skip Coherence dropped path %q: not a regular file", path)
		case info.Size() > MaxDropFileBytes:
			report.TooLarge++
			log.Printf("skip Coherence dropped file %q: exceeds 32 MiB", path)
		default:
			valid = append(valid, path)
			files = append(files, protocol.DroppedFile{Name: filepath.Base(path), Size: info.Size()})
		}
	}
	return valid, files, report
}

func (g *Gateway) RegisterDrop(paths []string) (dropID string, files []protocol.DroppedFile, cleanup func(), err error) {
	dropID, files, _, cleanup, err = g.RegisterDropWithReport(paths)
	return
}

func (g *Gateway) RegisterDropWithReport(paths []string) (dropID string, files []protocol.DroppedFile, report DropSkipReport, cleanup func(), err error) {
	valid, files, report := InspectDrop(paths)
	if len(files) == 0 {
		return "", files, report, nil, nil
	}

	dropID = rand.Text()
	cleanup = func() {
		g.lifecycle.Lock()
		defer g.lifecycle.Unlock()
		if drop, ok := g.drops[dropID]; ok {
			drop.timer.Stop()
			delete(g.drops, dropID)
		}
	}
	g.lifecycle.Lock()
	defer g.lifecycle.Unlock()
	if g.closing {
		return "", nil, report, nil, http.ErrServerClosed
	}
	g.drops[dropID] = registeredDrop{paths: valid, timer: time.AfterFunc(dropTransferTimeout, cleanup)}
	return dropID, files, report, cleanup, nil
}

func (g *Gateway) serveDrop(w http.ResponseWriter, r *http.Request) {
	index, err := strconv.ParseUint(r.PathValue("index"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	g.lifecycle.Lock()
	drop := g.drops[r.PathValue("dropId")]
	g.lifecycle.Unlock()
	if index >= uint64(len(drop.paths)) {
		http.NotFound(w, r)
		return
	}

	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(dropTransferTimeout)); err != nil {
		log.Printf("set Coherence drop download deadline: %v", err)
		http.Error(w, "could not set drop download deadline", http.StatusInternalServerError)
		return
	}
	file, err := os.Open(drop.paths[index])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxDropFileBytes {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	if _, err := io.Copy(w, io.LimitReader(file, info.Size())); err != nil {
		log.Printf("stream Coherence dropped file: %v", err)
	}
}

func (g *Gateway) beginWebSocket(w http.ResponseWriter) bool {
	g.lifecycle.Lock()
	if g.closing {
		g.lifecycle.Unlock()
		http.Error(w, "gateway is shutting down", http.StatusServiceUnavailable)
		return false
	}
	g.handlers.Add(1)
	g.lifecycle.Unlock()
	return true
}

func (g *Gateway) serveSession(w http.ResponseWriter, r *http.Request) {
	if !g.beginWebSocket(w) {
		return
	}
	defer g.handlers.Done()

	// A frame connection can arrive as soon as the control handshake is flushed.
	g.events.Lock()
	g.lifecycle.Lock()
	closing := g.closing
	g.lifecycle.Unlock()
	if closing {
		g.events.Unlock()
		http.Error(w, "gateway is shutting down", http.StatusServiceUnavailable)
		return
	}
	socket, err := ws.Upgrade(w, r)
	if err != nil {
		g.events.Unlock()
		log.Printf("upgrade Coherence WebSocket: %v", err)
		return
	}
	s := newSession(socket, r.Context().Value(connectionKey{}).(net.Conn), r.URL.Query().Get("sessionId"))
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

func (g *Gateway) serveFrames(w http.ResponseWriter, r *http.Request) {
	if !g.beginWebSocket(w) {
		return
	}
	defer g.handlers.Done()

	g.events.Lock()
	s := g.current
	g.events.Unlock()
	if s == nil {
		http.NotFound(w, r)
		return
	}
	select {
	case <-s.Done():
		http.NotFound(w, r)
		return
	default:
	}
	if id := r.URL.Query().Get("sessionId"); id != "" && id != s.sessionID {
		http.Error(w, "frame session does not match the active control session", http.StatusConflict)
		return
	}

	socket, err := ws.Upgrade(w, r)
	if err != nil {
		log.Printf("upgrade Coherence frame WebSocket: %v", err)
		return
	}
	defer socket.Close()
	if !s.attachFrameConn(socket) {
		return
	}
	defer s.detachFrameConn(socket)

	for {
		op, raw, err := socket.ReadMessage()
		if err != nil || !s.hasFrameConn(socket) {
			return
		}
		if op == ws.Binary {
			g.dispatchFrame(s, raw)
		}
	}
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
	s.noteActivity()
	if op == ws.Binary {
		g.dispatchFrame(s, raw)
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

func (g *Gateway) dispatchFrame(s *Session, raw []byte) {
	frame, err := protocol.DecodeFrame(raw)
	if err != nil {
		log.Printf("decode Coherence frame: %v", err)
	} else if g.cb.OnFrame != nil {
		g.cb.OnFrame(s, frame)
	}
}

func (g *Gateway) Close() error {
	g.closeOnce.Do(func() {
		g.lifecycle.Lock()
		g.closing = true
		for _, drop := range g.drops {
			drop.timer.Stop()
		}
		clear(g.drops)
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
