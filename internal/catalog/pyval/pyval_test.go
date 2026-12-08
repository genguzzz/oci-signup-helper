package pyval

import (
	"reflect"
	"testing"
)

func TestStringHelpers(t *testing.T) {
	if Digits("a１2-3") != "１23" || Atoi("２０٣") != 203 {
		t.Fatal("digits/atoi")
	}
	if Tail("日本語", 2) != "本語" || Tail("ab", 4) != "ab" {
		t.Fatal("tail")
	}
	if got := SplitLines("a\r\nb\rc\n\nd e\n"); !reflect.DeepEqual(got, []string{"a", "b", "c", "", "d", "e"}) {
		t.Fatal(got)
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
