package main

// The server half of RFC 6455, for the one socket comfyloft opens.
//
// `internal/comfy/ws.go` is a *client*, written to be a couple of hundred lines this repository
// owns outright rather than a dependency. This file is the same trade in the other direction: the
// fake has to answer that client, and the only WebSocket implementation available without a
// module-proxy fetch is the one written here. It implements the minimum the client exercises —
// the handshake, unmasked text frames out, masked frames read (to see the close and the
// feature_flags message the client sends), and pings answered. No extensions, no compression, no
// permessage-deflate: the client asks for none, so negotiating any would be a lie.

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// webSocketGUID is RFC 6455 §1.3's fixed string, folded into the accept key.
const webSocketGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// wsConn is one accepted connection.
type wsConn struct {
	conn    io.ReadWriteCloser
	br      *bufio.Reader
	writeMu sync.Mutex
	closed  bool
}

// upgrade performs the handshake. It hijacks the connection, because from here on there is no HTTP
// message to write: the response is a 101 and then frames.
func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return nil, fmt.Errorf("not a websocket upgrade request")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, fmt.Errorf("missing Sec-WebSocket-Key")
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return nil, fmt.Errorf("the response writer cannot be hijacked")
	}
	conn, buffer, err := hijacker.Hijack()
	if err != nil {
		return nil, err
	}

	sum := sha1.Sum([]byte(key + webSocketGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])

	response := strings.Join([]string{
		"HTTP/1.1 101 Switching Protocols",
		"Upgrade: websocket",
		"Connection: Upgrade",
		"Sec-WebSocket-Accept: " + accept,
		"", "",
	}, "\r\n")
	if _, err := io.WriteString(conn, response); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &wsConn{conn: conn, br: buffer.Reader}, nil
}

// writeText sends one text message. Server frames are never masked.
func (c *wsConn) writeText(payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return errors.New("the connection is closed")
	}
	return c.writeFrame(opText, payload)
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	var header []byte
	header = append(header, 0x80|opcode)

	length := len(payload)
	switch {
	case length < 126:
		header = append(header, byte(length))
	case length <= 0xffff:
		header = append(header, 126, byte(length>>8), byte(length))
	default:
		header = append(header, 127)
		var extended [8]byte
		binary.BigEndian.PutUint64(extended[:], uint64(length))
		header = append(header, extended[:]...)
	}

	if _, err := c.conn.Write(header); err != nil {
		return err
	}
	_, err := c.conn.Write(payload)
	return err
}

// readMessage returns the next message the client sends, answering pings and returning an error at
// the close frame. The fake only reads to notice that a client went away and to see the
// feature_flags message; it never needs anything the client says beyond that.
func (c *wsConn) readMessage() ([]byte, error) {
	for {
		_, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case opPing:
			if err := c.writeFrame(opPong, payload); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			// Answer the close so the client sees a clean shutdown rather than a reset.
			_ = c.writeFrame(opClose, nil)
			return nil, io.EOF
		case opText, opBinary:
			// The client's own messages are small and never fragmented, so a continuation frame
			// means a peer this fake does not need to serve.
			return payload, nil
		case opContinuation:
			continue
		default:
			continue
		}
	}
}

// readFrame reads one frame. Client frames are always masked.
func (c *wsConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var header [2]byte
	if _, err = io.ReadFull(c.br, header[:]); err != nil {
		return false, 0, nil, err
	}
	fin = header[0]&0x80 != 0
	opcode = header[0] & 0x0f
	masked := header[1]&0x80 != 0
	length := int64(header[1] & 0x7f)

	switch length {
	case 126:
		var extended [2]byte
		if _, err = io.ReadFull(c.br, extended[:]); err != nil {
			return false, 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(extended[:]))
	case 127:
		var extended [8]byte
		if _, err = io.ReadFull(c.br, extended[:]); err != nil {
			return false, 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(extended[:]))
	}
	// A control frame is at most 125 bytes and the client's own messages are small; the guard is
	// against a malformed length turning into a huge allocation, the same reason the client has one.
	if length < 0 || length > 1<<20 {
		return false, 0, nil, fmt.Errorf("websocket frame too large: %d", length)
	}

	var maskKey [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return fin, opcode, payload, nil
}

func (c *wsConn) close() {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.writeFrame(opClose, nil)
	_ = c.conn.Close()
}
