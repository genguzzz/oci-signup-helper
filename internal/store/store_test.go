package store

import (
	"errors"
	"os"
	"os/exec"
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

const pyWriter = `
import sys, json
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from backend.store import EncryptedStateStore
s = EncryptedStateStore(Path(sys.argv[2]), sys.argv[3])
s.save_named("tasks", {"tasks": [{"id": "t1", "name": "姓名", "n": 7}], "x": None})
Path(sys.argv[2], "sealed.bin").write_bytes(s.seal(b"card:abc", b"4111"))
`

const pyReader = `
import sys, json
from pathlib import Path
sys.path.insert(0, sys.argv[1])
from backend.store import EncryptedStateStore
s = EncryptedStateStore(Path(sys.argv[2]), sys.argv[3])
print(json.dumps(s.load_named("presets"), ensure_ascii=False, sort_keys=True))
print(s.open_sealed(b"aad2", Path(sys.argv[2], "gosealed.bin").read_bytes()).decode())
`

// pythonRepo returns a checkout of the former Python implementation (removed from this tree;
// it is in the git history before the removal commit) named by OCI_PY_REPO, or skips the test.
func pythonRepo(t *testing.T) string {
	t.Helper()
	repo := os.Getenv("OCI_PY_REPO")
	if repo == "" {
		t.Skip("OCI_PY_REPO not set (checkout of the former Python implementation)")
	}
	if _, err := os.Stat(filepath.Join(repo, "backend", "store.py")); err != nil {
		t.Skipf("OCI_PY_REPO has no backend/store.py: %v", err)
	}
	return repo
}

// TestPythonCompatibility writes with the Python store and reads with Go, then the reverse.
func TestPythonCompatibility(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	if exec.Command(py, "-c", "import cryptography").Run() != nil {
		t.Skip("python cryptography not available")
	}
	repo := pythonRepo(t)
	dir := t.TempDir()
	const pw = "throwaway-password"
	if out, err := exec.Command(py, "-c", pyWriter, repo, dir, pw).CombinedOutput(); err != nil {
		t.Fatalf("python writer: %v %s", err, out)
	}
	s, err := Open(dir, pw)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if _, err := s.LoadNamed("tasks", &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"tasks": []any{map[string]any{"id": "t1", "name": "姓名", "n": 7.0}}, "x": nil}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v", got)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "sealed.bin"))
	if pt, err := s.OpenSealed([]byte("card:abc"), raw); err != nil || string(pt) != "4111" {
		t.Fatalf("sealed: %v", err)
	}
	// Go -> Python
	_ = s.SaveNamed("presets", map[string]any{"b": []any{1, "é"}, "a": true})
	blob, _ := s.Seal([]byte("aad2"), []byte("go-sealed"))
	_ = os.WriteFile(filepath.Join(dir, "gosealed.bin"), blob, 0o600)
	out, err := exec.Command(py, "-c", pyReader, repo, dir, pw).CombinedOutput()
	if err != nil {
		t.Fatalf("python reader: %v %s", err, out)
	}
	if string(out) != "{\"a\": true, \"b\": [1, \"é\"]}\ngo-sealed\n" {
		t.Fatalf("python read %q", out)
	}
}

// TestCommittedFixture decrypts a file produced by the Python store with a throwaway password,
// so compatibility is checked even where python3/cryptography are missing.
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
