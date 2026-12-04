package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	decoded, err := base64.StdEncoding.DecodeString(key)
	if r.Method != http.MethodGet || r.ProtoMajor != 1 || r.ProtoMinor < 1 ||
		!isUpgrade(r.Header) || err != nil || len(decoded) != 16 ||
		len(r.Header.Values("Sec-WebSocket-Key")) != 1 {
		http.Error(w, "invalid WebSocket upgrade", http.StatusBadRequest)
		return nil, errors.New("invalid WebSocket upgrade")
	}
	if r.Header.Get("Sec-WebSocket-Version") != "13" {
		w.Header().Set("Sec-WebSocket-Version", "13")
		http.Error(w, "unsupported WebSocket version", http.StatusUpgradeRequired)
		return nil, errors.New("unsupported WebSocket version")
	}
	socket, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "WebSocket upgrade unavailable", http.StatusInternalServerError)
		return nil, err
	}
	if err := socket.SetDeadline(time.Time{}); err != nil {
		return nil, errors.Join(err, socket.Close())
	}
	if _, err := fmt.Fprintf(buffered, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", acceptKey(key)); err != nil {
		return nil, errors.Join(err, socket.Close())
	}
	if err := buffered.Flush(); err != nil {
		return nil, errors.Join(err, socket.Close())
	}
	return &Conn{socket: socket, input: buffered.Reader}, nil
}

// Dial connects a client to the unencrypted WebSocket endpoint used by the guest protocol.
func Dial(ctx context.Context, address string, headers http.Header) (*Conn, error) {
	target, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if target.Scheme != "ws" || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return nil, errors.New("expected a ws:// URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header = make(http.Header, len(headers)+4)
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(nonce)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", key)

	port := target.Port()
	if port == "" {
		port = "80"
	}
	socket, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(target.Hostname(), port))
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { socket.Close() })
	reader := bufio.NewReader(socket)
	err = clientHandshake(socket, reader, req, key)
	stopped := stop()
	if ctx.Err() != nil {
		return nil, errors.Join(ctx.Err(), socket.Close())
	}
	if !stopped || err != nil {
		return nil, errors.Join(err, socket.Close())
	}
	return &Conn{socket: socket, input: reader, client: true}, nil
}

func clientHandshake(socket net.Conn, reader *bufio.Reader, req *http.Request, key string) error {
	if err := req.Write(socket); err != nil {
		return err
	}
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusSwitchingProtocols || !isUpgrade(res.Header) ||
		len(res.Header.Values("Sec-WebSocket-Accept")) != 1 ||
		res.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) ||
		res.Header.Get("Sec-WebSocket-Extensions") != "" || res.Header.Get("Sec-WebSocket-Protocol") != "" {
		return fmt.Errorf("invalid WebSocket handshake response: %s", res.Status)
	}
	return nil
}

func isUpgrade(header http.Header) bool {
	hasToken := func(name, token string) bool {
		for _, line := range header.Values(name) {
			for value := range strings.SplitSeq(line, ",") {
				if strings.EqualFold(strings.TrimSpace(value), token) {
					return true
				}
			}
		}
		return false
	}
	return hasToken("Connection", "upgrade") && hasToken("Upgrade", "websocket")
}

func acceptKey(key string) string {
	digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(digest[:])
}
