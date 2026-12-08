package server

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

// encodeJSON marshals v without HTML escaping (no trailing newline).
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// pyUnquote is urllib.parse.unquote (UTF-8, errors="replace").
func pyUnquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var raw []byte
	var out strings.Builder
	flush := func() {
		if len(raw) > 0 {
			out.WriteString(strings.ToValidUTF8(string(raw), "�"))
			raw = raw[:0]
		}
	}
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b, _ := strconv.ParseUint(s[i+1:i+3], 16, 8)
			raw = append(raw, byte(b))
			i += 3
			continue
		}
		flush()
		out.WriteByte(s[i])
		i++
	}
	flush()
	return out.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// requestPathQuery is urlparse(self.path): the raw (still percent-encoded) path, with
// ;params of the last segment removed, and the raw query.
func requestPathQuery(requestURI string) (string, string) {
	p := pyurl.Split(requestURI)
	path := p.Path
	// urlparse splits ";params" off the last path segment (scheme "" uses params).
	if strings.Contains(path, ";") {
		start := strings.LastIndex(path, "/")
		if start < 0 {
			start = 0
		}
		if i := strings.Index(path[start:], ";"); i >= 0 {
			path = path[:start+i]
		}
	}
	return path, p.Query
}

// splitNonEmpty is [p for p in s.split("/") if p].
func splitNonEmpty(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, "/") {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// singleID is the Python idiom: x = path[len(prefix):].strip("/"); "/" not in x and x.
func singleID(path, prefix string) (string, bool) {
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	id := strings.Trim(path[len(prefix):], "/")
	if id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// parseQSFirst is urllib.parse.parse_qs(query)[key][0] ("" when absent or blank).
func parseQSFirst(query, key string) string {
	for _, pair := range strings.FieldsFunc(query, func(r rune) bool { return r == '&' }) {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue // parse_qs drops fields without "=" (strict_parsing False, keep_blank_values False)
		}
		k = pyUnquote(strings.ReplaceAll(k, "+", " "))
		v = pyUnquote(strings.ReplaceAll(v, "+", " "))
		if k == key && v != "" {
			return v
		}
	}
	return ""
}
