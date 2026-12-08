package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"tasks": []any{map[string]any{"id": "a", "n": 3.0, "name": "测试 <x>"}}}
	if err := s.SaveNamed("tasks", in); err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	found, err := s.LoadNamed("tasks", &out)
	if err != nil || !found || !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip: %v %v %#v", found, err, out)
	}
	st, _ := os.Stat(filepath.Join(dir, "tasks.enc"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if found, _ := s.LoadNamed("missing", &out); found {
		t.Fatal("missing found")
	}
	if err := s.SaveNamed("Bad Name", 1); err == nil {
		t.Fatal("bad name accepted")
	}
	blob, _ := s.Seal([]byte("aad"), []byte("hello"))
	if pt, err := s.OpenSealed([]byte("aad"), blob); err != nil || string(pt) != "hello" {
		t.Fatal("seal")
	}
	if _, err := s.OpenSealed([]byte("other"), blob); err == nil {
		t.Fatal("wrong aad opened")
	}
	// Wrong password refuses to start.
	if _, err := Open(dir, "wrong password!"); !isVaultKeyErr(err) {
		t.Fatalf("expected VaultKeyError, got %v", err)
	}
	// Same password reopens and keeps the session secret.
	s2, err := Open(dir, "correct horse battery")
	if err != nil || string(s2.SessionSecret) != string(s.SessionSecret) {
		t.Fatal("reopen")
	}
	if ok, _ := s2.PurgeNamed("tasks"); !ok || s2.HasNamed("tasks") {
		t.Fatal("purge")
	}
}

func isVaultKeyErr(err error) bool {
	var v *VaultKeyError
	return errors.As(err, &v)
}

func TestWrongKeyWithoutCheckFile(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir, "password-one")
	_ = s.SaveNamed("tasks", map[string]any{"a": 1})
	_ = os.Remove(filepath.Join(dir, "vault.check"))
	if _, err := Open(dir, "password-two"); !isVaultKeyErr(err) {
		t.Fatalf("expected VaultKeyError, got %v", err)
	}
}

// TestCommittedFixture decrypts a file produced by the Python store with a throwaway password,
// so data written before the Go port keeps loading.
func TestCommittedFixture(t *testing.T) {
	src := filepath.Join("testdata", "pyvault")
	if _, err := os.Stat(src); err != nil {
		t.Skip("no fixture")
	}
	dir := t.TempDir()
	for _, n := range []string{"state.salt", "session.key", "vault.check", "tasks.enc"} {
		b, err := os.ReadFile(filepath.Join(src, n))
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(dir, n), b, 0o600)
	}
	s, err := Open(dir, "fixture-password-123")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if _, err := s.LoadNamed("tasks", &got); err != nil || got["fixture"] != "ok" {
		t.Fatalf("fixture: %v %#v", err, got)
	}
}
