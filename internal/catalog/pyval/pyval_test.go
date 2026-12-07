package pyval

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func TestStrAndTruthy(t *testing.T) {
	cases := map[string]any{
		"None": nil, "True": true, "5": 5.0, "5.5": 5.5, "1e+16": 1e16, "1e-05": 0.00001,
		"0.0001": 0.0001, "3.0": json.Number("3.0"), "7": json.Number("7"), "abc": "abc",
	}
	for want, in := range cases {
		if got := Str(in); got != want {
			t.Errorf("Str(%#v) = %q, want %q", in, got, want)
		}
	}
	for _, f := range []any{nil, "", 0.0, false, map[string]any{}, []any{}} {
		if Truthy(f) {
			t.Errorf("Truthy(%#v)", f)
		}
	}
	if Int("12") != 12 || Int(3.9) != 3 || Int(nil) != 0 {
		t.Fatal("Int")
	}
}

func TestStringHelpers(t *testing.T) {
	if Strip("\x1c a 　") != "a" || Digits("a１2-3") != "１23" || Atoi("２０٣") != 203 {
		t.Fatal("strip/digits/atoi")
	}
	if Head("日本語", 2) != "日本" || Tail("日本語", 2) != "本語" || Tail("ab", 4) != "ab" || Head("ab", 0) != "" {
		t.Fatal("head/tail")
	}
	if got := SplitLines("a\r\nb\rc\n\nd e\n"); !reflect.DeepEqual(got, []string{"a", "b", "c", "", "d", "e"}) {
		t.Fatal(got)
	}
	if FormatUTCISO(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) != "2026-01-02T03:04:05Z" ||
		FormatUTCISO(time.Date(2026, 1, 2, 3, 4, 5, 1500, time.UTC)) != "2026-01-02T03:04:05.000001Z" {
		t.Fatal("iso")
	}
}

func TestOrderedMapSort(t *testing.T) {
	o := NewOrderedMap()
	o.Set("a", map[string]any{"created_at": "1"})
	o.Set("b", map[string]any{"created_at": "2"})
	o.Set("c", map[string]any{"created_at": "1"})
	o.Set("a", map[string]any{"created_at": "1", "x": 1})
	var ids []string
	for _, m := range o.SortedBy("created_at", true) {
		for k, v := range map[string]map[string]any{"a": o.m["a"], "b": o.m["b"], "c": o.m["c"]} {
			if reflect.DeepEqual(v, m) {
				ids = append(ids, k)
			}
		}
	}
	if !reflect.DeepEqual(ids, []string{"b", "a", "c"}) {
		t.Fatal(ids)
	}
	o.Delete("b")
	if o.Len() != 2 {
		t.Fatal("delete")
	}
}
