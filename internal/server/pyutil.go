package server

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/pyurl"
)

// pyJSON is json.dumps(v, ensure_ascii=False): default separators (", " and ": "), no HTML
// escaping, U+2028/U+2029 left raw.
// TODO(port): Go maps marshal with sorted keys; Python keeps dict insertion order.
func pyJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	compact := bytes.TrimRight(buf.Bytes(), "\n")
	out := make([]byte, 0, len(compact)+len(compact)/8)
	inStr := false
	for i := 0; i < len(compact); i++ {
		c := compact[i]
		if inStr {
			if c == '\\' && i+1 < len(compact) {
				if compact[i+1] == 'u' && i+5 < len(compact) {
					hex := string(compact[i+2 : i+6])
					if hex == "2028" || hex == "2029" {
						r, _ := strconv.ParseUint(hex, 16, 32)
						out = utf8.AppendRune(out, rune(r))
						i += 5
						continue
					}
				}
				out = append(out, c, compact[i+1])
				i++
				continue
			}
			if c == '"' {
				inStr = false
			}
			out = append(out, c)
			continue
		}
		switch c {
		case '"':
			inStr = true
			out = append(out, c)
		case ',':
			out = append(out, ',', ' ')
		case ':':
			out = append(out, ':', ' ')
		default:
			out = append(out, c)
		}
	}
	return out, nil
}

// truthy is Python bool(v) for JSON-decoded values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// pyStr is str(v) for JSON-decoded values (JSON integers were Python ints).
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'g', -1, 64)
	default:
		b, _ := pyJSON(v)
		// TODO(port): Python str() of a list/dict is its repr, not JSON.
		return string(b)
	}
}

// strOr is str(body.get(key) or "") (or the given default for falsy values).
func strOr(body map[string]any, key, def string) string {
	v := body[key]
	if !truthy(v) {
		return def
	}
	return pyStr(v)
}

// pyStrip is Python str.strip() (Unicode whitespace).
func pyStrip(s string) string {
	return strings.TrimFunc(s, isPySpace)
}

func isPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\v', '\f', '\r', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680,
		0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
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
