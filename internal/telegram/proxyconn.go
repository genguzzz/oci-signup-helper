package telegram

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// dialTCP is socket.create_connection((host, port), timeout).
func dialTCP(host string, port int, timeout time.Duration) (net.Conn, error) {
	return net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), timeout)
}

func recvExact(conn net.Conn, n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := io.ReadFull(conn, buf); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errors.New("unexpected EOF from SOCKS5 proxy")
		}
		return nil, err
	}
	return buf, nil
}

// idnaEncode is str.encode("idna") for the ASCII host names this service uses.
// TODO(port): non-ASCII host names are rejected instead of being punycode-encoded.
func idnaEncode(host string) ([]byte, error) {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return nil, fmt.Errorf("encoding with 'idna' codec failed: non-ASCII host name")
		}
	}
	return []byte(host), nil
}

// Socks5Connect is _socks5_connect: a minimal RFC 1928 SOCKS5 TCP connect (no-auth, remote DNS
// resolution). The returned connection has no deadline set.
func Socks5Connect(proxyHost string, proxyPort int, destHost string, destPort int, timeout time.Duration) (net.Conn, error) {
	conn, err := dialTCP(proxyHost, proxyPort, timeout)
	if err != nil {
		return nil, err
	}
	if err := socks5Handshake(conn, destHost, destPort, timeout); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func socks5Handshake(conn net.Conn, destHost string, destPort int, timeout time.Duration) error {
	_ = conn.SetDeadline(time.Now().Add(timeout))
	// Greeting: VER=5, NMETHODS=1, METHOD=0 (no auth)
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	resp, err := recvExact(conn, 2)
	if err != nil {
		return err
	}
	if !bytes.Equal(resp, []byte{0x05, 0x00}) {
		return fmt.Errorf("SOCKS5 handshake rejected: %s", pyBytesRepr(resp))
	}
	hostBytes, err := idnaEncode(destHost)
	if err != nil {
		return err
	}
	if len(hostBytes) > 255 {
		return errors.New("destination hostname too long")
	}
	// Request: VER=5, CMD=1 (CONNECT), RSV=0, ATYP=3 (DOMAINNAME)
	req := append([]byte{0x05, 0x01, 0x00, 0x03, byte(len(hostBytes))}, hostBytes...)
	req = binary.BigEndian.AppendUint16(req, uint16(destPort))
	if _, err := conn.Write(req); err != nil {
		return err
	}
	header, err := recvExact(conn, 4)
	if err != nil {
		return err
	}
	if header[0] != 5 || header[1] != 0 {
		return fmt.Errorf("SOCKS5 connect failed (reply=%d)", header[1])
	}
	switch atyp := header[3]; atyp {
	case 1:
		_, err = recvExact(conn, 4+2)
	case 3:
		var alen []byte
		if alen, err = recvExact(conn, 1); err == nil {
			_, err = recvExact(conn, int(alen[0])+2)
		}
	case 4:
		_, err = recvExact(conn, 16+2)
	default:
		err = fmt.Errorf("SOCKS5 unknown ATYP %d", atyp)
	}
	return err
}

// HTTPProxyConnect is _http_proxy_connect: a minimal HTTP CONNECT tunnel. The returned connection
// has no deadline set.
func HTTPProxyConnect(proxyHost string, proxyPort int, destHost string, destPort int, timeout time.Duration) (net.Conn, error) {
	conn, err := dialTCP(proxyHost, proxyPort, timeout)
	if err != nil {
		return nil, err
	}
	if err := httpConnect(conn, destHost, destPort, timeout); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func httpConnect(conn net.Conn, destHost string, destPort int, timeout time.Duration) error {
	_ = conn.SetDeadline(time.Now().Add(timeout))
	req := fmt.Sprintf("CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\nProxy-Connection: Keep-Alive\r\n\r\n",
		destHost, destPort, destHost, destPort)
	for i := 0; i < len(req); i++ {
		if req[i] >= 0x80 {
			return errors.New("'ascii' codec can't encode characters")
		}
	}
	if _, err := conn.Write([]byte(req)); err != nil {
		return err
	}
	var buf []byte
	chunk := make([]byte, 1024)
	for !bytes.Contains(buf, []byte("\r\n\r\n")) && len(buf) < 8192 {
		n, err := conn.Read(chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return err
		}
		if n == 0 {
			break
		}
	}
	line := buf
	if i := bytes.Index(buf, []byte("\r\n")); i >= 0 {
		line = buf[:i]
	}
	statusLine := latin1(line)
	if !strings.Contains(statusLine, " 200 ") {
		return fmt.Errorf("HTTP proxy CONNECT failed: %s", statusLine)
	}
	return nil
}

func latin1(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

// pyBytesRepr is Python's repr() of a bytes value.
func pyBytesRepr(b []byte) string {
	quote := byte('\'')
	if bytes.IndexByte(b, '\'') >= 0 && bytes.IndexByte(b, '"') < 0 {
		quote = '"'
	}
	var sb strings.Builder
	sb.WriteByte('b')
	sb.WriteByte(quote)
	for _, c := range b {
		switch {
		case c == '\\' || c == quote:
			sb.WriteByte('\\')
			sb.WriteByte(c)
		case c == '\t':
			sb.WriteString(`\t`)
		case c == '\n':
			sb.WriteString(`\n`)
		case c == '\r':
			sb.WriteString(`\r`)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&sb, `\x%02x`, c)
		default:
			sb.WriteByte(c)
		}
	}
	sb.WriteByte(quote)
	return sb.String()
}
