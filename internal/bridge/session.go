package bridge

import (
	"context"
	"encoding/binary"
	"fmt"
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

type Session struct {
	socket *ws.Conn
	conn   net.Conn
	done   chan struct{}
	since  time.Time

	stopOnce sync.Once
	writeMu  sync.Mutex
	nextID   atomic.Uint64
	mu       sync.Mutex
	pending  map[string]chan protocol.Message
}

func newSession(socket *ws.Conn, conn net.Conn) *Session {
	return &Session{
		socket: socket, conn: conn, done: make(chan struct{}), since: time.Now().UTC(),
		pending: make(map[string]chan protocol.Message),
	}
}

func (s *Session) ConnectedSince() time.Time { return s.since }
func (s *Session) Done() <-chan struct{}     { return s.done }

func (s *Session) stop(code uint16) {
	s.stopOnce.Do(func() {
		close(s.done)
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
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if err := s.SendPing(context.Background()); err != nil {
				s.stop(1001)
				return
			}
		}
	}
}

func (s *Session) send(ctx context.Context, msg protocol.Message) error {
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
	deadline := time.Now().Add(writeTimeout)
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
	select {
	case msg := <-reply:
		if failure, ok := msg.(*protocol.Error); ok {
			return nil, fmt.Errorf("macOS agent %s: %s", failure.Code, failure.Message)
		}
		return msg, nil
	case <-s.done:
		return nil, ErrDisconnected
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func request[T protocol.Message](s *Session, ctx context.Context, id string, msg protocol.Message) (T, error) {
	var zero T
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	reply, unregister := s.register(id)
	defer unregister()
	if err := s.send(ctx, msg); err != nil {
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
	_, err := request[*protocol.Pong](s, ctx, "ping:"+strconv.FormatInt(ts, 10), protocol.Ping{TS: ts})
	return err
}

func (s *Session) RequestApps(ctx context.Context) (*protocol.AppsSnapshot, error) {
	id := s.requestID()
	return request[*protocol.AppsSnapshot](s, ctx, id, protocol.ListApps{RequestID: id, IncludeIcons: true})
}

func (s *Session) RequestWindows(ctx context.Context) (*protocol.WindowsSnapshot, error) {
	id := s.requestID()
	return request[*protocol.WindowsSnapshot](s, ctx, id, protocol.ListWindows{RequestID: id})
}

func (s *Session) LaunchApp(ctx context.Context, bundleID, path string, args []string) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	id := s.requestID()
	launchReply, unregisterLaunch := s.register(id)
	defer unregisterLaunch()
	if args == nil {
		args = []string{}
	}
	if err := s.send(ctx, protocol.LaunchApp{RequestID: id, BundleID: bundleID, Path: path, Args: args}); err != nil {
		return err
	}

	// The agent handles commands in order and reports launch success through the next list response.
	listID := s.requestID()
	listReply, unregisterList := s.register(listID)
	defer unregisterList()
	if err := s.send(ctx, protocol.ListWindows{RequestID: listID}); err != nil {
		return err
	}
	launchResult := func(msg protocol.Message) error {
		if failure, ok := msg.(*protocol.Error); ok {
			return fmt.Errorf("macOS agent %s: %s", failure.Code, failure.Message)
		}
		return fmt.Errorf("unexpected launch response %T", msg)
	}
	select {
	case msg := <-launchReply:
		return launchResult(msg)
	case msg := <-listReply:
		select {
		case launch := <-launchReply:
			return launchResult(launch)
		default:
		}
		switch reply := msg.(type) {
		case *protocol.WindowsSnapshot:
			return nil
		case *protocol.Error:
			return fmt.Errorf("macOS agent %s: %s", reply.Code, reply.Message)
		default:
			return fmt.Errorf("unexpected response %T for list_windows", msg)
		}
	case <-s.done:
		return ErrDisconnected
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) SubscribeWindow(ctx context.Context, id uint32, pid int32) error {
	return s.send(ctx, protocol.SubscribeWindow{WindowID: id, PID: pid, FollowPopups: true, MaxFPS: 20, Format: "png"})
}

func (s *Session) UnsubscribeWindow(ctx context.Context, id uint32) error {
	return s.send(ctx, protocol.UnsubscribeWindow{WindowID: id})
}

func (s *Session) FocusWindow(ctx context.Context, id uint32, pid int32) error {
	return s.send(ctx, protocol.FocusWindow{WindowID: id, PID: pid})
}

func (s *Session) ResizeWindow(ctx context.Context, id uint32, pid int32, width, height int) error {
	return s.send(ctx, protocol.ResizeWindow{WindowID: id, PID: pid, Width: width, Height: height})
}

func (s *Session) CloseWindow(ctx context.Context, id uint32, pid int32) error {
	return s.send(ctx, protocol.CloseWindow{WindowID: id, PID: pid})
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
