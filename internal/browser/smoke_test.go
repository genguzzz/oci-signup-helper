package browser

// Real-browser smoke test: drives the full 6-stage flow against a local fake signup site served by
// httptest, through playwright-go and the patchright driver. Skips when no driver or Chromium is
// available. Pairing verified locally: github.com/mxschmitt/playwright-go v0.6201.1 (Playwright
// 1.62.1) with the patchright 1.62.2 driver (same-minor overlay) and Chromium from
// ms-playwright/chromium-1228. Production pairs playwright-go v0.6401.x with the patchright driver
// of Playwright 1.64.
//
// Env: SELFHOST_PW_DRIVER_DIR (driver dir), SELFHOST_CHROMIUM_PATH (browser binary).

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const localPatchrightDriver = "/usr/local/lib/python3.10/dist-packages/patchright/driver"

func smokeDriverDir() string {
	if d := os.Getenv("SELFHOST_PW_DRIVER_DIR"); d != "" {
		return d
	}
	if fileExists(filepath.Join(localPatchrightDriver, "package", "cli.js")) {
		return localPatchrightDriver
	}
	return ""
}

func smokeChromium() string {
	if p := os.Getenv("SELFHOST_CHROMIUM_PATH"); p != "" && fileExists(p) {
		return p
	}
	home, _ := os.UserHomeDir()
	matches, _ := filepath.Glob(filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "chrome-linux*", "chrome"))
	if len(matches) > 0 {
		return matches[len(matches)-1]
	}
	return ""
}

const smokeSignup = `<!doctype html><html><head><title>Sign up</title><style>
.x-menu{display:none}.x-menu.open{display:block} .opt{padding:4px;cursor:pointer}
.trap{position:absolute;left:-9999px}</style></head><body>
<form onsubmit="return false"><h2>Create your account</h2>
<div class="css-a1-control" id="ctrl" style="border:1px solid #888;width:300px;height:30px">
  <div class="css-b2-singleValue" id="sv"></div>
  <input id="react-select-2-input" aria-describedby="country-info-msg" style="width:10px">
</div>
<div class="x-menu" id="menu">
  <div class="opt" id="react-select-2-option-0">Canada</div>
  <div class="opt" id="react-select-2-option-1">United States</div>
</div>
<p><input id="firstName"></p><p><input id="lastName"></p><p><input id="email"></p>
<input class="trap" id="fn_signup_trap"><input class="trap" id="ln_signup_trap">
<textarea name="h-captcha-response" style="display:none">tok_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx</textarea>
<button id="verifyMyEmail" type="button">Verify my email</button>
</form><script>
document.getElementById('ctrl').addEventListener('click', () => document.getElementById('menu').classList.add('open'));
for (const o of document.querySelectorAll('.opt')) o.addEventListener('click', () => {
  document.getElementById('sv').textContent = o.textContent; document.getElementById('menu').classList.remove('open'); });
document.getElementById('verifyMyEmail').addEventListener('click', (e) => { e.target.disabled = true; fetch('/api/verify-email', {method: 'POST'}); });
</script></body></html>`

const smokeAccount = `<!doctype html><html><body><form onsubmit="return false"><h2>Account</h2>
<p><input name="password" type="password"></p><p><input name="matchPassword" type="password"></p>
<label><input type="radio" name="t" id="individual-customer-radio"> Individual</label>
<label><input type="radio" name="t" id="corporate-customer-radio"> Corporate</label>
<p><input id="accountNameInput"></p>
<div class="css-c-control" id="rctrl" style="border:1px solid #888;width:300px;height:30px"><div class="css-d-singleValue" id="rsv"></div>
<input id="react-select-3-input" style="width:80px"></div>
<div id="rmenu" style="display:none"><div class="css-e-option" id="r0">US West (San Jose)</div></div>
<label><input type="checkbox" id="ack"> I understand the home region cannot be changed</label>
<button type="button" id="cont">Continue</button></form><script>
document.getElementById('rctrl').addEventListener('click', () => document.getElementById('rmenu').style.display = 'block');
document.getElementById('r0').addEventListener('click', () => { document.getElementById('rsv').textContent = 'US West (San Jose)'; document.getElementById('rmenu').style.display = 'none'; });
document.getElementById('cont').addEventListener('click', () => {
  const ok = document.querySelector("input[name=password]").value.length > 0 && document.getElementById('ack').checked;
  if (ok) location.href = '/address';
});
</script></body></html>`

const smokeAddress = `<!doctype html><html><body><form onsubmit="return false"><h2>Address</h2>
<p><input id="address1"></p><p><input id="address2"></p><p><input id="city"></p>
<div class="css-f-control" id="sctrl" style="border:1px solid #888;width:300px;height:30px"><input id="react-select-4-input" style="width:80px"></div>
<div id="smenu" style="display:none"><div class="css-g-option" id="s0">Montana</div></div>
<p><input id="postalcode"></p><p><input id="county"></p><p><input id="phoneNumber"></p>
<button type="button" id="cont">Continue</button></form><script>
document.getElementById('sctrl').addEventListener('click', () => document.getElementById('smenu').style.display = 'block');
document.getElementById('s0').addEventListener('click', () => document.getElementById('smenu').style.display = 'none');
document.getElementById('cont').addEventListener('click', () => { location.href = '/payment'; });
</script></body></html>`

const smokePayment = `<!doctype html><html><body><h2>Payment</h2>
<button type="button" id="add">Add payment verification method</button>
<div id="modal"></div>
<label id="agreeLabel" style="display:none"><input type="checkbox" id="agree"> I agree to the terms</label>
<button type="button" id="startMyTrialBtn" disabled style="display:none">Start my free trial</button>
<script>
document.getElementById('add').addEventListener('click', () => {
  document.getElementById('modal').innerHTML = '<iframe id="pay" src="/paymentservice/frame" width="700" height="600"></iframe>';
});
window.addEventListener('message', (e) => {
  if (e.data === 'paid') { document.getElementById('modal').innerHTML = '';
    document.getElementById('agreeLabel').style.display = 'block'; document.getElementById('startMyTrialBtn').style.display = 'block'; }
});
document.getElementById('agree').addEventListener('change', (e) => { document.getElementById('startMyTrialBtn').disabled = !e.target.checked; });
document.getElementById('startMyTrialBtn').addEventListener('click', () => { location.href = '/welcome'; });
</script></body></html>`

const smokePayChooser = `<!doctype html><html><body>
<button type="button" id="ps-cc-button">Credit Card</button>
<script>document.getElementById('ps-cc-button').addEventListener('click', () => { location.href = '/paymentservice/card'; });</script>
</body></html>`

const smokePayCard = `<!doctype html><html><body>
<form id="cc" onsubmit="return false">
<input id="bill_to_forename"><input id="bill_to_surname">
<input type="radio" name="ct" id="card_type_001" style="opacity:0;width:0;height:0"><label for="card_type_001">Visa</label>
<input type="radio" name="ct" id="card_type_002" style="opacity:0;width:0;height:0"><label for="card_type_002">Mastercard</label>
<input id="card_number">
<select id="card_expiry_month"><option value="01">01</option><option value="10">10</option></select>
<select id="card_expiry_year"><option value="2028">2028</option><option value="2029">2029</option></select>
<input id="card_cvn"><input type="submit" name="commit" value="Pay">
</form><div id="done" style="display:none"><button type="button" id="ps-success-close-button">Close</button></div>
<script>
document.querySelector('input[name=commit]').addEventListener('click', () => {
  document.getElementById('cc').style.display = 'none'; document.getElementById('done').style.display = 'block'; });
document.getElementById('ps-success-close-button').addEventListener('click', () => parent.postMessage('paid', '*'));
</script></body></html>`

type smokeMail struct{ base string }

func (m smokeMail) WaitForVerificationLink(string, string, int) (string, error) {
	return m.base + "/verify?token=SMOKE_SECRET_TOKEN", nil
}

func TestRealBrowserFullFlowSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("real browser smoke test")
	}
	driver, chrome := smokeDriverDir(), smokeChromium()
	if driver == "" || chrome == "" {
		t.Skip("no Playwright driver or Chromium available")
	}
	mux := http.NewServeMux()
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, body)
		}
	}
	mux.HandleFunc("/signup/", page(smokeSignup))
	mux.HandleFunc("/verify", page(smokeAccount))
	mux.HandleFunc("/address", page(smokeAddress))
	mux.HandleFunc("/payment", page(smokePayment))
	mux.HandleFunc("/paymentservice/frame", page(smokePayChooser))
	mux.HandleFunc("/paymentservice/card", page(smokePayCard))
	mux.HandleFunc("/welcome", page("<html><body><h1>Welcome to Oracle Cloud</h1><p>Your account is being created.</p></body></html>"))
	mux.HandleFunc("/api/verify-email", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"code":"429","message":"too many requests"}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	t.Setenv("SITE_PAGE_URL", srv.URL+"/signup/")
	t.Setenv("SITE_PAYMENT_HOST", "127.0.0.1")
	t.Setenv("SITE_DONE_HOST", "127.0.0.1/welcome")
	t.Setenv("SELFHOST_CHROMIUM_PATH", chrome)

	shots := filepath.Join(t.TempDir(), "shots")
	s, err := NewSession(SessionConfig{
		TaskID: "smoke01", Profile: sampleProfile, Card: sampleCard, Options: opts(true), Headless: true,
		BrowserKernel: "chromium", ScreenshotsDir: shots, RunID: "run-smoke", Mail: smokeMail{srv.URL},
		Launcher: &PlaywrightLauncher{DriverDir: driver}, WaitScale: 0.05, KeepAliveSeconds: 30, OperatorIdleSeconds: 120,
	})
	if err != nil {
		t.Fatal(err)
	}
	s.Start()
	defer s.Stop()
	ok := waitFor(t, 150*time.Second, func() bool {
		st := s.Snapshot().Status
		return st == "completed" || st == "awaiting_human" || st == "error" || st == "failed"
	})
	snap := s.Snapshot()
	if !ok || snap.Status != "completed" {
		for _, e := range snap.Log {
			t.Log(e["stage"], e["level"], e["message"])
		}
		t.Fatalf("status %s detail %q blocker %v error %q", snap.Status, snap.Detail, snap.Blocker, snap.Error)
	}
	if strings.Join(snap.CompletedStages, ",") != strings.Join(Stages, ",") {
		t.Fatal(snap.CompletedStages)
	}
	// The 429 from the verify-email XHR was observed through requestfinished and parsed.
	if len(snap.NetworkErrors) == 0 || snap.NetworkErrors[0]["http_status"] != 429 {
		t.Fatalf("network errors %v", snap.NetworkErrors)
	}
	files, _ := filepath.Glob(filepath.Join(shots, "smoke01", "run-smoke", "*.png"))
	if len(files) < 7 {
		t.Fatalf("%d milestone files", len(files))
	}
	var logText strings.Builder
	for _, e := range snap.Log {
		logText.WriteString(e["message"].(string) + "\n")
	}
	for _, secret := range []string{"UltraSecret!Password99", "5555555555554444", "SMOKE_SECRET_TOKEN"} {
		if strings.Contains(logText.String(), secret) {
			t.Fatalf("%q leaked into logs", secret)
		}
	}
	live, err := s.InspectLive(0)
	if err != nil || live["page_open"] != true {
		t.Fatal(live, err)
	}
	if data := s.CaptureScreenshot(0); len(data) < 100 {
		t.Fatal("no live screenshot")
	}
}
