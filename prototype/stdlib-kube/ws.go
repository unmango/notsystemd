package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
)

// RFC 6455 opcodes.
const (
	opContinuation = 0x0
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// wsConn is the client half of RFC 6455, with no extensions and no text frames.
type wsConn struct {
	conn io.ReadWriteCloser
	r    *bufio.Reader
	mu   sync.Mutex // serialises writers: stdin and pong replies
}

// dialWS upgrades a GET on path to a WebSocket speaking subprotocol.
func (c *Client) dialWS(ctx context.Context, path string, q url.Values, subprotocol string) (*wsConn, error) {
	req, err := c.request(ctx, "GET", path, q, "", nil)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 16)
	rand.Read(key)
	b64 := base64.StdEncoding.EncodeToString(key)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", b64)
	req.Header.Set("Sec-WebSocket-Protocol", subprotocol)

	// Since Go 1.12 the transport hands back the connection of a 101 as a
	// writable response body.
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	conn, ok := resp.Body.(io.ReadWriteCloser)
	if resp.StatusCode != http.StatusSwitchingProtocols || !ok {
		defer resp.Body.Close()
		return nil, statusError(resp)
	}
	accept := sha1.Sum([]byte(b64 + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(accept[:]) ||
		resp.Header.Get("Sec-WebSocket-Protocol") != subprotocol {
		conn.Close()
		return nil, errors.New("websocket: handshake answered with the wrong accept key or subprotocol")
	}
	return &wsConn{conn: conn, r: bufio.NewReader(conn)}, nil
}

// write sends one unfragmented frame, masked as the RFC requires of a client.
func (w *wsConn) write(op byte, payload []byte) error {
	frame := []byte{0x80 | op}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xFFFF:
		frame = binary.BigEndian.AppendUint16(append(frame, 0x80|126), uint16(n))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, 0x80|127), uint64(n))
	}
	var mask [4]byte
	rand.Read(mask[:])
	frame = append(frame, mask[:]...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.conn.Write(frame)
	return err
}

// read returns the next whole message, answering pings and joining fragments.
// A close frame is io.EOF.
func (w *wsConn) read() ([]byte, error) {
	var message []byte
	for {
		var head [2]byte
		if _, err := io.ReadFull(w.r, head[:]); err != nil {
			return nil, err
		}
		fin, op, n := head[0]&0x80 != 0, head[0]&0x0F, uint64(head[1]&0x7F)
		switch n {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(w.r, ext[:]); err != nil {
				return nil, err
			}
			n = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(w.r, ext[:]); err != nil {
				return nil, err
			}
			n = binary.BigEndian.Uint64(ext[:])
		}
		if head[1]&0x80 != 0 {
			return nil, errors.New("websocket: server sent a masked frame")
		}
		payload := make([]byte, n)
		if _, err := io.ReadFull(w.r, payload); err != nil {
			return nil, err
		}
		switch op {
		case opPing:
			if err := w.write(opPong, payload); err != nil {
				return nil, err
			}
		case opPong:
		case opClose:
			w.write(opClose, nil)
			return nil, io.EOF
		case opBinary, opContinuation:
			message = append(message, payload...)
			if fin {
				return message, nil
			}
		default:
			return nil, errors.New("websocket: unexpected opcode")
		}
	}
}
