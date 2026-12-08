package engine

import (
	"crypto/rand"
	"encoding/hex"
)

// Small helpers for the map-based task, preset and run records.

// M is a JSON object record.
type M = map[string]any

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

// CopyMap returns a shallow copy of m (never nil).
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

// TokenHex returns n random bytes as hex.
func TokenHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
