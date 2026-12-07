package browser

import (
	"os"
	"strings"
	"testing"
)

// pw-driver-version.txt (the patchright driver scripts/deploy_go.sh uploads) must speak the
// protocol of the playwright-go version in go.mod: same major.minor, so the launcher accepts it.
func TestPinnedDriverVersionMatchesPlaywrightGo(t *testing.T) {
	raw, err := os.ReadFile("../../pw-driver-version.txt")
	if err != nil {
		t.Fatal(err)
	}
	pinned, want := strings.TrimSpace(string(raw)), ExpectedDriverVersion()
	if want == "" || !sameMinor(pinned, want) {
		t.Fatalf("pw-driver-version.txt %q is not compatible with playwright-go's Playwright %q", pinned, want)
	}
}

func TestResolveDriverDir(t *testing.T) {
	data := t.TempDir()
	t.Setenv("SELFHOST_PW_DRIVER_DIR", "")
	if got := ResolveDriverDir(data); got != "" {
		t.Fatalf("no driver: %q", got)
	}
	if err := os.MkdirAll(data+"/pw-driver/package", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(data+"/pw-driver/package/cli.js", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveDriverDir(data); got != data+"/pw-driver" {
		t.Fatalf("data dir driver: %q", got)
	}
	t.Setenv("SELFHOST_PW_DRIVER_DIR", "/opt/drv")
	if got := ResolveDriverDir(data); got != "/opt/drv" {
		t.Fatalf("env override: %q", got)
	}
}
