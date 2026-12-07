package captcha_test

// Real-browser smoke test of the hCaptcha board helpers against a local challenge iframe (same
// layout as the live widget: frame=challenge URL, .task tiles with aria-pressed, .button-submit,
// h-captcha-response token). Skips without a Playwright driver or Chromium.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browser"
	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
)

const challengeHTML = `<!doctype html><html><body style="margin:0">
<div class="prompt-text">Please click each image containing a croissant</div>
<div id="grid" style="display:grid;grid-template-columns:repeat(3,100px);gap:4px">%s</div>
<div class="button-submit" role="button" style="width:120px;height:30px;background:#ddd">Next</div>
<script>
for (const t of document.querySelectorAll('.task')) t.addEventListener('click', () => {
  t.setAttribute('aria-pressed', t.getAttribute('aria-pressed') === 'true' ? 'false' : 'true'); });
document.querySelector('.button-submit').addEventListener('click', () => parent.postMessage('solved', '*'));
</script></body></html>`

const hostHTML = `<!doctype html><html><body>
<textarea name="h-captcha-response"></textarea>
<iframe id="hidden" src="/challenge#frame=challenge&id=hidden" style="position:absolute;left:-10000px;top:-10000px" width="400" height="400"></iframe>
<iframe id="open" src="/challenge#frame=challenge&id=open" width="400" height="450"></iframe>
<script>window.addEventListener('message', (e) => { if (e.data === 'solved') {
  document.querySelector('textarea').value = 'P1_' + 'x'.repeat(40); document.getElementById('open').remove(); } });</script>
</body></html>`

func findBrowser() (string, string) {
	driver := os.Getenv("SELFHOST_PW_DRIVER_DIR")
	if driver == "" {
		driver = "/usr/local/lib/python3.10/dist-packages/patchright/driver"
	}
	if _, err := os.Stat(filepath.Join(driver, "package", "cli.js")); err != nil {
		return "", ""
	}
	chrome := os.Getenv("SELFHOST_CHROMIUM_PATH")
	if chrome == "" {
		home, _ := os.UserHomeDir()
		m, _ := filepath.Glob(filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "chrome-linux*", "chrome"))
		if len(m) > 0 {
			chrome = m[len(m)-1]
		}
	}
	return driver, chrome
}

func TestRealBrowserBoardHelpers(t *testing.T) {
	if testing.Short() {
		t.Skip("real browser smoke test")
	}
	driver, chrome := findBrowser()
	if driver == "" || chrome == "" {
		t.Skip("no Playwright driver or Chromium available")
	}
	var tiles strings.Builder
	colors := []string{"#c0392b", "#27ae60", "#2980b9", "#8e44ad", "#f39c12", "#16a085", "#d35400", "#2c3e50", "#7f8c8d"}
	for i, c := range colors {
		fmt.Fprintf(&tiles, `<div class="task" aria-pressed="false" aria-label="Challenge Image %d" style="width:100px;height:100px;background:linear-gradient(45deg,%s,#fff)"></div>`, i+1, c)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/challenge", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, challengeHTML, tiles.String())
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, hostHTML)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	b, err := (&browser.PlaywrightLauncher{DriverDir: driver}).Launch(browser.LaunchOptions{Headless: true, ExecutablePath: chrome, Args: []string{"--no-sandbox"}})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	ctx, err := b.NewContext(browser.ContextOptions{ViewportWidth: 1280, ViewportHeight: 900})
	if err != nil {
		t.Fatal(err)
	}
	page, err := ctx.NewPage()
	if err != nil {
		t.Fatal(err)
	}
	if err := page.Goto(srv.URL+"/", 30_000); err != nil {
		t.Fatal(err)
	}
	var frame dom.Frame
	deadline := time.Now().Add(10 * time.Second)
	for frame == nil && time.Now().Before(deadline) {
		frame = captcha.FindOpenChallengeFrame(page)
		if frame != nil && captcha.TileCount(frame) == 0 {
			frame = nil
		}
		page.WaitForTimeout(200)
	}
	if frame == nil || !strings.Contains(frame.URL(), "id=open") {
		t.Fatalf("open challenge frame not found (hidden one must be skipped): %v", frame)
	}
	ch := captcha.ReadChallenge(frame, 1, 2*time.Second)
	if len(ch.Tiles) != 9 || ch.Grid != "3x3" || !strings.Contains(ch.Prompt, "croissant") || ch.BlankTiles != 0 {
		t.Fatalf("challenge %q %s tiles=%d blank=%d", ch.Prompt, ch.Grid, len(ch.Tiles), ch.BlankTiles)
	}
	sel := captcha.SelectTiles(frame, []int{2, 5, 9})
	if !reflect.DeepEqual(sel["selected"], []int{2, 5, 9}) {
		t.Fatal(sel)
	}
	res := captcha.Submit(frame)
	if res["accepted"] != true {
		t.Fatal(res)
	}
	if captcha.TokenLength(page) <= 20 {
		t.Fatal("token not set")
	}
}
