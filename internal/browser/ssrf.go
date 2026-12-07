package browser

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/captcha"
)

var fakeIPNet = netip.MustParsePrefix("198.18.0.0/15")

// lookupHost is net.LookupHost; tests replace it.
var lookupHost = net.LookupHost

// inetAton mirrors socket.inet_aton: 1-4 dot-separated parts, each decimal, octal (leading 0)
// or hex (0x); the last part fills the remaining bytes.
func inetAton(s string) (netip.Addr, bool) {
	if s == "" {
		return netip.Addr{}, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	vals := make([]uint64, len(parts))
	for i, p := range parts {
		if p == "" {
			return netip.Addr{}, false
		}
		base := 10
		digits := p
		switch {
		case strings.HasPrefix(strings.ToLower(p), "0x"):
			base, digits = 16, p[2:]
			if digits == "" {
				digits = "0"
			}
		case len(p) > 1 && p[0] == '0':
			base, digits = 8, p[1:]
		}
		v, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		vals[i] = v
	}
	var n uint64
	switch len(vals) {
	case 1:
		n = vals[0]
	case 2:
		if vals[0] > 0xff || vals[1] > 0xffffff {
			return netip.Addr{}, false
		}
		n = vals[0]<<24 | vals[1]
	case 3:
		if vals[0] > 0xff || vals[1] > 0xff || vals[2] > 0xffff {
			return netip.Addr{}, false
		}
		n = vals[0]<<24 | vals[1]<<16 | vals[2]
	case 4:
		for _, v := range vals {
			if v > 0xff {
				return netip.Addr{}, false
			}
		}
		n = vals[0]<<24 | vals[1]<<16 | vals[2]<<8 | vals[3]
	}
	if n > 0xffffffff {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}), true
}

func unmap(ip netip.Addr) netip.Addr {
	if ip.Is4In6() {
		return ip.Unmap()
	}
	return ip
}

// ValidateDebugGotoURL validates a debug `goto` target to prevent SSRF to internal or metadata
// services (_validate_debug_goto_url).
func ValidateDebugGotoURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", errors.New("url must not contain whitespace or control characters")
	}
	for _, ch := range u {
		if ch <= 0x20 || ch == 0x7F {
			return "", errors.New("url must not contain whitespace or control characters")
		}
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return "", errors.New("url must start with http:// or https://")
	}
	host := strings.TrimRight(strings.Trim(strings.ToLower(parsed.Hostname()), "[]"), ".")
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || host == "" {
		return "", errors.New("url must start with http:// or https://")
	}
	if parsed.User != nil {
		return "", errors.New("url must not contain embedded credentials")
	}
	switch host {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0", "host.docker.internal", "gateway.docker.internal", "metadata.google.internal":
		return "", errors.New("debug goto cannot target local or metadata hosts")
	}
	if strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", errors.New("debug goto cannot target local or metadata hosts")
	}
	// Canonical IP literal and legacy IPv4 forms (127.1, 2130706433, 0x7f000001).
	ip, perr := netip.ParseAddr(host)
	ok := perr == nil
	if !ok {
		ip, ok = inetAton(host)
	}
	if ok {
		if !captcha.PyIsGlobal(unmap(ip)) {
			return "", errors.New("debug goto cannot target private or internal IPs")
		}
		return u, nil
	}
	// Single-label internal / Docker service hostnames (e.g. "mailhub").
	if !strings.Contains(host, ".") {
		return "", errors.New("debug goto requires a fully qualified public hostname")
	}
	// Resolved addresses must be public; RFC2544 fake-IP pools used by transparent proxy TUNs
	// (198.18.0.0/15) are allowed.
	addrs, err := lookupHost(host)
	if err != nil {
		addrs = nil
	}
	for _, a := range addrs {
		rip, err := netip.ParseAddr(strings.SplitN(a, "%", 2)[0])
		if err != nil {
			continue
		}
		rip = unmap(rip)
		if rip.Is4() && fakeIPNet.Contains(rip) {
			continue
		}
		if !captcha.PyIsGlobal(rip) {
			return "", errors.New("debug goto resolved to a non-public IP address")
		}
	}
	return u, nil
}
