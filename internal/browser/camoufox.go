package browser

// Camoufox stealth Firefox kernel: download, verify (pinned SHA-256) and cache the official
// Camoufox Linux bundle into <data_dir>/browsers/camoufox/<tag>/ (or use a pre-baked image
// install in /opt/camoufox), build its deterministic per-seed Windows persona (CAMOU_CONFIG_1..N,
// CAMOU_PREFS_1..N) aligned to the proxy exit IP, and generate a runtime FONTCONFIG_FILE over
// Camoufox's bundled Windows font groups (LMW, LW, MW, W).

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/captcha"
)

const (
	CamoufoxRepo      = "daijro/camoufox"
	DefaultCamoufoxOS = "windows"
	camoufoxChunkSize = 32767
)

type camoufoxReleaseAsset struct {
	Tag      string
	Filename string
	SHA256   string
}

// DefaultCamoufoxAssets pins verified Linux builds from daijro/camoufox releases.
var DefaultCamoufoxAssets = map[string]camoufoxReleaseAsset{
	"lin.x86_64": {
		Tag:      "v159.0-beta.43",
		Filename: "camoufox-159.0-beta.43-lin.x86_64.zip",
		SHA256:   "9315ff337b730b697a17298b37575945036a2607b888759e900bc31f7f910cb2",
	},
	"lin.arm64": {
		Tag:      "v159.0-beta.43",
		Filename: "camoufox-159.0-beta.43-lin.arm64.zip",
		SHA256:   "4b57cba5ae88388c2440200daf2257be240cf1eac2c2b3adff1e2ecda1900c16",
	},
}

var (
	camoufoxLock sync.Mutex
	camoufoxLog  = captcha.NamedLogger("backend.camoufox")
)

var detectCamoufoxPlatform = func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	switch runtime.GOARCH {
	case "amd64":
		return "lin.x86_64"
	case "arm64":
		return "lin.arm64"
	}
	return ""
}

// CamoufoxOptions are EnsureCamoufoxBinary's optional parameters.
type CamoufoxOptions struct {
	Mirror          string
	DisableDownload bool
}

func findCamoufoxBinary(root string) string {
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return ""
	}
	for _, name := range []string{"camoufox-bin", "camoufox", "firefox-bin", "firefox"} {
		if direct := filepath.Join(root, name); isFile(direct) {
			return direct
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, name := range []string{"camoufox-bin", "camoufox", "firefox-bin", "firefox"} {
			if cand := filepath.Join(root, e.Name(), name); isFile(cand) {
				return cand
			}
		}
	}
	return ""
}

// IsCamoufoxAvailable reports whether a ready-to-launch Camoufox binary is installed locally.
func IsCamoufoxAvailable(dataDir string) bool {
	return EnsureCamoufoxBinary(dataDir, CamoufoxOptions{DisableDownload: true}) != ""
}

// IsCloakBrowserAvailable reports whether a cached or explicit CloakBrowser binary is available.
func IsCloakBrowserAvailable(dataDir string) bool {
	return EnsureCloakBrowserBinary(dataDir, CloakOptions{DisableDownload: true}) != ""
}

// safeExtractZip extracts archive into dest, rejecting ZipSlip traversal and escaping symlinks.
func safeExtractZip(archive, dest string) error {
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()

	// Validate all entries before writing anything.
	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.HasPrefix(name, "/") || hasDotDot(name) {
			return fmt.Errorf("Unsafe zip member path: %q", name)
		}
		target := filepath.Join(destAbs, name)
		if !within(destAbs, target) {
			return fmt.Errorf("Zip member escapes destination: %q", name)
		}
	}

	for _, f := range zr.File {
		target := filepath.Join(destAbs, f.Name)
		if err := noSymlinkBelow(destAbs, filepath.Dir(target)); err != nil {
			return err
		}
		mode := f.Mode().Perm() &^ 0o022
		if f.FileInfo().IsDir() {
			if err := noSymlinkBelow(destAbs, target); err != nil {
				return err
			}
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return err
			}
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			rc, err := f.Open()
			if err != nil {
				return err
			}
			rawLink, err := io.ReadAll(io.LimitReader(rc, 4096))
			rc.Close()
			if err != nil {
				return err
			}
			linkName := string(rawLink)
			if filepath.IsAbs(linkName) {
				return fmt.Errorf("Unsafe absolute symlink in zip: %q -> %q", f.Name, linkName)
			}
			resolved := filepath.Join(filepath.Dir(target), linkName)
			if !within(destAbs, resolved) {
				return fmt.Errorf("Symlink escapes destination: %q -> %q", f.Name, linkName)
			}
			if resolved != destAbs {
				if err := noSymlinkBelow(destAbs, filepath.Dir(resolved)); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(linkName, target); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if st, err := os.Lstat(target); err == nil && st.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(target)
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, mode|0o600)
		if err != nil {
			rc.Close()
			return err
		}
		if _, err := io.Copy(out, rc); err != nil {
			out.Close()
			rc.Close()
			return err
		}
		rc.Close()
		if err := out.Close(); err != nil {
			return err
		}
	}
	return nil
}

// EnsureCamoufoxBinary returns the pre-baked or cached Camoufox executable, downloading and
// verifying the pinned release archive once if needed, or "" when unavailable.
func EnsureCamoufoxBinary(dataDir string, o CamoufoxOptions) string {
	if explicit := strings.TrimSpace(os.Getenv("SELFHOST_CAMOUFOX_PATH")); explicit != "" && isExecutable(explicit) {
		return explicit
	}
	// Check image-prebaked location first (self-built local Docker image).
	if prebaked := findCamoufoxBinary("/opt/camoufox"); prebaked != "" && isExecutable(prebaked) {
		return prebaked
	}
	plat := detectCamoufoxPlatform()
	if plat == "" {
		if !o.DisableDownload {
			camoufoxLog.Info(fmt.Sprintf("Camoufox auto-download unsupported on %s/%s", runtime.GOOS, runtime.GOARCH))
		}
		return ""
	}
	asset, ok := DefaultCamoufoxAssets[plat]
	if !ok {
		return ""
	}
	if dataDir == "" {
		dataDir = os.Getenv("SELFHOST_DATA_DIR")
		if dataDir == "" {
			dataDir = "/data"
		}
	}
	baseDir := filepath.Join(dataDir, "browsers", "camoufox")
	installDir := filepath.Join(baseDir, asset.Tag)
	if c := findCamoufoxBinary(installDir); c != "" && isExecutable(c) {
		return c
	}
	if o.DisableDownload {
		return ""
	}

	camoufoxLock.Lock()
	defer camoufoxLock.Unlock()
	if c := findCamoufoxBinary(installDir); c != "" && isExecutable(c) {
		return c
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		camoufoxLog.Warn(fmt.Sprintf("Failed to install Camoufox %s (%s): %v", asset.Tag, plat, err))
		return ""
	}
	directURL := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", CamoufoxRepo, asset.Tag, asset.Filename)
	mirror := strings.TrimSpace(o.Mirror)
	if mirror == "" {
		mirror = strings.TrimSpace(os.Getenv("SELFHOST_MIRROR"))
	}
	if mirror != "" && !strings.HasPrefix(mirror, "https://") {
		camoufoxLog.Warn("Ignoring non-HTTPS SELFHOST_MIRROR for Camoufox download")
		mirror = ""
	}
	downloadURL := directURL
	if mirror != "" {
		downloadURL = mirror + directURL
	}
	tmpDir, err := os.MkdirTemp(baseDir, ".cf-dl-")
	if err != nil {
		camoufoxLog.Warn(fmt.Sprintf("Failed to install Camoufox %s (%s): %v", asset.Tag, plat, err))
		return ""
	}
	defer os.RemoveAll(tmpDir)

	final, err := func() (string, error) {
		camoufoxLog.Info(fmt.Sprintf("Downloading Camoufox %s (%s)...", asset.Tag, plat))
		archivePath := filepath.Join(tmpDir, asset.Filename)
		actual, err := httpDownloadFile(downloadURL, archivePath, 600*time.Second)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(actual, asset.SHA256) {
			return "", fmt.Errorf("Camoufox checksum mismatch for %s: expected %s, got %s", asset.Filename, asset.SHA256, actual)
		}
		extractDir := filepath.Join(tmpDir, "extracted")
		if err := os.MkdirAll(extractDir, 0o755); err != nil {
			return "", err
		}
		if err := safeExtractZip(archivePath, extractDir); err != nil {
			return "", err
		}
		_ = os.Remove(archivePath)
		bin := findCamoufoxBinary(extractDir)
		if bin == "" {
			return "", fmt.Errorf("Camoufox archive %s did not contain camoufox-bin executable", asset.Filename)
		}
		// Ensure primary binary and helper binaries are executable.
		bundleDir := filepath.Dir(bin)
		for _, helper := range []string{"camoufox-bin", "camoufox", "firefox-bin", "firefox", "plugin-container", "glxtest", "vaapitest", "pingsender"} {
			hp := filepath.Join(bundleDir, helper)
			if st, err := os.Stat(hp); err == nil && st.Mode().IsRegular() {
				_ = os.Chmod(hp, st.Mode()|0o111)
			}
		}
		if _, err := os.Stat(installDir); err == nil {
			_ = os.RemoveAll(installDir)
		}
		if err := os.Rename(extractDir, installDir); err != nil {
			return "", err
		}
		finalBin := findCamoufoxBinary(installDir)
		camoufoxLog.Info(fmt.Sprintf("Camoufox %s verified & cached at %s", asset.Tag, finalBin))
		return finalBin, nil
	}()
	if err != nil {
		camoufoxLog.Warn(fmt.Sprintf("Failed to install Camoufox %s (%s): %v", asset.Tag, plat, err))
		return ""
	}
	return final
}

type camoufoxPersona struct {
	HardwareConcurrency int
	WebGLVendor         string
	WebGLRenderer       string
}

// Curated real Windows 10/11 Desktop Firefox WebGL + CPU pairings from Camoufox presets.
var camoufoxWindowsPersonas = []camoufoxPersona{
	{8, "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) UHD Graphics 630 Direct3D11 vs_5_0 ps_5_0), or similar"},
	{12, "Google Inc. (Intel)", "ANGLE (Intel, Intel(R) Iris(R) Xe Graphics Direct3D11 vs_5_0 ps_5_0), or similar"},
	{12, "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce RTX 3060 Direct3D11 vs_5_0 ps_5_0), or similar"},
	{16, "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce RTX 4060 Direct3D11 vs_5_0 ps_5_0), or similar"},
	{8, "Google Inc. (NVIDIA)", "ANGLE (NVIDIA, NVIDIA GeForce GTX 1660 SUPER Direct3D11 vs_5_0 ps_5_0), or similar"},
	{16, "Google Inc. (AMD)", "ANGLE (AMD, AMD Radeon(TM) Graphics Direct3D11 vs_5_0 ps_5_0), or similar"},
	{12, "Google Inc. (AMD)", "ANGLE (AMD, AMD Radeon RX 6600 Direct3D11 vs_5_0 ps_5_0), or similar"},
}

func splitLocaleTag(locale string) (lang, region string) {
	clean := strings.TrimSpace(strings.ReplaceAll(locale, "_", "-"))
	if clean == "" {
		return "en", "US"
	}
	parts := strings.Split(clean, "-")
	lang = strings.ToLower(parts[0])
	if lang == "" {
		lang = "en"
	}
	if len(parts) >= 2 && len(parts[len(parts)-1]) == 2 {
		region = strings.ToUpper(parts[len(parts)-1])
	} else {
		region = "US"
	}
	return lang, region
}

// filterCamoufoxConfig keeps only properties declared in <bundleDir>/properties.json (when present)
// and not marked removed, preventing unknown-property startup failures across Camoufox versions.
func filterCamoufoxConfig(bundleDir string, cfg map[string]any) map[string]any {
	propPath := filepath.Join(bundleDir, "properties.json")
	raw, err := os.ReadFile(propPath)
	if err != nil {
		return cfg
	}
	var defs []struct {
		Property string `json:"property"`
		Removed  any    `json:"removed"`
	}
	if err := json.Unmarshal(raw, &defs); err != nil || len(defs) == 0 {
		return cfg
	}
	allowed := make(map[string]bool, len(defs))
	for _, d := range defs {
		if d.Property != "" && d.Removed == nil {
			allowed[d.Property] = true
		}
	}
	if len(allowed) == 0 {
		return cfg
	}
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		if allowed[k] {
			out[k] = v
		}
	}
	return out
}

// generateCamoufoxFontconfig rewrites the bundle's Windows fonts.conf with absolute paths to the
// Windows font groups (LMW, LW, MW, W from fonts/groups.json) and caches it under dataDir.
func generateCamoufoxFontconfig(bundleDir, dataDir, osName string) string {
	if osName == "" {
		osName = "windows"
	}
	fontsDir := filepath.Join(bundleDir, "fonts")
	confDir := filepath.Join(bundleDir, "fontconfig", osName)
	confSrc := filepath.Join(confDir, "fonts.conf")
	if !isFile(confSrc) {
		confDir = filepath.Join(bundleDir, "fontconfigs", osName)
		confSrc = filepath.Join(confDir, "fonts.conf")
		if !isFile(confSrc) {
			return ""
		}
	}
	rawConf, err := os.ReadFile(confSrc)
	if err != nil {
		return ""
	}

	osKey := "win"
	switch osName {
	case "macos":
		osKey = "mac"
	case "linux":
		osKey = "lin"
	}

	var scanDirs []string
	groupsPath := filepath.Join(fontsDir, "groups.json")
	if gRaw, err := os.ReadFile(groupsPath); err == nil {
		var gf struct {
			ReadBy map[string][]string `json:"readBy"`
		}
		if json.Unmarshal(gRaw, &gf) == nil {
			for _, g := range gf.ReadBy[osKey] {
				gd := filepath.Join(fontsDir, g)
				if st, err := os.Stat(gd); err == nil && st.IsDir() {
					scanDirs = append(scanDirs, gd)
				}
			}
		}
	}
	if len(scanDirs) == 0 {
		if st, err := os.Stat(filepath.Join(fontsDir, osName)); err == nil && st.IsDir() {
			scanDirs = []string{filepath.Join(fontsDir, osName)}
		} else if st, err := os.Stat(fontsDir); err == nil && st.IsDir() {
			scanDirs = []string{fontsDir}
		}
	}
	if len(scanDirs) == 0 {
		return ""
	}

	var dirTags []string
	for _, d := range scanDirs {
		dirTags = append(dirTags, "<dir>"+d+"</dir>")
	}
	dirBlock := strings.Join(dirTags, "\n\t")
	patched := strings.ReplaceAll(string(rawConf), `<dir prefix="cwd">fonts</dir>`, dirBlock)
	if patched == string(rawConf) && strings.Contains(patched, "</fontconfig>") {
		patched = strings.Replace(patched, "</fontconfig>", "\t"+dirBlock+"\n</fontconfig>", 1)
	}

	if dataDir == "" {
		dataDir = os.TempDir()
	}
	cacheDir := filepath.Join(dataDir, "browsers", "camoufox", "fontconfig")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(patched))
	outPath := filepath.Join(cacheDir, "fonts-"+hex.EncodeToString(sum[:6])+".conf")
	if !isFile(outPath) {
		if err := os.WriteFile(outPath, []byte(patched), 0o600); err != nil {
			return ""
		}
	}
	return outPath
}

func chunkEnvJSON(env map[string]string, prefix string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	s := string(raw)
	for i, n := 0, 1; i < len(s); i, n = i+camoufoxChunkSize, n+1 {
		end := i + camoufoxChunkSize
		if end > len(s) {
			end = len(s)
		}
		env[fmt.Sprintf("%s_%d", prefix, n)] = s[i:end]
	}
	return nil
}

// CamoufoxLaunchEnv builds CAMOU_CONFIG_1..N, CAMOU_PREFS_1..N, FONTCONFIG_FILE, and
// FirefoxUserPrefs for launching Camoufox via playwright-go's Firefox engine.
func CamoufoxLaunchEnv(binPath, dataDir string, seed int, fp sessionFP, screenW, screenH int, proxied bool) (map[string]string, map[string]any, int, error) {
	if seed <= 0 {
		seed = SeedMin + rand.IntN(SeedMax-SeedMin+1)
	}
	if screenW <= 0 {
		screenW = ScreenWidth
	}
	if screenH <= 0 {
		screenH = ScreenHeight
	}
	persona := camoufoxWindowsPersonas[seed%len(camoufoxWindowsPersonas)]
	lang, region := splitLocaleTag(fp.Locale)
	fullLocale := lang + "-" + region
	acceptLang := fullLocale + "," + lang + ";q=0.5"
	if fp.AcceptLang != "" && strings.Contains(fp.AcceptLang, ",") {
		acceptLang = fp.AcceptLang
	}

	availH := screenH - 40
	if availH < 600 {
		availH = screenH
	}

	cfg := map[string]any{
		"navigator.userAgent":           "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:159.0) Gecko/20100101 Firefox/159.0",
		"navigator.appVersion":          "5.0 (Windows)",
		"navigator.platform":            "Win32",
		"navigator.oscpu":               "Windows NT 10.0; Win64; x64",
		"navigator.hardwareConcurrency": persona.HardwareConcurrency,
		"navigator.maxTouchPoints":      0,
		"navigator.languages":           []string{fullLocale, lang},
		"headers.Accept-Language":       acceptLang,
		"locale:language":               lang,
		"locale:region":                 region,
		"screen.width":                  screenW,
		"screen.height":                 screenH,
		"screen.availWidth":             screenW,
		"screen.availHeight":            availH,
		"screen.colorDepth":             24,
		"screen.pixelDepth":             24,
		"window.outerWidth":             screenW,
		"window.outerHeight":            availH,
		"window.devicePixelRatio":       1.0,
		"webGl:vendor":                  persona.WebGLVendor,
		"webGl:renderer":                persona.WebGLRenderer,
	}
	if fp.Timezone != "" {
		cfg["timezone"] = fp.Timezone
	}
	if fp.WebRTCIP != "" {
		cfg["webrtc:ipv4"] = fp.WebRTCIP
	}

	bundleDir := ""
	if binPath != "" {
		bundleDir = filepath.Dir(binPath)
		cfg = filterCamoufoxConfig(bundleDir, cfg)
	}

	prefs := map[string]any{
		"intl.locale.requested":                                fullLocale + "," + lang,
		"browser.search.region":                                region,
		"network.proxy.socks_remote_dns":                       true,
		"media.peerconnection.ice.proxy_only_if_behind_proxy":  true,
		"dom.webdriver.enabled":                                false,
	}
	if proxied && fp.WebRTCIP == "" {
		// Prevent host UDP IP leak when exit IP could not be probed for WebRTC spoofing.
		prefs["media.peerconnection.enabled"] = false
	}

	env := map[string]string{
		"CAMOUFOX_TELEMETRY": "0",
		"DO_NOT_TRACK":       "1",
	}
	if err := chunkEnvJSON(env, "CAMOU_CONFIG", cfg); err != nil {
		return nil, nil, seed, err
	}
	if err := chunkEnvJSON(env, "CAMOU_PREFS", prefs); err != nil {
		return nil, nil, seed, err
	}
	if bundleDir != "" {
		if fc := generateCamoufoxFontconfig(bundleDir, dataDir, DefaultCamoufoxOS); fc != "" {
			env["FONTCONFIG_FILE"] = fc
		}
	}
	return env, prefs, seed, nil
}
