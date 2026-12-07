package main

import "testing"

func TestCLI(t *testing.T) {
	if run([]string{"--version"}) != 0 {
		t.Fatal("--version")
	}
	if run([]string{"debug"}) != 2 {
		t.Fatal("debug stub")
	}
	if run([]string{"--bogus"}) != 2 {
		t.Fatal("bad flag")
	}
	got := orderedJSON([]byte(`{"b":2,"a":1}`), []string{"a", "b"})
	if got != `{"a": 1, "b": 2}` {
		t.Fatal(got)
	}
}
