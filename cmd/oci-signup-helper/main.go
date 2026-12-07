// Command oci-signup-helper is the Go port of the Python panel (backend/__main__.py and
// scripts/entry_bin.py). See GO_PORT.md.
//
// Usage:
//
//	oci-signup-helper [--version] [--import-cards PATH]
//	oci-signup-helper debug <live_debug args...>
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/cards"
	"github.com/genguzzz/oci-signup-helper/internal/config"
	"github.com/genguzzz/oci-signup-helper/internal/engine"
	"github.com/genguzzz/oci-signup-helper/internal/notify"
	"github.com/genguzzz/oci-signup-helper/internal/proxypool"
	"github.com/genguzzz/oci-signup-helper/internal/resources"
	"github.com/genguzzz/oci-signup-helper/internal/server"
	"github.com/genguzzz/oci-signup-helper/internal/store"
	"github.com/genguzzz/oci-signup-helper/internal/sysinfo"
	"github.com/genguzzz/oci-signup-helper/internal/telegram"
	"github.com/genguzzz/oci-signup-helper/internal/version"
)

// BrowserFactory builds the browser manager once internal/browser lands. Nil means the panel
// runs without browser automation (the engine answers "Browser engine is not enabled").
// TODO(port): set this from internal/browser (BrowserManager + solver settings + mail locator).
var BrowserFactory func(cfg *config.Config, st *store.Store, eng *engine.Engine) (browserapi.Manager, error)

// DebugMain is tools/live_debug.py's entry point, provided by the browser half.
// TODO(port): wire to the internal/browser live debugger CLI.
var DebugMain func(args []string) int

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) > 0 && args[0] == "debug" {
		if DebugMain == nil {
			fmt.Fprintln(os.Stderr, "debug: the live debugger is not available in this build (browser package not ported yet)")
			return 2
		}
		return DebugMain(args[1:])
	}
	return panelMain(args)
}

// dynamicSecrets collects runtime-configured secrets (bot token, Bark keys, solver key) for
// the log redaction, like _DynamicSecretsFilter.
type dynamicSecrets struct {
	mu      sync.Mutex
	static  []string
	sources []func() []string
}

func (d *dynamicSecrets) add(f func() []string) {
	d.mu.Lock()
	d.sources = append(d.sources, f)
	d.mu.Unlock()
}

func (d *dynamicSecrets) all() []string {
	d.mu.Lock()
	srcs := append([]func() []string{}, d.sources...)
	out := append([]string{}, d.static...)
	d.mu.Unlock()
	for _, f := range srcs {
		out = append(out, f()...)
	}
	return out
}

func panelMain(argv []string) int {
	fs := flag.NewFlagSet("oci-signup-helper", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: oci-signup-helper [-h] [--version] [--import-cards PATH]\n\nSelf-hosted helper panel service")
		fs.PrintDefaults()
	}
	showVersion := fs.Bool("version", false, "Print build version and exit")
	importCards := fs.String("import-cards", "", "Import cards from a local file (format: Name, Number, CVV, MM/YYYY) into the encrypted vault and exit")
	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *showVersion {
		fmt.Println(version.Version())
		return 0
	}

	cfg, err := config.Load(nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	secrets := &dynamicSecrets{static: []string{cfg.AdminPassword, cfg.VaultPassword, cfg.MailhubToken, cfg.TelegramBotToken, cfg.CaptchaAPIKey}}
	slog.SetDefault(slog.New(newPyLogHandler(os.Stdout, secrets.all)))
	logRoot := slog.Default().With("logger", "root")
	server.Logger = log.New(slogWriter{slog.Default().With("logger", "backend.server")}, "", 0)

	st, err := store.Open(cfg.DataDir, cfg.VaultPassword)
	var vault *cards.CardVault
	if err == nil {
		vault, err = cards.NewCardVault(st)
	}
	if err != nil {
		logRoot.Error(fmt.Sprintf("refusing to start: %s (data dir left untouched)", err))
		return 2
	}
	defer vault.Close()

	if *importCards != "" {
		res, err := vault.ImportFile(*importCards)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// Counts only. Card numbers, CVV, names, and expiry never leave the process.
		out, _ := json.Marshal(map[string]any{
			"imported_count": res["imported_count"], "skipped_count": res["skipped_count"],
			"error_count": res["error_count"], "stored_count": len(vault.ListCards()),
		})
		// Python prints dict keys in insertion order.
		fmt.Println(orderedJSON(out, []string{"imported_count", "skipped_count", "error_count", "stored_count"}))
		return 0
	}

	resVault, err := resources.NewResourceVault(st, cfg.AllowNonLocal)
	if err != nil {
		logRoot.Error(fmt.Sprintf("refusing to start: %s (data dir left untouched)", err))
		return 2
	}
	engine.ResourceNotFound = func(msg string) error { return &resources.ResourceNotFoundError{Msg: msg} }
	engine.TaskMessageFunc = func(ev, name, detail, stage string) (string, string) {
		m := notify.TaskMessage(ev, name, detail, stage)
		return m.Title, m.Body
	}
	// TODO(port): MailLocator comes from internal/browser (mail_locator.py); without it the
	// panel reports "Mailhub is not configured" for the check-mail buttons.
	sysStatus := sysinfo.NewSystemStatus("", "")
	eng, err := engine.New(cfg, st, cardStore{vault}, resVault, engine.Options{
		Sysinfo: sysStatus,
		Probe:   func(url string) map[string]any { return proxypool.ProbeProxy(url, 10) },
	})
	if err != nil {
		logRoot.Error(fmt.Sprintf("refusing to start: %s (data dir left untouched)", err))
		return 2
	}
	trimmer := sysinfo.NewCacheTrimmer(sysinfo.DefaultRoots(cfg.DataDir), eng.BrowserIdle)
	eng.CacheTrim = trimmer

	hub, err := notify.NewNotifyHub(st, cfg.AllowNonLocal, cfg.PublicURL)
	if err != nil {
		logRoot.Error(fmt.Sprintf("refusing to start: %s (data dir left untouched)", err))
		return 2
	}
	eng.SetNotifyHub(hubAdapter{hub})
	secrets.add(hub.Secrets)

	singboxBin := proxypool.ResolveSingboxBinary(cfg.SingboxBin, cfg.DataDir)
	if singboxBin == "" {
		logRoot.Info("sing-box not found; subscription nodes are stored but not served")
	}
	var runner proxypool.Runner
	if singboxBin != "" {
		runner = proxypool.NewSingBoxRunner(singboxBin, filepath.Join(cfg.RuntimeDir, "singbox"))
	}
	pool, err := proxypool.NewProxyPool(st, runner, proxypool.Options{
		PortBase: cfg.SingboxPortBase,
		OnChange: func() {
			snap, _ := eng.BootstrapSnapshot()
			eng.Bus.Publish("state", snap)
		},
		OnAlert: func(title, body string) {
			hub.Emit(notify.Message{Event: notify.EvProxy, Title: "🌐 " + title, Body: body})
		},
	})
	if err != nil {
		logRoot.Error(fmt.Sprintf("refusing to start: %s (data dir left untouched)", err))
		return 2
	}
	eng.SetProxyPool(poolAdapter{pool})
	if perr := pool.Apply(); perr != "" {
		logRoot.Warn("proxy pool: " + perr)
	}
	pool.StartAutoUpdate(0)

	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "screenshots"), 0o755); err != nil {
		logRoot.Warn(fmt.Sprintf("screenshots dir: %s", err))
	}

	var browser browserapi.Manager
	if cfg.BrowserEnabled {
		if BrowserFactory == nil {
			logRoot.Warn("browser automation is not available in this build; tasks cannot start until internal/browser is wired")
		} else if browser, err = BrowserFactory(cfg, st, eng); err != nil {
			logRoot.Error(fmt.Sprintf("browser manager failed to start: %s", err))
			return 2
		} else {
			eng.SetBrowser(browser)
			if eng.SolverSettings != nil {
				secrets.add(eng.SolverSettings.Secrets)
			}
		}
	}

	var bot *telegram.TelegramBot
	if cfg.TelegramEnabled() {
		client, err := telegram.NewTelegramClient(cfg.TelegramBotToken, cfg.TelegramAPIBase, cfg.TelegramProxyURL)
		if err != nil {
			logRoot.Error(fmt.Sprintf("telegram: %s", err))
			return 2
		}
		bot = telegram.NewTelegramBot(telegram.TelegramBotOptions{
			Client: client, AllowedChatID: cfg.TelegramAllowedChatID,
			OnStatus: eng.TelegramStatusText, OnResume: eng.TelegramResumeText,
			OnPause: eng.TelegramPauseText, OnPurge: eng.TelegramPurgeText,
			PollSeconds: cfg.TelegramPollSeconds,
		})
		eng.SetNotifier(bot.Notify)
		bot.Start()
	}

	eng.StartReaper()
	trimmer.StartBackground()
	// TODO(port): backend/vnc_guard.ensure_healthy_x11vnc for the legacy shared display mode.

	pe := &panelEngine{Engine: eng, cards: vault, pool: pool, hub: hub}
	httpd := server.NewServer(cfg, pe, st.SessionSecret, browser)

	shutdown := func() {
		eng.StopReaper()
		trimmer.Cancel()
		httpd.CloseStreams()
		if browser != nil {
			browser.Shutdown()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpd.Shutdown(ctx)
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		s := <-sigs
		num := 15
		if s == syscall.SIGINT {
			num = 2
		}
		logRoot.Info(fmt.Sprintf("received signal %d, shutting down", num))
		shutdown()
	}()

	novnc := "False"
	if cfg.NovncURL != "" {
		novnc = "True"
	}
	if dp, ok := browser.(browserapi.DisplayPoolReporter); ok && browser != nil && dp.HasDisplayPool() {
		novnc = "per-session"
	}
	solverReady := "False"
	if eng.SolverSettings != nil && eng.SolverSettings.Ready() {
		solverReady = "True"
	}
	defProxy := cfg.BrowserProxyURL
	if defProxy == "" {
		defProxy = "direct"
	}
	logRoot.Info(fmt.Sprintf("listening addr=%s:%d mailhub=%s captcha_solver=%s novnc=%s kernel=%s scheduler=True default_proxy=%s",
		cfg.ListenHost, cfg.ListenPort, pyBool(cfg.MailhubEnabled()), solverReady, novnc, cfg.BrowserKernel, defProxy))
	serveErr := httpd.ServeForever()

	httpd.CloseStreams()
	if browser != nil {
		browser.Shutdown()
	}
	if bot != nil {
		bot.Stop()
	}
	pool.Shutdown()
	hub.Shutdown()
	eng.StopReaper()
	trimmer.Cancel()
	if serveErr != nil {
		logRoot.Error(serveErr.Error())
		return 1
	}
	return 0
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

// orderedJSON re-renders a flat JSON object with keys in the given order and Python's
// default separators (json.dumps(..., ensure_ascii=False)).
func orderedJSON(raw []byte, keys []string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return string(raw)
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%q: %s", k, m[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
