package engine

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Small helpers that keep the dict-heavy Python logic readable in Go.

// M is a Python dict decoded from / encoded to JSON.
type M = map[string]any

// S is str(v or ""): nil, "", false and zero become "".
func S(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return ""
	case float64:
		if x == 0 {
			return ""
		}
		return pyFloatStr(x)
	case int:
		if x == 0 {
			return ""
		}
		return strconv.Itoa(x)
	case int64:
		if x == 0 {
			return ""
		}
		return strconv.FormatInt(x, 10)
	default:
		if !Truthy(v) {
			return ""
		}
		return fmt.Sprint(v)
	}
}

// Str is str(v) for a value known to be present (None -> "None").
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return pyFloatStr(x)
	case string:
		return x
	}
	return fmt.Sprint(v)
}

// JSON numbers decode as float64; integral values print like Python ints.
func pyFloatStr(x float64) string {
	if x == math.Trunc(x) && math.Abs(x) < 1e18 {
		return strconv.FormatInt(int64(x), 10)
	}
	return strconv.FormatFloat(x, 'g', -1, 64)
}

// Truthy is Python bool(v).
func Truthy(v any) bool {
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
	case int64:
		return x != 0
	case []any:
		return len(x) > 0
	case []M:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case M:
		return len(x) > 0
	}
	return true
}

// AsMap returns v as a dict, or nil when it is not one.
func AsMap(v any) M {
	if m, ok := v.(M); ok {
		return m
	}
	return nil
}

// AsList returns v as a list ([]any, []M or []string are accepted).
func AsList(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []M:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = m
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return nil
}

func isList(v any) bool {
	switch v.(type) {
	case []any, []M, []string:
		return true
	}
	return false
}

// CopyMap is dict(m) (shallow).
func CopyMap(m M) M {
	out := make(M, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func has(m M, k string) bool { _, ok := m[k]; return ok }

func setDefault(m M, k string, v any) {
	if _, ok := m[k]; !ok {
		m[k] = v
	}
}

// TokenHex is secrets.token_hex(n).
func TokenHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// nowFunc is swappable in tests.
var nowFunc = func() time.Time { return time.Now().UTC() }

// PyISO formats like datetime.isoformat() for an aware UTC datetime with "+00:00" -> "Z".
func PyISO(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05") + "Z"
	}
	return t.Format("2006-01-02T15:04:05") + fmt.Sprintf(".%06d", t.Nanosecond()/1000) + "Z"
}

// UtcISO is _utc_iso().
func UtcISO() string { return PyISO(nowFunc()) }

// ParseISO is datetime.fromisoformat(value.replace("Z", "+00:00")) for the formats the service writes.
func ParseISO(v any) (time.Time, bool) {
	s := S(v)
	if s == "" {
		return time.Time{}, false
	}
	s = strings.ReplaceAll(s, "Z", "+00:00")
	for _, layout := range []string{
		"2006-01-02T15:04:05.999999-07:00", "2006-01-02T15:04:05-07:00", "2006-01-02T15:04-07:00",
		"2006-01-02T15:04:05.999999", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02",
		"2006-01-02 15:04:05.999999-07:00", "2006-01-02 15:04:05-07:00", "2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
