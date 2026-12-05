package bridge

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"go/version"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reiasu2/reims-coherence/internal/protocol"
	"github.com/reiasu2/reims-coherence/internal/ws"
)

const requestTimeout = 5 * time.Second
const writeTimeout = 2 * time.Second
const dropFilesTimeout = 15 * time.Second

type Session struct {
	socket    *ws.Conn
	conn      net.Conn
	done      chan struct{}
	since     time.Time
	sessionID string

	frameMu     sync.Mutex
	frameSocket *ws.Conn

	stopOnce     sync.Once
	writeMu      sync.Mutex
	nextID       atomic.Uint64
	lastActivity atomic.Int64
	mu           sync.Mutex
	pending      map[string]chan protocol.Message
}

func newSession(socket *ws.Conn, conn net.Conn, sessionID string) *Session {
	if sessionID == "" {
		sessionID = rand.Text()
	}
	now := time.Now()
	s := &Session{
		socket: socket, conn: conn, done: make(chan struct{}), since: now.UTC(), sessionID: sessionID,
		pending: make(map[string]chan protocol.Message),
	}
	s.lastActivity.Store(now.UnixNano())
	return s
}

func (s *Session) noteActivity() {
	s.lastActivity.Store(time.Now().UnixNano())
}

func (s *Session) ConnectedSince() time.Time { return s.since }
func (s *Session) Done() <-chan struct{}     { return s.done }

func (s *Session) attachFrameConn(socket *ws.Conn) bool {
	s.frameMu.Lock()
	defer s.frameMu.Unlock()
	select {
	case <-s.done:
		return false
	default:
	}
	if s.frameSocket != nil {
		_ = s.frameSocket.Close()
	}
	s.frameSocket = socket
	return true
}

func (s *Session) detachFrameConn(socket *ws.Conn) {
	s.frameMu.Lock()
	defer s.frameMu.Unlock()
	if s.frameSocket == socket {
		s.frameSocket = nil
	}
}

func (s *Session) hasFrameConn(socket *ws.Conn) bool {
	s.frameMu.Lock()
	defer s.frameMu.Unlock()
	return s.frameSocket == socket
}

func (s *Session) stop(code uint16) {
	s.stopOnce.Do(func() {
		s.frameMu.Lock()
		close(s.done)
		if s.frameSocket != nil {
			_ = s.frameSocket.Close()
			s.frameSocket = nil
		}
		s.frameMu.Unlock()
		if code != 0 {
			s.writeMu.Lock()
			// The close frame is best effort when the peer has already left.
			if s.conn.SetWriteDeadline(time.Now().Add(time.Second)) == nil {
				_ = s.socket.WriteMessage(ws.Close, binary.BigEndian.AppendUint16(nil, code))
			}
			s.writeMu.Unlock()
		}
		_ = s.socket.Close()
	})
}

func (s *Session) heartbeat() {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	missed := 0
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if time.Since(time.Unix(0, s.lastActivity.Load())) < 10*time.Second {
				missed = 0
				continue
			}
			if err := s.SendPing(context.Background()); err != nil {
				if time.Since(time.Unix(0, s.lastActivity.Load())) < 10*time.Second {
					missed = 0
					continue
				}
				missed++
				if missed >= 2 {
					s.stop(1001)
					return
				}
				continue
			}
			missed = 0
		}
	}
}

func (s *Session) send(ctx context.Context, msg protocol.Message) error {
	return s.sendWithTimeout(ctx, msg, writeTimeout)
}

func (s *Session) sendWithTimeout(ctx context.Context, msg protocol.Message, timeout time.Duration) error {
	raw, err := protocol.EncodeMessage(msg)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	select {
	case <-s.done:
		return ErrDisconnected
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(timeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	if err := s.conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	if err := s.socket.WriteMessage(ws.Text, raw); err != nil {
		return err
	}
	return s.conn.SetWriteDeadline(time.Time{})
}

func (s *Session) requestID() string { return strconv.FormatUint(s.nextID.Add(1), 10) }

func (s *Session) register(id string) (chan protocol.Message, func()) {
	reply := make(chan protocol.Message, 1)
	s.mu.Lock()
	s.pending[id] = reply
	s.mu.Unlock()
	return reply, func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}
}

func (s *Session) deliver(msg protocol.Message) {
	var id string
	switch msg := msg.(type) {
	case *protocol.AppsSnapshot:
		id = msg.RequestID
	case *protocol.WindowsSnapshot:
		id = msg.RequestID
	case *protocol.MenuBarSnapshot:
		id = msg.RequestID
	case *protocol.CommandAckMessage:
		id = msg.RequestID
	case *protocol.Error:
		id = msg.RequestID
	case *protocol.Pong:
		id = "ping:" + strconv.FormatInt(msg.TS, 10)
	}
	s.mu.Lock()
	if reply := s.pending[id]; reply != nil {
		delete(s.pending, id)
		reply <- msg
	}
	s.mu.Unlock()
}

func (s *Session) wait(ctx context.Context, reply <-chan protocol.Message) (protocol.Message, error) {
	var msg protocol.Message
	select {
	case msg = <-reply:
	case <-s.done:
		// The reader can deliver a reply just before observing the disconnect.
		select {
		case msg = <-reply:
		default:
			return nil, ErrDisconnected
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if failure, ok := msg.(*protocol.Error); ok {
		return nil, fmt.Errorf("macOS agent %s: %s", failure.Code, failure.Message)
	}
	return msg, nil
}

func request[T protocol.Message](s *Session, ctx context.Context, id string, msg protocol.Message, timeout, writeLimit time.Duration) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, unregister := s.register(id)
	defer unregister()
	if err := s.sendWithTimeout(ctx, msg, writeLimit); err != nil {
		return zero, err
	}
	response, err := s.wait(ctx, reply)
	if err != nil {
		return zero, err
	}
	result, ok := response.(T)
	if !ok {
		return zero, fmt.Errorf("unexpected response %T for %T", response, msg)
	}
	return result, nil
}

func (s *Session) SendPing(ctx context.Context) error {
	ts := s.since.UnixNano() + int64(s.nextID.Add(1))
	_, err := request[*protocol.Pong](s, ctx, "ping:"+strconv.FormatInt(ts, 10), protocol.Ping{TS: ts}, requestTimeout, writeTimeout)
	return err
}

func (s *Session) RequestApps(ctx context.Context) (*protocol.AppsSnapshot, error) {
	id := s.requestID()
	return request[*protocol.AppsSnapshot](s, ctx, id, protocol.ListApps{RequestID: id, IncludeIcons: true}, requestTimeout, writeTimeout)
}

func (s *Session) RequestWindows(ctx context.Context) (*protocol.WindowsSnapshot, error) {
	id := s.requestID()
	return request[*protocol.WindowsSnapshot](s, ctx, id, protocol.ListWindows{RequestID: id}, requestTimeout, writeTimeout)
}

func (s *Session) RequestMenuBar(ctx context.Context, pid int32) (*protocol.MenuBarSnapshot, error) {
	id := s.requestID()
	return request[*protocol.MenuBarSnapshot](s, ctx, id, protocol.ListMenuBar{RequestID: id, PID: pid}, requestTimeout, writeTimeout)
}

func (s *Session) command(ctx context.Context, id string, msg protocol.Message, timeout, writeLimit time.Duration) (*protocol.CommandAckMessage, error) {
	ack, err := request[*protocol.CommandAckMessage](s, ctx, id, msg, timeout, writeLimit)
	if err != nil {
		return nil, err
	}
	if !ack.OK {
		return ack, fmt.Errorf("macOS agent %s: %s", ack.Code, ack.Message)
	}
	return ack, nil
}

func (s *Session) LaunchApp(ctx context.Context, bundleID, path string, args []string) (*protocol.CommandAckMessage, error) {
	id := s.requestID()
	if args == nil {
		args = []string{}
	}
	return s.command(ctx, id, protocol.LaunchApp{RequestID: id, BundleID: bundleID, Path: path, Args: args}, requestTimeout, writeTimeout)
}

func (s *Session) SubscribeWindow(ctx context.Context, windowID uint32, pid int32, targetScaleMilli int) (*protocol.CommandAckMessage, error) {
	id := s.requestID()
	return s.command(ctx, id, protocol.SubscribeWindow{
		RequestID: id, WindowID: windowID, PID: pid, FollowPopups: true, MaxFPS: 60, Format: "png",
		TargetScaleMilli: max(0, targetScaleMilli),
	}, requestTimeout, writeTimeout)
}

func (s *Session) UnsubscribeWindow(ctx context.Context, id uint32) error {
	return s.send(ctx, protocol.UnsubscribeWindow{WindowID: id})
}

func (s *Session) SendWindowVisibility(ctx context.Context, windowID uint32, pid int32, minimized bool) error {
	return s.send(ctx, protocol.WindowVisibility{WindowID: windowID, PID: pid, Minimized: minimized})
}

func SupportsFocusAck(agentVersion string) bool {
	return version.Compare("go"+agentVersion, "go0.1.1") >= 0
}

func (s *Session) FocusWindowNoWait(ctx context.Context, id uint32, pid int32) error {
	return s.send(ctx, protocol.FocusWindow{WindowID: id, PID: pid})
}

func (s *Session) FocusWindow(ctx context.Context, id uint32, pid int32) error {
	requestID := s.requestID()
	_, err := s.command(ctx, requestID, struct {
		protocol.FocusWindow
		RequestID string `json:"requestId"`
	}{FocusWindow: protocol.FocusWindow{WindowID: id, PID: pid}, RequestID: requestID}, requestTimeout, writeTimeout)
	return err
}

func (s *Session) ResizeWindow(ctx context.Context, id uint32, pid int32, width, height, targetScaleMilli int) error {
	return s.send(ctx, protocol.ResizeWindow{
		WindowID: id, PID: pid, Width: width, Height: height, TargetScaleMilli: max(0, targetScaleMilli),
	})
}

func (s *Session) CloseWindow(ctx context.Context, windowID uint32, pid int32) (*protocol.CommandAckMessage, error) {
	id := s.requestID()
	return s.command(ctx, id, protocol.CloseWindow{RequestID: id, WindowID: windowID, PID: pid}, requestTimeout, writeTimeout)
}

func (s *Session) DropFiles(ctx context.Context, windowID uint32, pid int32, dropID string, files []protocol.DroppedFile) (*protocol.CommandAckMessage, error) {
	id := s.requestID()
	msg := protocol.DropFiles{RequestID: id, WindowID: windowID, PID: pid, DropID: dropID, Files: files}
	if dropID != "" {
		return s.command(ctx, id, msg, dropTransferTimeout, writeTimeout)
	}
	return s.command(ctx, id, msg, dropFilesTimeout, dropFilesTimeout)
}

func (s *Session) PressMenuItem(ctx context.Context, pid int32, path []int) (*protocol.CommandAckMessage, error) {
	id := s.requestID()
	return s.command(ctx, id, protocol.PressMenuItem{RequestID: id, PID: pid, Path: path}, requestTimeout, writeTimeout)
}

func (s *Session) SendMouse(ctx context.Context, ev protocol.MouseEvent) error {
	return s.send(ctx, protocol.InputMouse{MouseEvent: ev})
}

func (s *Session) SendKey(ctx context.Context, ev protocol.KeyEvent) error {
	return s.send(ctx, protocol.InputKey{KeyEvent: ev})
}

func (s *Session) SendText(ctx context.Context, ev protocol.TextEvent) error {
	return s.send(ctx, protocol.InputText{TextEvent: ev})
}

func (s *Session) RequestPermissions(ctx context.Context) error {
	return s.send(ctx, protocol.RequestPermissions{})
}
