package sidecar

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

const PluginAPI = "1.2.0"
const MethodNotFound = -32601
const maxFrameBytes = 8 << 20

var errFrameTooLarge = errors.New("JSON-RPC response exceeds the 8 MiB frame limit")

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (err *RPCError) Error() string { return err.Message }

type message struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type CommandHandler func(context.Context, string, json.RawMessage) (any, error)

type Server struct {
	input   *bufio.Reader
	closer  io.Closer
	output  io.Writer
	done    chan struct{}
	writeMu sync.Mutex

	mu      sync.Mutex
	dataDir string
	nextID  uint64
	pending map[string]chan message
}

func New(input io.Reader, output io.Writer) *Server {
	closer, _ := input.(io.Closer)
	return &Server{
		input:   bufio.NewReaderSize(input, 8192),
		closer:  closer,
		output:  output,
		done:    make(chan struct{}),
		pending: make(map[string]chan message),
	}
}

func (s *Server) DataDir() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dataDir
}

// Call can run inside a command handler while Serve reads responses from the host.
func (s *Server) Call(ctx context.Context, method string, params, result any) error {
	if method == "" {
		return errors.New("missing JSON-RPC method")
	}
	var raw json.RawMessage
	if params != nil {
		var err error
		raw, err = json.Marshal(params)
		if err != nil {
			return err
		}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return io.ErrClosedPipe
	default:
	}
	reply := make(chan message, 1)
	s.mu.Lock()
	s.nextID++
	id := strconv.Quote("coherence-" + strconv.FormatUint(s.nextID, 10))
	s.pending[id] = reply
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()
	if err := s.write(message{Version: "2.0", ID: json.RawMessage(id), Method: method, Params: raw}); err != nil {
		return err
	}
	select {
	case msg := <-reply:
		if msg.Error != nil {
			return msg.Error
		}
		if result != nil {
			return json.Unmarshal(msg.Result, result)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.done:
		return io.ErrClosedPipe
	}
}

// Serve handles one connection until shutdown, EOF, or a framing error.
func (s *Server) Serve(handle CommandHandler, closeWorkflow func()) error {
	return s.ServeWithInitialize(nil, handle, closeWorkflow)
}

func (s *Server) ServeWithInitialize(initialize func(context.Context, string) error, handle CommandHandler, closeWorkflow func()) error {
	ctx, cancel := context.WithCancel(context.Background())
	var invoked sync.WaitGroup
	var initialized chan struct{}
	var initializeErr error
	shutdown := sync.OnceFunc(func() {
		cancel()
		close(s.done)
		if initialized != nil {
			<-initialized
		}
		if closeWorkflow != nil {
			closeWorkflow()
		}
		invoked.Wait()
	})
	defer shutdown()

	type frame struct {
		data []byte
		err  error
	}
	frames := make(chan frame)
	next := make(chan struct{})
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-next:
			}
			data, err := readFrame(s.input)
			select {
			case frames <- frame{data, err}:
			case <-ctx.Done():
				return
			}
		}
	}()

	writeErr := make(chan error, 1)
	var reportWriteErr sync.Once
	report := func(err error) { reportWriteErr.Do(func() { writeErr <- err }) }
	for {
		select {
		case next <- struct{}{}:
		case err := <-writeErr:
			return err
		}
		var current frame
		select {
		case current = <-frames:
		case err := <-writeErr:
			// The reader can still be waiting for the next host message.
			if s.closer != nil {
				return errors.Join(err, s.closer.Close())
			}
			return err
		}
		if current.err == io.EOF {
			shutdown()
			select {
			case err := <-writeErr:
				return err
			default:
				return nil
			}
		}
		if current.err != nil {
			return current.err
		}
		if !json.Valid(current.data) {
			if err := s.respond(json.RawMessage("null"), nil, &RPCError{Code: -32700, Message: "invalid JSON"}); err != nil {
				return err
			}
			continue
		}
		var req message
		if err := json.Unmarshal(current.data, &req); err != nil || !req.valid() {
			if err := s.respond(json.RawMessage("null"), nil, &RPCError{Code: -32600, Message: "invalid JSON-RPC 2.0 message"}); err != nil {
				return err
			}
			continue
		}
		switch req.Method {
		case "":
			var id string
			if json.Unmarshal(req.ID, &id) == nil {
				s.mu.Lock()
				reply := s.pending[strconv.Quote(id)]
				delete(s.pending, strconv.Quote(id))
				s.mu.Unlock()
				if reply != nil {
					reply <- req
				}
			}
		case "plugin/initialize":
			var init struct {
				DataDir string `json:"dataDir"`
			}
			if err := json.Unmarshal(req.Params, &init); err != nil || init.DataDir == "" {
				if err := s.respond(req.ID, nil, &RPCError{Code: -32602, Message: "expected initialization dataDir"}); err != nil {
					return err
				}
				continue
			}
			s.mu.Lock()
			s.dataDir = init.DataDir
			s.mu.Unlock()
			if err := s.respond(req.ID, struct {
				PluginAPI    string   `json:"pluginApi"`
				Capabilities struct{} `json:"capabilities"`
			}{PluginAPI: PluginAPI}, nil); err != nil {
				return err
			}
			if initialize != nil && initialized == nil {
				initialized = make(chan struct{})
				go func() {
					defer close(initialized)
					initializeErr = initialize(ctx, init.DataDir)
					if initializeErr != nil && ctx.Err() == nil {
						report(initializeErr)
					}
				}()
			}
		case "plugin/shutdown":
			shutdown()
			select {
			case err := <-writeErr:
				return err
			default:
				return s.respond(req.ID, nil, nil)
			}
		case "command/invoke":
			var cmd struct {
				Command string          `json:"command"`
				Args    json.RawMessage `json:"args"`
			}
			if err := json.Unmarshal(req.Params, &cmd); err != nil || cmd.Command == "" {
				if err := s.respond(req.ID, nil, &RPCError{Code: -32602, Message: "expected command name"}); err != nil {
					return err
				}
				continue
			}
			ready := initialized
			invoked.Go(func() {
				var result any
				var err error
				if ready != nil {
					<-ready
					err = initializeErr
				} else if initialize != nil {
					err = errors.New("Coherence has not been initialized")
				}
				if err == nil {
					result, err = handle(ctx, cmd.Command, cmd.Args)
				}
				var rpcErr *RPCError
				if err != nil && !errors.As(err, &rpcErr) {
					rpcErr = &RPCError{Code: -32000, Message: err.Error()}
				}
				if err := s.respond(req.ID, result, rpcErr); err != nil {
					report(err)
				}
			})
		default:
			if err := s.respond(req.ID, nil, &RPCError{Code: MethodNotFound, Message: "method not found: " + req.Method}); err != nil {
				return err
			}
		}
	}
}

func (m message) valid() bool {
	if m.Version != "2.0" {
		return false
	}
	if len(m.ID) != 0 && !strings.ContainsRune("\"n-0123456789", rune(m.ID[0])) {
		return false
	}
	if m.Method != "" {
		return m.Result == nil && m.Error == nil
	}
	return len(m.ID) != 0 && (m.Result != nil) != (m.Error != nil)
}

func (s *Server) respond(id json.RawMessage, result any, rpcErr *RPCError) error {
	if len(id) == 0 {
		return nil
	}
	reply := message{Version: "2.0", ID: id, Error: rpcErr}
	if rpcErr == nil {
		raw, err := json.Marshal(result)
		if err != nil {
			reply.Error = &RPCError{Code: -32603, Message: err.Error()}
		} else {
			reply.Result = raw
		}
	}
	err := s.write(reply)
	if errors.Is(err, errFrameTooLarge) {
		return s.write(message{Version: "2.0", ID: id, Error: &RPCError{Code: -32603, Message: err.Error()}})
	}
	return err
}

func (s *Server) write(msg message) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(body) > maxFrameBytes {
		return errFrameTooLarge
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	frame := fmt.Appendf(nil, "Content-Length: %d\r\n\r\n", len(body))
	frame = append(frame, body...)
	n, err := s.output.Write(frame)
	if err == nil && n != len(frame) {
		return io.ErrShortWrite
	}
	return err
}

func readFrame(in *bufio.Reader) ([]byte, error) {
	size := 0
	for lines := 0; lines < 64; lines++ {
		line, err := in.ReadSlice('\n')
		if err != nil {
			if err == io.EOF && (lines > 0 || len(line) > 0) {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		header := strings.TrimSpace(string(line))
		if header == "" {
			if size == 0 {
				return nil, errors.New("missing Content-Length header")
			}
			body := make([]byte, size)
			if _, err := io.ReadFull(in, body); err != nil {
				if err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return nil, fmt.Errorf("read JSON-RPC body: %w", err)
			}
			return body, nil
		}
		if name, value, ok := strings.Cut(header, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 32)
			if err != nil || n == 0 || n > maxFrameBytes || size != 0 {
				return nil, errors.New("invalid Content-Length header")
			}
			size = int(n)
		}
	}
	return nil, errors.New("too many JSON-RPC headers")
}
