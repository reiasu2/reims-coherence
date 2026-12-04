package ws

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
	"unicode/utf8"
)

type Opcode byte

const (
	continuation Opcode = 0x0
	Text         Opcode = 0x1
	Binary       Opcode = 0x2
	Close        Opcode = 0x8
	Ping         Opcode = 0x9
	Pong         Opcode = 0xa

	maxMessageBytes = 64 << 20
	writeFrameBytes = 64 << 10
)

type CloseError struct {
	Code   uint16
	Reason string
}

func (e *CloseError) Error() string {
	return fmt.Sprintf("WebSocket close %d: %s", e.Code, e.Reason)
}

type Conn struct {
	socket net.Conn
	input  *bufio.Reader
	client bool

	readMu    sync.Mutex
	writeMu   sync.Mutex
	sentClose bool
}

// Close closes the transport. To start a closing handshake, send a Close message first.
func (c *Conn) Close() error {
	return c.socket.Close()
}

// ReadMessage assembles one data message and handles control frames encountered along the way.
func (c *Conn) ReadMessage() (Opcode, []byte, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()

	var messageOpcode Opcode
	var message []byte
	for {
		op, final, payload, err := c.readFrame(len(message))
		if err != nil {
			if protocolErr, ok := err.(*CloseError); ok {
				return 0, nil, c.fail(protocolErr)
			}
			return 0, nil, err
		}
		switch op {
		case Ping:
			if err := c.WriteMessage(Pong, payload); err != nil && !errors.Is(err, net.ErrClosed) {
				return 0, nil, err
			}
			continue
		case Pong:
			continue
		case Close:
			code, err := closeCode(payload)
			if err != nil {
				return 0, nil, c.fail(err)
			}
			return 0, nil, c.finishClose(payload, &CloseError{Code: code, Reason: string(payload[min(len(payload), 2):])})
		case continuation:
			if messageOpcode == 0 {
				return 0, nil, c.fail(&CloseError{1002, "unexpected continuation frame"})
			}
			message = append(message, payload...)
		case Text, Binary:
			if messageOpcode != 0 {
				return 0, nil, c.fail(&CloseError{1002, "interrupted fragmented message"})
			}
			messageOpcode = op
			message = payload
		}
		if final {
			if messageOpcode == Text && !utf8.Valid(message) {
				return 0, nil, c.fail(&CloseError{1007, "invalid UTF-8 text"})
			}
			return messageOpcode, message, nil
		}
	}
}

func (c *Conn) fail(err *CloseError) error {
	return c.finishClose(binary.BigEndian.AppendUint16(nil, err.Code), err)
}

func (c *Conn) finishClose(payload []byte, err *CloseError) error {
	deadlineErr := c.socket.SetWriteDeadline(time.Now().Add(time.Second))
	writeErr := c.WriteMessage(Close, payload)
	if errors.Is(writeErr, net.ErrClosed) {
		writeErr = nil
	}
	return errors.Join(err, deadlineErr, writeErr, c.socket.Close())
}

func (c *Conn) readFrame(messageBytes int) (Opcode, bool, []byte, error) {
	var header [2]byte
	if _, err := io.ReadFull(c.input, header[:]); err != nil {
		return 0, false, nil, err
	}
	op := Opcode(header[0] & 0xf)
	final := header[0]&0x80 != 0
	masked := header[1]&0x80 != 0
	length := uint64(header[1] & 0x7f)
	if header[0]&0x70 != 0 || masked == c.client {
		return 0, false, nil, &CloseError{1002, "invalid frame flags or mask"}
	}
	switch op {
	case continuation, Text, Binary:
	case Close, Ping, Pong:
		if !final || length > 125 {
			return 0, false, nil, &CloseError{1002, "invalid control frame"}
		}
	default:
		return 0, false, nil, &CloseError{1002, "unsupported opcode"}
	}
	switch length {
	case 126:
		var size [2]byte
		if _, err := io.ReadFull(c.input, size[:]); err != nil {
			return 0, false, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(size[:]))
		if length < 126 {
			return 0, false, nil, &CloseError{1002, "non-minimal frame length"}
		}
	case 127:
		var size [8]byte
		if _, err := io.ReadFull(c.input, size[:]); err != nil {
			return 0, false, nil, err
		}
		length = binary.BigEndian.Uint64(size[:])
		if length < 65536 || length>>63 != 0 {
			return 0, false, nil, &CloseError{1002, "invalid extended frame length"}
		}
	}
	if op < Close && length > uint64(maxMessageBytes-messageBytes) {
		return 0, false, nil, &CloseError{1009, "message exceeds size limit"}
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(c.input, mask[:]); err != nil {
			return 0, false, nil, err
		}
	}
	payload := make([]byte, int(length))
	if _, err := io.ReadFull(c.input, payload); err != nil {
		return 0, false, nil, err
	}
	if masked {
		applyMask(payload, mask)
	}
	return op, final, payload, nil
}

func (c *Conn) WriteMessage(op Opcode, payload []byte) error {
	switch op {
	case Text, Binary:
		if len(payload) > maxMessageBytes {
			return &CloseError{1009, "message exceeds size limit"}
		}
		if op == Text && !utf8.Valid(payload) {
			return &CloseError{1007, "invalid UTF-8 text"}
		}
	case Close, Ping, Pong:
		if len(payload) > 125 {
			return &CloseError{1002, "control payload exceeds 125 bytes"}
		}
		if op == Close {
			if _, err := closeCode(payload); err != nil {
				return err
			}
		}
	default:
		return &CloseError{1002, "unsupported opcode"}
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.sentClose {
		return net.ErrClosed
	}
	if op == Close {
		c.sentClose = true
	}
	for len(payload) > writeFrameBytes {
		if err := c.writeFrame(op, false, payload[:writeFrameBytes]); err != nil {
			return errors.Join(err, c.socket.Close())
		}
		payload = payload[writeFrameBytes:]
		op = continuation
	}
	if err := c.writeFrame(op, true, payload); err != nil {
		return errors.Join(err, c.socket.Close())
	}
	return nil
}

func (c *Conn) writeFrame(op Opcode, final bool, payload []byte) error {
	header := make([]byte, 2, 14)
	header[0] = byte(op)
	if final {
		header[0] |= 0x80
	}
	switch {
	case len(payload) < 126:
		header[1] = byte(len(payload))
	case len(payload) < 65536:
		header[1] = 126
		header = binary.BigEndian.AppendUint16(header, uint16(len(payload)))
	default:
		header[1] = 127
		header = binary.BigEndian.AppendUint64(header, uint64(len(payload)))
	}
	if c.client {
		var mask [4]byte
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		header[1] |= 0x80
		header = append(header, mask[:]...)
	}
	raw := append(header, payload...)
	if c.client {
		applyMask(raw[len(header):], [4]byte(header[len(header)-4:]))
	}
	_, err := c.socket.Write(raw)
	return err
}

func applyMask(payload []byte, mask [4]byte) {
	for i := range payload {
		payload[i] ^= mask[i%4]
	}
}

func closeCode(payload []byte) (uint16, *CloseError) {
	if len(payload) == 0 {
		return 1005, nil
	}
	if len(payload) == 1 {
		return 0, &CloseError{1002, "incomplete close code"}
	}
	code := binary.BigEndian.Uint16(payload)
	if !((code >= 1000 && code <= 1014 && code != 1004 && code != 1005 && code != 1006) ||
		(code >= 3000 && code <= 4999)) {
		return 0, &CloseError{1002, "invalid close code"}
	}
	if !utf8.Valid(payload[2:]) {
		return 0, &CloseError{1007, "invalid UTF-8 close reason"}
	}
	return code, nil
}
