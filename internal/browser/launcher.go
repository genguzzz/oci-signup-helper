package browser

// Browser launch through playwright-go.
//
// Driver pairing: the Go client speaks the Playwright protocol of its own version
// (github.com/mxschmitt/playwright-go v0.6201.x = Playwright 1.62, v0.6401.x = Playwright 1.64,
// the production target). It drives the **patchright** driver of the same Playwright version:
// patchright patches CDP-level automation leaks, CloakBrowser only patches browser-level
// fingerprints, so both are needed. The driver directory has the layout <dir>/node and
// <dir>/package/cli.js (e.g. the patchright Python wheel's driver/); it is SELFHOST_PW_DRIVER_DIR,
// else <SELFHOST_DATA_DIR>/pw-driver (uploaded by scripts/deploy_go.sh). The stock Playwright
// driver (downloaded by playwright-go) is a fallback only.
//
// playwright-go refuses a driver whose `--version` does not contain its exact version string. A
// patchright build of the same major.minor (protocol-compatible, e.g. 1.62.2 against 1.62.1) is
// accepted through a generated overlay directory whose cli.js answers --version with the expected
// version and otherwise loads the real cli.js unchanged.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/mxschmitt/playwright-go"

	"github.com/genguzzz/oci-signup-helper/internal/browser/dom"
)

// LaunchOptions mirror the browser.launch() keyword arguments the driver uses.
type LaunchOptions struct {
	Engine            string // "" | "chromium" | "firefox"
	Headless          bool
	Args              []string
	ExecutablePath    string
	IgnoreDefaultArgs []string
	ProxyServer       string
	Env               map[string]string
	FirefoxUserPrefs  map[string]any
}

// ContextOptions mirror browser.new_context() keyword arguments.
type ContextOptions struct {
	Locale     string
	TimezoneID string
	// NoViewport avoids CDP Emulation.setDeviceMetricsOverride in headed mode.
	NoViewport     bool
	ViewportWidth  int
	ViewportHeight int
}

// Launcher starts one browser for one session ("with sync_playwright() as pw: pw.chromium.launch").
type Launcher interface {
	Launch(opts LaunchOptions) (BrowserHandle, error)
}

// BrowserHandle is a launched browser. Close also stops its driver.
type BrowserHandle interface {
	NewContext(opts ContextOptions) (ContextHandle, error)
	Close() error
}

// ContextHandle is a browser context.
type ContextHandle interface {
	NewPage() (dom.Page, error)
}

// PlaywrightLauncher launches Chromium (via Patchright) or Firefox/Camoufox (via stock Playwright)
// through playwright-go. It is the "real" launcher: the session only downloads stealth kernels and
// probes the exit IP's timezone with it.
type PlaywrightLauncher struct {
	// DriverDir overrides ResolveDriverDir (Patchright driver for Chromium/CloakBrowser).
	DriverDir string
	// FirefoxDriverDir overrides ResolveFirefoxDriverDir (stock Playwright driver for Camoufox/Firefox).
	FirefoxDriverDir string
}

// DriverDirName is the driver directory under the data dir.
const (
	DriverDirName        = "pw-driver"
	FirefoxDriverDirName = "pw-firefox-driver"
)

// ResolveDriverDir is SELFHOST_PW_DRIVER_DIR, else <dataDir>/pw-driver when it holds a driver,
// else "" (stock driver). dataDir "" means SELFHOST_DATA_DIR (default /data).
func ResolveDriverDir(dataDir string) string {
	if d := strings.TrimSpace(os.Getenv("SELFHOST_PW_DRIVER_DIR")); d != "" {
		return d
	}
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv("SELFHOST_DATA_DIR"))
		if dataDir == "" {
			dataDir = "/data"
		}
	}
	dir := filepath.Join(dataDir, DriverDirName)
	if fi, err := os.Stat(filepath.Join(dir, "package", "cli.js")); err == nil && !fi.IsDir() {
		return dir
	}
	return ""
}

// ResolveFirefoxDriverDir resolves the unmodified Playwright driver used for Firefox/Camoufox
// (Patchright patches Chromium CDP internals that do not exist on Firefox/Juggler).
func ResolveFirefoxDriverDir(dataDir string) string {
	if d := strings.TrimSpace(os.Getenv("SELFHOST_PW_FIREFOX_DRIVER_DIR")); d != "" {
		return d
	}
	if dataDir == "" {
		dataDir = strings.TrimSpace(os.Getenv("SELFHOST_DATA_DIR"))
		if dataDir == "" {
			dataDir = "/data"
		}
	}
	for _, dir := range []string{filepath.Join(dataDir, FirefoxDriverDirName), "/opt/pw-firefox-driver"} {
		if fi, err := os.Stat(filepath.Join(dir, "package", "cli.js")); err == nil && !fi.IsDir() {
			return dir
		}
	}
	return ""
}

var (
	driverOnce sync.Map // dir -> *driverPrep
	versionRE  = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)
)

type driverPrep struct {
	once sync.Once
	opts *playwright.RunOptions
	err  error
}

// ExpectedDriverVersion is the Playwright version this playwright-go build speaks.
func ExpectedDriverVersion() string {
	d, err := playwright.NewDriver(&playwright.RunOptions{SkipInstallBrowsers: true, Verbose: false})
	if err != nil {
		return ""
	}
	return d.Version
}

func driverVersion(dir string) (string, error) {
	node := filepath.Join(dir, "node")
	if p := os.Getenv("PLAYWRIGHT_NODEJS_PATH"); p != "" {
		node = p
	}
	out, err := exec.Command(node, filepath.Join(dir, "package", "cli.js"), "--version").Output()
	if err != nil {
		return "", fmt.Errorf("could not run driver in %s: %w", dir, err)
	}
	m := versionRE.FindString(string(out))
	if m == "" {
		return "", fmt.Errorf("driver in %s printed no version: %q", dir, strings.TrimSpace(string(out)))
	}
	return m, nil
}

func sameMinor(a, b string) bool {
	ma, mb := versionRE.FindStringSubmatch(a), versionRE.FindStringSubmatch(b)
	return ma != nil && mb != nil && ma[1] == mb[1] && ma[2] == mb[2]
}

// overlayDriverDir builds <tmp>/selfhost-pw-driver-<hash>/ with node -> <dir>/node and a cli.js
// shim that reports want for --version and otherwise runs <dir>/package/cli.js.
func overlayDriverDir(dir, want string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs + "\x00" + want))
	root := filepath.Join(os.TempDir(), "selfhost-pw-driver-"+hex.EncodeToString(sum[:8]))
	// The name is predictable and /tmp is shared: refuse a directory someone else planted (it
	// would let them swap the cli.js this process runs).
	for _, d := range []string{root, filepath.Join(root, "package")} {
		if err := os.Mkdir(d, 0o700); err != nil && !os.IsExist(err) {
			return "", err
		}
		st, err := os.Lstat(d)
		if err != nil {
			return "", err
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !st.IsDir() || !ok || int(sys.Uid) != os.Getuid() {
			return "", fmt.Errorf("driver overlay dir %s is not a directory owned by this user", d)
		}
		if err := os.Chmod(d, 0o700); err != nil {
			return "", err
		}
	}
	nodeLink := filepath.Join(root, "node")
	_ = os.Remove(nodeLink)
	if err := os.Symlink(filepath.Join(abs, "node"), nodeLink); err != nil {
		return "", err
	}
	realCLI := filepath.Join(abs, "package", "cli.js")
	shim := "#!/usr/bin/env node\n" +
		"// Generated by oci-signup-helper: same-minor patchright driver for playwright-go " + want + ".\n" +
		"if (process.argv.includes('--version')) { console.log('Version " + want + "'); process.exit(0); }\n" +
		"require(" + jsString(realCLI) + ");\n"
	if err := os.WriteFile(filepath.Join(root, "package", "cli.js"), []byte(shim), 0o600); err != nil {
		return "", err
	}
	return root, nil
}

func jsString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\n", `\n`)
	return "'" + r.Replace(s) + "'"
}

// runOptions resolves the driver directory once per directory.
func (l *PlaywrightLauncher) runOptions(engine string) (*playwright.RunOptions, error) {
	var dir string
	if strings.EqualFold(engine, "firefox") {
		dir = l.FirefoxDriverDir
		if dir == "" {
			dir = ResolveFirefoxDriverDir("")
		}
	} else {
		dir = l.DriverDir
		if dir == "" {
			dir = ResolveDriverDir("")
		}
	}
	v, _ := driverOnce.LoadOrStore(dir, &driverPrep{})
	prep := v.(*driverPrep)
	prep.once.Do(func() {
		base := &playwright.RunOptions{SkipInstallBrowsers: true, Verbose: false}
		if dir == "" {
			// Stock Playwright driver fallback: download it once (browsers are never installed).
			prep.err = playwright.Install(base)
			prep.opts = base
			return
		}
		want := ExpectedDriverVersion()
		got, err := driverVersion(dir)
		if err != nil {
			prep.err = err
			return
		}
		base.DriverDirectory = dir
		switch {
		case strings.Contains(got, want):
		case sameMinor(got, want):
			overlay, err := overlayDriverDir(dir, want)
			if err != nil {
				prep.err = err
				return
			}
			browserLog.Warn(fmt.Sprintf("Playwright driver %s in %s differs from playwright-go %s in the patch version only; using it", got, dir, want))
			base.DriverDirectory = overlay
		default:
			prep.err = fmt.Errorf("Playwright driver %s in %s is not protocol-compatible with playwright-go %s", got, dir, want)
			return
		}
		prep.opts = base
	})
	return prep.opts, prep.err
}

// Launch starts a driver and launches Chromium or Firefox (Camoufox).
func (l *PlaywrightLauncher) Launch(o LaunchOptions) (BrowserHandle, error) {
	opts, err := l.runOptions(o.Engine)
	if err != nil {
		return nil, err
	}
	pw, err := playwright.Run(opts)
	if err != nil {
		return nil, err
	}
	lo := playwright.BrowserTypeLaunchOptions{
		Headless:          playwright.Bool(o.Headless),
		Args:              o.Args,
		IgnoreDefaultArgs: o.IgnoreDefaultArgs,
		Env:               o.Env,
	}
	if o.ExecutablePath != "" {
		lo.ExecutablePath = playwright.String(o.ExecutablePath)
	}
	if o.ProxyServer != "" {
		lo.Proxy = &playwright.Proxy{Server: o.ProxyServer}
	}
	if len(o.FirefoxUserPrefs) > 0 {
		lo.FirefoxUserPrefs = o.FirefoxUserPrefs
	}
	var b playwright.Browser
	if strings.EqualFold(o.Engine, "firefox") {
		b, err = pw.Firefox.Launch(lo)
	} else {
		b, err = pw.Chromium.Launch(lo)
	}
	if err != nil {
		_ = pw.Stop()
		return nil, err
	}
	return &pwBrowser{pw: pw, b: b}, nil
}

type pwBrowser struct {
	pw *playwright.Playwright
	b  playwright.Browser
}

func (b *pwBrowser) NewContext(o ContextOptions) (ContextHandle, error) {
	co := playwright.BrowserNewContextOptions{}
	if o.Locale != "" {
		co.Locale = playwright.String(o.Locale)
	}
	if o.TimezoneID != "" {
		co.TimezoneId = playwright.String(o.TimezoneID)
	}
	if o.NoViewport {
		co.NoViewport = playwright.Bool(true)
	} else if o.ViewportWidth > 0 {
		co.Viewport = &playwright.Size{Width: o.ViewportWidth, Height: o.ViewportHeight}
	}
	ctx, err := b.b.NewContext(co)
	if err != nil {
		return nil, err
	}
	return pwContext{ctx}, nil
}

func (b *pwBrowser) Close() error {
	err := b.b.Close()
	if serr := b.pw.Stop(); err == nil {
		err = serr
	}
	return err
}

type pwContext struct{ c playwright.BrowserContext }

func (c pwContext) NewPage() (dom.Page, error) {
	p, err := c.c.NewPage()
	if err != nil {
		return nil, err
	}
	return dom.WrapPage(p), nil
}

var errNoLauncher = errors.New("no browser launcher")
