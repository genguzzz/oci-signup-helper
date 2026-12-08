package server

// backend/vnc_bridge.py: WebSocket <-> unix-socket VNC bridge for per-session displays.
//
// The panel terminates the browser's WebSocket itself and relays RFB bytes to the session's
// x11vnc unix socket. There is no websockify process and no VNC TCP port, so the live view is
// reachable only through the authenticated panel.
//
// Only what noVNC needs is implemented: binary frames, ping/pong, close, and continuation
// frames (relayed as part of the byte stream).

import (
	"bufio"
	"crypto/sha1" //nolint:gosec // RFC 6455 accept key, not a security hash
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

const (
	WSGUID           = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
	MaxClientFrame   = 1 << 20
	ReadChunk        = 65536
	PollInterval     = 2 * time.Second
	PingInterval     = 30 * time.Second
	ClientIdleWindow = 75 * time.Second // the browser answers our pings; silence this long = gone
	VNCWriteTimeout  = 5 * time.Second

	OpCont   = 0x0
	OpText   = 0x1
	OpBinary = 0x2
	OpClose  = 0x8
	OpPing   = 0x9
	OpPong   = 0xA

	RFBKeyEvent     = 4
	RFBPointerEvent = 5
)

// errWSClosed is _Closed: EOF or a protocol violation.
var errWSClosed = errors.New("websocket closed")

// AcceptKey is accept_key(client_key).
func AcceptKey(clientKey string) string {
	sum := sha1.Sum([]byte(clientKey + WSGUID)) //nolint:gosec
	return base64.StdEncoding.EncodeToString(sum[:])
}

// EncodeFrame is encode_frame: a final, unmasked server frame.
func EncodeFrame(opcode byte, payload []byte) []byte {
	n := len(payload)
	var head []byte
	switch {
	case n < 126:
		head = []byte{0x80 | opcode, byte(n)}
	case n < 1<<16:
		head = []byte{0x80 | opcode, 126, 0, 0}
		binary.BigEndian.PutUint16(head[2:], uint16(n))
	default:
		head = make([]byte, 10)
		head[0], head[1] = 0x80|opcode, 127
		binary.BigEndian.PutUint64(head[2:], uint64(n))
	}
	return append(head, payload...)
}

func readExact(r io.Reader, n int) ([]byte, error) {
	buf := make([]byte, n)
	if n == 0 {
		return buf, nil
	}
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, errWSClosed
	}
	return buf, nil
}

// ReadFrame is read_frame: one client frame; errWSClosed on EOF or a protocol violation.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	h, err := readExact(r, 2)
	if err != nil {
		return 0, nil, err
	}
	opcode := h[0] & 0x0F
	length := uint64(h[1] & 0x7F)
	if h[1]&0x80 == 0 {
		return 0, nil, errWSClosed // clients must mask
	}
	switch length {
	case 126:
		b, err := readExact(r, 2)
		if err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(b))
	case 127:
		b, err := readExact(r, 8)
		if err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(b)
	}
	if length > MaxClientFrame {
		return 0, nil, errWSClosed
	}
	mask, err := readExact(r, 4)
	if err != nil {
		return 0, nil, err
	}
	data, err := readExact(r, int(length))
	if err != nil {
		return 0, nil, err
	}
	for i := range data {
		data[i] ^= mask[i%4]
	}
	return opcode, data, nil
}

// idleReader refreshes the client read deadline before every read (socket.settimeout).
type idleReader struct {
	r    io.Reader
	conn net.Conn
}

func (ir idleReader) Read(p []byte) (int, error) {
	_ = ir.conn.SetReadDeadline(time.Now().Add(ClientIdleWindow))
	return ir.r.Read(p)
}

// Relay is relay(client, reader, vnc, on_input, stopping): pump bytes both ways until either
// side closes. The 101 response must already be sent. reader is the buffered client reader
// (it may hold bytes read past the request headers).
func Relay(client net.Conn, reader *bufio.Reader, vnc net.Conn, onInput func(), stopping <-chan struct{}) {
	var sendMu sync.Mutex
	done := make(chan struct{})
	var doneOnce sync.Once
	setDone := func() { doneOnce.Do(func() { close(done) }) }
	isSet := func(c <-chan struct{}) bool {
		select {
		case <-c:
			return true
		default:
			return false
		}
	}
	send := func(opcode byte, payload []byte) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		_ = client.SetWriteDeadline(time.Now().Add(ClientIdleWindow))
		_, err := client.Write(EncodeFrame(opcode, payload))
		return err
	}

	downDone := make(chan struct{})
	go func() { // vnc-down
		defer close(downDone)
		lastPing := time.Now()
		buf := make([]byte, ReadChunk)
		defer func() {
			setDone()
			_ = send(OpClose, []byte{0x03, 0xE8}) // 1000
			// Unblocks the upstream reader (client.shutdown(SHUT_RDWR)).
			if tc, ok := client.(interface {
				CloseRead() error
				CloseWrite() error
			}); ok {
				_ = tc.CloseRead()
				_ = tc.CloseWrite()
			} else {
				_ = client.Close()
			}
		}()
		for !isSet(done) && !isSet(stopping) {
			_ = vnc.SetReadDeadline(time.Now().Add(PollInterval))
			n, err := vnc.Read(buf)
			if n > 0 {
				if send(OpBinary, buf[:n]) != nil {
					return
				}
				continue
			}
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					if time.Since(lastPing) >= PingInterval {
						if send(OpPing, nil) != nil {
							return
						}
						lastPing = time.Now()
					}
					continue
				}
				return
			}
		}
	}()

	r := idleReader{r: reader, conn: client}
	for !isSet(done) {
		opcode, payload, err := ReadFrame(r)
		if err != nil {
			break
		}
		if opcode == OpBinary || opcode == OpText || opcode == OpCont {
			if len(payload) > 0 && (payload[0] == RFBKeyEvent || payload[0] == RFBPointerEvent) && onInput != nil {
				onInput()
			}
			_ = vnc.SetWriteDeadline(time.Now().Add(VNCWriteTimeout)) // a wedged VNC server must not hang the bridge
			if _, err := vnc.Write(payload); err != nil {
				break
			}
		} else if opcode == OpPing {
			if send(OpPong, payload) != nil {
				break
			}
		} else if opcode == OpClose {
			break
		}
	}
	setDone()
	if uc, ok := vnc.(interface {
		CloseRead() error
		CloseWrite() error
	}); ok {
		_ = uc.CloseRead()
		_ = uc.CloseWrite()
	}
	select {
	case <-downDone:
	case <-time.After(PollInterval + time.Second):
	}
}
