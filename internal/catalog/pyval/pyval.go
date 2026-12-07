// Package pyval holds small helpers that reproduce Python built-in semantics (str(), truthiness,
// str.strip, \d / \s regex classes, code-point slicing, splitlines) for the ports of
// catalog.py, cards.py and resources.py, so that values decoded from JSON
// (map[string]any / []any / float64 / json.Number) behave the way they do in the Python service.
package pyval

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// IsSpace is Python str.isspace for one code point.
func IsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// IsDigit is the Python re `\d` class on str patterns (Unicode category Nd).
func IsDigit(r rune) bool { return unicode.IsDigit(r) }

// SpaceClass is a regexp character-class body matching Python's Unicode `\s`.
const SpaceClass = `\t\n\v\f\r\x1c-\x1f \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

// Strip is Python str.strip() with no arguments.
func Strip(s string) string { return strings.TrimFunc(s, IsSpace) }

// Digits is re.sub(r"\D", "", s) on a str pattern (keeps every Unicode decimal digit).
func Digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// DigitValue returns the numeric value of a Unicode decimal digit (as Python int() reads it).
func DigitValue(r rune) int {
	if r >= '0' && r <= '9' {
		return int(r - '0')
	}
	start := r
	for start > 0 && unicode.IsDigit(start-1) {
		start--
	}
	return int(r-start) % 10
}

// Atoi is int(s) for a string made only of Unicode decimal digits (callers guarantee that).
func Atoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + DigitValue(r)
	}
	return n
}

// Len is len(s) for a Python str (code points).
func Len(s string) int { return utf8.RuneCountInString(s) }

// Head is s[:n] on code points.
func Head(s string, n int) string {
	if n <= 0 {
		return ""
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// Tail is s[-n:] on code points.
func Tail(s string, n int) string {
	c := utf8.RuneCountInString(s)
	if c <= n {
		return s
	}
	skip := c - n
	i := 0
	for pos := range s {
		if i == skip {
			return s[pos:]
		}
		i++
	}
	return ""
}

// FloatRepr is Python repr(float).
func FloatRepr(f float64) string {
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddde±XX
	mant, expS, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expS)
	if exp < -4 || exp >= 16 {
		sign := "+"
		if exp < 0 {
			sign = "-"
			exp = -exp
		}
		return fmt.Sprintf("%se%s%02d", mant, sign, exp)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.ContainsAny(s, ".") {
		s += ".0"
	}
	return s
}

// Str is Python str(v) for JSON-decoded values. float64 values that are integral are rendered
// as ints because encoding/json cannot tell 5 from 5.0.
// TODO(port): a JSON literal 5.0 is "5.0" in Python but "5" here unless decoded with UseNumber.
func Str(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e16 {
			return strconv.FormatInt(int64(x), 10)
		}
		return FloatRepr(x)
	case float32:
		return Str(float64(x))
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case int32:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		s := string(x)
		if strings.ContainsAny(s, ".eE") {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return FloatRepr(f)
			}
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return strconv.FormatInt(i, 10)
		}
		return s
	case []byte:
		return fmt.Sprintf("b%q", x) // TODO(port): not exactly Python's bytes repr
	case map[string]any, []any:
		// TODO(port): Python prints the dict/list repr; JSON is close enough for these paths.
		b, _ := json.Marshal(x)
		return string(b)
	default:
		return fmt.Sprint(x)
	}
}

// Truthy is Python bool(v).
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case bool:
		return x
	case float64:
		return x != 0
	case float32:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case int32:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []byte:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case map[string]string:
		return len(x) > 0
	case []any:
		return len(x) > 0
	case []map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// Or is Python `a or b`.
func Or(a, b any) any {
	if Truthy(a) {
		return a
	}
	return b
}

// OrStr is str(v or def).
func OrStr(v any, def string) string {
	if Truthy(v) {
		return Str(v)
	}
	return def
}

// Int is int(v or 0) for JSON-ish values. Unparseable values yield 0.
// TODO(port): Python raises ValueError/TypeError on unparseable values.
func Int(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case int:
		return x
	case int64:
		return int(x)
	case int32:
		return int(x)
	case float64:
		return int(x)
	case float32:
		return int(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		f, _ := x.Float64()
		return int(f)
	case string:
		s := Strip(x)
		neg := false
		if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
			neg = s[0] == '-'
			s = s[1:]
		}
		s = strings.ReplaceAll(s, "_", "")
		if s == "" || Digits(s) != s {
			return 0
		}
		n := Atoi(s)
		if neg {
			n = -n
		}
		return n
	}
	return 0
}

// AsString returns v when it is a string, else "" (dict.get(key, "") on str-valued records).
func AsString(v any) string {
	s, _ := v.(string)
	return s
}

// AsMap returns v as map[string]any (nil when it is not a dict).
func AsMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// CopyMap is dict(m).
func CopyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// SplitLines is Python str.splitlines() (no keepends).
func SplitLines(s string) []string {
	var out []string
	start := 0
	i := 0
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			out = append(out, s[start:i])
			i += size
			start = i
			continue
		case '\r':
			out = append(out, s[start:i])
			i += size
			if i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

// UTCISO is datetime.now(timezone.utc).isoformat().replace("+00:00", "Z").
func UTCISO() string { return FormatUTCISO(time.Now()) }

// FormatUTCISO formats t like Python isoformat on an aware UTC datetime (microseconds omitted
// when zero) with a trailing Z.
func FormatUTCISO(t time.Time) string {
	t = t.UTC()
	s := t.Format("2006-01-02T15:04:05")
	if us := t.Nanosecond() / 1000; us != 0 {
		s += fmt.Sprintf(".%06d", us)
	}
	return s + "Z"
}

// OrderedMap keeps Python dict insertion order for string-keyed records.
type OrderedMap struct {
	keys []string
	m    map[string]map[string]any
}

func NewOrderedMap() *OrderedMap { return &OrderedMap{m: map[string]map[string]any{}} }

func (o *OrderedMap) Get(k string) (map[string]any, bool) {
	v, ok := o.m[k]
	return v, ok
}

// Set assigns; an existing key keeps its position.
func (o *OrderedMap) Set(k string, v map[string]any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *OrderedMap) Delete(k string) {
	if _, ok := o.m[k]; !ok {
		return
	}
	delete(o.m, k)
	for i, kk := range o.keys {
		if kk == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *OrderedMap) Clear() {
	o.keys = nil
	o.m = map[string]map[string]any{}
}

func (o *OrderedMap) Len() int { return len(o.keys) }

// Values returns the records in insertion order.
func (o *OrderedMap) Values() []map[string]any {
	out := make([]map[string]any, 0, len(o.keys))
	for _, k := range o.keys {
		out = append(out, o.m[k])
	}
	return out
}

// SortedBy is sorted(values, key=lambda x: x.get(field, ""), reverse=reverse), stable.
func (o *OrderedMap) SortedBy(field string, reverse bool) []map[string]any {
	vals := o.Values()
	key := func(m map[string]any) string {
		v, ok := m[field]
		if !ok {
			return ""
		}
		return Str(v) // TODO(port): Python raises TypeError when mixing None and str keys
	}
	sort.SliceStable(vals, func(i, j int) bool {
		if reverse {
			return key(vals[i]) > key(vals[j])
		}
		return key(vals[i]) < key(vals[j])
	})
	return vals
}
