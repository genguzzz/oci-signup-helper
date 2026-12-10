package main

// Browser half wiring (the BrowserManager / SolverSettings / MailLocator part of
// backend/__main__.py).

import (
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/genguzzz/oci-signup-helper/internal/browser"
	"github.com/genguzzz/oci-signup-helper/internal/browser/debugcli"
	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
	"github.com/genguzzz/oci-signup-helper/internal/proxypool"
	"github.com/genguzzz/oci-signup-helper/internal/server"
	"github.com/genguzzz/oci-signup-helper/internal/store"
)

func init() {
	BrowserFactory = newBrowserManager
	DebugMain = debugcli.Main
}

// mailCheckSinceSeconds is locate_verification_mail's default lookback.
const mailCheckSinceSeconds = 3600

// mailChecker adapts *browser.MailLocator to browserapi.MailChecker (the panel's check-mail
// buttons) while the browser sessions use its WaitForVerificationLink.
type mailChecker struct{ m *browser.MailLocator }

func (c mailChecker) LocateVerificationMail(email string) (map[string]any, error) {
	return c.m.LocateVerificationMail(email, mailCheckSinceSeconds)
}

// newMailLocator is the Python `locator`: built only when mailhub is configured.
func newMailLocator(cfg *config.Config) (*browser.MailLocator, error) {
	if !cfg.MailhubEnabled() {
		return nil, nil
	}
	return browser.NewMailLocator(cfg.MailhubURL, cfg.MailhubToken, 0, cfg.AllowNonLocal)
}

// mailLocator is set by panelMain before the browser manager is built.
var mailLocator *browser.MailLocator

var _ browserapi.SolverSettings = (*captcha.Settings)(nil)

func newBrowserManager(cfg *config.Config, st *store.Store, eng *engine.Engine) (browserapi.Manager, error) {
	logCaptcha := slog.Default().With("logger", "backend.captcha")

	// The solver always exists so the panel can configure it later; it only runs when ready.
	bridge := captcha.NewBridge()
	solver := captcha.NewSolver(bridge, captcha.NewVisionClient("", "", "", "", ""), cfg.CaptchaMaxRounds)
	settings, err := captcha.NewSettings(st, captcha.SettingsConfig{
		Provider: cfg.CaptchaAPIProvider, APIBase: cfg.CaptchaAPIBase, APIKey: cfg.CaptchaAPIKey,
		Model: cfg.CaptchaModel, APIProxy: cfg.CaptchaAPIProxy, MaxRounds: cfg.CaptchaMaxRounds,
		SolveEnabled: cfg.CaptchaSolveEnabled,
	}, solver)
	if err != nil {
		return nil, fmt.Errorf("solver settings: %w", err)
	}
	eng.SetSolverSettings(settings)
	view := settings.PublicSettings()
	if solver.Ready() {
		logCaptcha.Info(fmt.Sprintf("hCaptcha solver enabled via %v Vision API (%v, model=%v, max_rounds=%v, settings from %v)",
			view["provider"], view["api_base"], view["model"], view["max_rounds"], view["source"]))
	} else {
		logCaptcha.Info("hCaptcha solver not configured; the challenge waits for the human until it is set in the panel")
	}

	sessionMode := cfg.DisplayMode == "session" && !cfg.BrowserHeadless
	if sessionMode && !browser.DisplayPoolAvailable() {
		slog.Default().With("logger", "root").Warn("SELFHOST_DISPLAY_MODE=session but neither Xvnc nor Xvfb+x11vnc is installed; using the shared display")
		sessionMode = false
	}
	viewerPage := "/novnc/vnc.html"
	if sessionMode {
		// Content-versioned path: the panel serves it as immutable (see novnc_assets).
		if v := server.AssetVersion(cfg.NovncWebRoot); v != "" {
			viewerPage = "/novnc/v/" + v + "/vnc.html"
		} else {
			viewerPage = "/novnc/v/vnc.html"
		}
	}
	viewer := viewerPage + "?autoconnect=1&resize=scale&reconnect=1&reconnect_delay=1000&quality=6&compression=2"
	novncURL := ""
	switch {
	case sessionMode:
		novncURL = viewer + "&path=novnc/websockify/" + browser.NovncTaskPlaceholder
	case cfg.NovncURL != "":
		novncURL = viewer + "&path=novnc/websockify"
	}

	o := browser.DefaultManagerOptions()
	o.ProxyURL = cfg.BrowserProxyURL
	o.NovncURL = novncURL
	o.OperatorIdleSeconds = cfg.OperatorIdleMinutes * 60
	o.Display = cfg.NovncDisplay
	o.Headless = cfg.BrowserHeadless
	o.BrowserKernel = cfg.BrowserKernel
	o.DataDir = cfg.DataDir
	o.ScreenshotsDir = filepath.Join(cfg.DataDir, "screenshots")
	o.OnState = eng.OnBrowserState
	// Debug action lines go to the live view (SSE) only, never through the persisting listener.
	o.OnLiveState = func(st browserapi.State) { eng.Bus.Publish("browser", browserapi.StateMap(st)) }
	o.Bridge = bridge
	o.Solver = solver
	if mailLocator != nil {
		o.Mail = mailLocator
	}
	if sessionMode {
		o.DisplayPool = browser.NewXDisplayPool(cfg.RuntimeDir, "", "")
	}
	o.Launcher = &browser.PlaywrightLauncher{
		DriverDir:        browser.ResolveDriverDir(cfg.DataDir),
		FirefoxDriverDir: browser.ResolveFirefoxDriverDir(cfg.DataDir),
	}
	o.ProbeExitIP = proxypool.ProbeProxy
	eng.SetKernelProbe(func() map[string]bool {
		return map[string]bool{
			"cloakbrowser": browser.IsCloakBrowserAvailable(cfg.DataDir),
			"camoufox":     browser.IsCamoufoxAvailable(cfg.DataDir),
			"chromium":     true,
		}
	})
	return browser.NewManager(o), nil
}
