// Package pyval holds the text-class helpers (Unicode \d and \s classes, code-point length and
// tail, splitlines) and the insertion-ordered record map used by catalog, cards and resources.
// Generic JSON value conversion lives in internal/jsonval.
package pyval

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/genguzzz/oci-signup-helper/internal/jsonval"
)

// IsDigit is the Python re `\d` class on str patterns (Unicode category Nd).
func IsDigit(r rune) bool { return unicode.IsDigit(r) }

// SpaceClass is a regexp character-class body matching Python's Unicode `\s`.
const SpaceClass = `\t\n\v\f\r\x1c-\x1f \x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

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
		return jsonval.String(v)
	}
	sort.SliceStable(vals, func(i, j int) bool {
		if reverse {
			return key(vals[i]) > key(vals[j])
		}
		return key(vals[i]) < key(vals[j])
	})
	return vals
}
