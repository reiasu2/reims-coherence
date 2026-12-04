package sidecar

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestBidirectionalCallsAndShutdown(t *testing.T) {
	plugin, host := net.Pipe()
	defer plugin.Close()
	defer host.Close()
	if err := host.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	srv := New(plugin, plugin)
	peer := New(host, host)
	done := make(chan error, 1)
	closing := make(chan struct{})
	go func() {
		done <- srv.Serve(func(ctx context.Context, command string, _ json.RawMessage) (any, error) {
			switch command {
			case "status":
				return srv.DataDir(), nil
			case "host":
				var result string
				err := srv.Call(ctx, "host/vm.list", struct{}{}, &result)
				return result, err
			default:
				return nil, &RPCError{Code: 10, Message: "unexpected command"}
			}
		}, func() { close(closing) })
	}()

	send := func(msg message) {
		t.Helper()
		msg.Version = "2.0"
		if err := peer.write(msg); err != nil {
			t.Fatal(err)
		}
	}
	receive := func() message {
		t.Helper()
		raw, err := readFrame(peer.input)
		if err != nil {
			t.Fatal(err)
		}
		var m message
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	send(message{ID: json.RawMessage(`"init"`), Method: "plugin/initialize", Params: json.RawMessage(`{"dataDir":"plugin-data"}`)})
	if reply := receive(); string(reply.ID) != `"init"` || string(reply.Result) != `{"pluginApi":"1.2.0","capabilities":{}}` {
		t.Fatalf("initialize: %+v", reply)
	}
	send(message{ID: json.RawMessage("101"), Method: "command/invoke", Params: json.RawMessage(`{"command":"host","args":{}}`)})
	call := receive()
	if call.Method != "host/vm.list" || len(call.ID) == 0 || string(call.Params) != "{}" {
		t.Fatalf("host call = %+v", call)
	}
	send(message{ID: json.RawMessage("102"), Method: "command/invoke", Params: json.RawMessage(`{"command":"status"}`)})
	if reply := receive(); string(reply.ID) != "102" || string(reply.Result) != `"plugin-data"` {
		t.Fatalf("status: %+v", reply)
	}
	send(message{ID: call.ID, Result: json.RawMessage(`"host result"`)})
	if reply := receive(); string(reply.ID) != "101" || string(reply.Result) != `"host result"` {
		t.Fatalf("host round-trip: %+v", reply)
	}
	send(message{ID: json.RawMessage("103"), Method: "command/invoke", Params: json.RawMessage(`{"command":"host"}`)})
	call = receive()
	send(message{ID: call.ID, Error: &RPCError{Code: 42, Message: "host error", Data: json.RawMessage(`{"reason":"test"}`)}})
	if reply := receive(); string(reply.ID) != "103" || reply.Error == nil ||
		reply.Error.Code != 42 || string(reply.Error.Data) != `{"reason":"test"}` {
		t.Fatalf("host error round-trip: %+v", reply)
	}
	send(message{Method: "unknown-notification"})
	send(message{ID: json.RawMessage("104"), Method: "unknown"})
	if reply := receive(); string(reply.ID) != "104" || reply.Error == nil || reply.Error.Code != MethodNotFound {
		t.Fatalf("unknown method: %+v", reply)
	}
	send(message{ID: json.RawMessage("105"), Method: "command/invoke", Params: json.RawMessage(`{"command":"host"}`)})
	if call := receive(); call.Method != "host/vm.list" {
		t.Fatalf("host call during shutdown test: %+v", call)
	}
	send(message{ID: json.RawMessage("106"), Method: "plugin/shutdown"})
	if reply := receive(); string(reply.ID) != "105" || reply.Error == nil {
		t.Fatalf("canceled command: %+v", reply)
	}
	if reply := receive(); string(reply.ID) != "106" || string(reply.Result) != "null" {
		t.Fatalf("shutdown: %+v", reply)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-closing
}

func TestInvalidContentLength(t *testing.T) {
	for _, frame := range []string{
		"Content-Type: application/json\r\n\r\n{}",
		"Content-Length: 2\r\nContent-Length: 2\r\n\r\n{}",
		"Content-Length: 8388609\r\n\r\n",
		"Content-Length: +2\r\n\r\n{}",
		"Content-Length: 3\r\n\r\n{}",
		"Content-Length: 1\r\n\r\n",
		"Content-Length: 2",
	} {
		if _, err := readFrame(bufio.NewReader(strings.NewReader(frame))); err == nil || err == io.EOF {
			t.Errorf("invalid frame %q returned %v", frame, err)
		}
	}
	raw, err := readFrame(bufio.NewReader(strings.NewReader("content-length: 2\r\n\r\n{}")))
	if err != nil || string(raw) != "{}" {
		t.Fatalf("frame = %s, %v", raw, err)
	}
}

func TestMalformedMessages(t *testing.T) {
	input := "Content-Length: 1\r\n\r\n{Content-Length: 2\r\n\r\n[]"
	var output strings.Builder
	srv := New(strings.NewReader(input), &output)
	if err := srv.Serve(nil, nil); err != nil {
		t.Fatal(err)
	}
	frames := bufio.NewReader(strings.NewReader(output.String()))
	for _, code := range []int{-32700, -32600} {
		raw, err := readFrame(frames)
		if err != nil {
			t.Fatal(err)
		}
		var m message
		if err := json.Unmarshal(raw, &m); err != nil || m.Error == nil || m.Error.Code != code || string(m.ID) != "null" {
			t.Fatalf("reply = %s, %v", raw, err)
		}
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestReportsCommandWriteFailure(t *testing.T) {
	want := errors.New("write failed")
	input, host := io.Pipe()
	defer input.Close()
	defer host.Close()
	srv := New(input, failingWriter{want})
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(func(context.Context, string, json.RawMessage) (any, error) {
			return true, nil
		}, nil)
	}()
	peer := New(strings.NewReader(""), host)
	if err := peer.write(message{
		Version: "2.0",
		Method:  "command/invoke",
		ID:      json.RawMessage("1"),
		Params:  json.RawMessage(`{"command":"status"}`),
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("Serve error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not report the output error")
	}
}
