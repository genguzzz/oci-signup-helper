package proxypool

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

func TestZZDiffPython(t *testing.T) {
	raw, err := os.ReadFile("/tmp/ppdiff/py.json")
	if err != nil {
		t.Skip()
	}
	var cases []struct {
		In  string `json:"in"`
		Out any    `json:"out"`
	}
	json.Unmarshal(raw, &cases)
	for _, c := range cases {
		var got any
		r, err := ParseSubscription(c.In)
		if err != nil {
			got = map[string]any{"error": err.Error()}
		} else {
			nodes := []any{}
			for _, n := range r.Nodes {
				nodes = append(nodes, map[string]any{"name": n.Name, "key": NodeKey(n.Outbound), "ob": n.Outbound})
			}
			got = map[string]any{"fmt": r.Fmt, "skipped": r.Skipped, "info": r.InfoNodes, "nodes": nodes}
		}
		g := normalize(t, got)
		if !reflect.DeepEqual(g, c.Out) {
			gj, _ := json.Marshal(g)
			wj, _ := json.Marshal(c.Out)
			t.Errorf("input %q\n go: %s\n py: %s", c.In, gj, wj)
		}
	}
}
