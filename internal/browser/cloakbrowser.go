package browser

// Port of backend/cloakbrowser_kernel.py: download, verify (SHA256SUMS) and cache the CloakBrowser
// Chromium binary into <data_dir>/browsers/cloakbrowser/<tag>/, and build its stealth launch
// arguments (--fingerprint=<seed>, --fingerprint-platform=..., ignore_default_args).

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/genguzzz/oci-signup-helper/internal/browserapi"
	"github.com/genguzzz/oci-signup-helper/internal/captcha"
)

const CloakBrowserRepo = "CloakHQ/CloakBrowser"

// DefaultCloakTags are the open-source CloakBrowser Linux releases with verified SHA256SUMS.
var DefaultCloakTags = map[string]string{
	"linux-x64":   "chromium-v146.0.7680.177.5",
	"linux-arm64": "chromium-v146.0.7680.177.4",
}

// IgnoreDefaultArgs are Playwright default args CloakBrowser must not get.
var IgnoreDefaultArgs = []string{"--enable-automation", "--enable-unsafe-swiftshader"}

const (
	SeedMin = browserapi.FingerprintSeedMin
	SeedMax = browserapi.FingerprintSeedMax
)

var (
	validTagRE   = regexp.MustCompile(`^[A-Za-z0-9._-]{4,80}$`)
	sha256HexRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	downloadLock sync.Mutex
	cloakLog     = captcha.NamedLogger("backend.cloakbrowser")
)

// ValidFPPlatforms are accepted SELFHOST_FINGERPRINT_PLATFORM values.
var ValidFPPlatforms = []string{"windows", "macos", "linux"}

// detectPlatformTag returns the CloakBrowser asset platform tag or "" (tests replace it).
var detectPlatformTag = func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	switch runtime.GOARCH {
	case "amd64":
		return "linux-x64"
	case "arm64":
		return "linux-arm64"
	}
	return ""
}

// CloakBrowserLaunchOptions returns (stealthArgs, ignoreDefaultArgs, seed). seed <= 0 picks one.
func CloakBrowserLaunchOptions(seed int) ([]string, []string, int) {
	if seed <= 0 {
		seed = SeedMin + rand.IntN(SeedMax-SeedMin+1)
	}
	plat := strings.ToLower(strings.TrimSpace(os.Getenv("SELFHOST_FINGERPRINT_PLATFORM")))
	valid := false
	for _, p := range ValidFPPlatforms {
		if p == plat {
			valid = true
		}
	}
	if !valid {
		plat = "windows"
		if runtime.GOOS == "darwin" {
			plat = "macos"
		}
	}
	args := []string{
		fmt.Sprintf("--fingerprint=%d", seed),
		"--fingerprint-platform=" + plat,
		"--webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--force-webrtc-ip-handling-policy",
	}
	return args, append([]string(nil), IgnoreDefaultArgs...), seed
}

// kernelArgs returns the CloakBrowser flags for this session's fingerprint, so timezone,
// language and WebRTC all match the proxy exit. Empty fields are left at the kernel default.
func (fp sessionFP) kernelArgs() []string {
	var a []string
	if fp.Timezone != "" {
		a = append(a, "--fingerprint-timezone="+fp.Timezone)
	}
	if fp.Locale != "" {
		a = append(a, "--fingerprint-locale="+fp.Locale)
	}
	if fp.AcceptLang != "" {
		a = append(a, "--accept-lang="+fp.AcceptLang)
	}
	if fp.WebRTCIP != "" {
		a = append(a, "--fingerprint-webrtc-ip="+fp.WebRTCIP)
	}
	return a
}

// parseSHA256Sums returns the digest for filename in a SHA256SUMS text, or "".
func parseSHA256Sums(text, filename string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, "=") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) >= 2 && strings.TrimLeft(parts[len(parts)-1], "*") == filename {
			d := strings.ToLower(parts[0])
			if sha256HexRE.MatchString(d) {
				return d
			}
		}
	}
	return ""
}

func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

// safeExtractTarGz extracts a tar.gz into dest, rejecting path traversal and escaping links.
func safeExtractTarGz(archive, dest string) error {
	destAbs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	open := func() (*tar.Reader, func(), error) {
		f, err := os.Open(archive)
		if err != nil {
			return nil, nil, err
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		return tar.NewReader(gz), func() { gz.Close(); f.Close() }, nil
	}
	// Validate every member before writing anything (tarfile.getmembers() then extractall).
	tr, closeFn, err := open()
	if err != nil {
		return err
	}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			closeFn()
			return err
		}
		name := h.Name
		if name == "" || strings.HasPrefix(name, "/") || hasDotDot(name) {
			closeFn()
			return fmt.Errorf("Unsafe tar member path: %q", name)
		}
		target := filepath.Join(destAbs, name)
		if !within(destAbs, target) {
			closeFn()
			return fmt.Errorf("Tar member escapes destination: %q", name)
		}
		if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
			if filepath.IsAbs(h.Linkname) {
				closeFn()
				return fmt.Errorf("Unsafe absolute symlink in tar: %q -> %q", name, h.Linkname)
			}
			resolved := filepath.Join(filepath.Dir(target), h.Linkname)
			if h.Typeflag == tar.TypeLink {
				resolved = filepath.Join(destAbs, h.Linkname)
			}
			if !within(destAbs, resolved) {
				closeFn()
				return fmt.Errorf("Symlink escapes destination: %q -> %q", name, h.Linkname)
			}
		}
	}
	closeFn()

	tr, closeFn, err = open()
	if err != nil {
		return err
	}
	defer closeFn()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(destAbs, h.Name)
		// The validation pass is textual; links created earlier in this archive can still
		// redirect a later member. Never write through a symlink below dest (tarfile "data").
		if err := noSymlinkBelow(destAbs, filepath.Dir(target)); err != nil {
			return err
		}
		// tarfile "data" filter: drop setuid/setgid/sticky and group/other write bits.
		mode := os.FileMode(h.Mode).Perm() &^ 0o022
		switch h.Typeflag {
		case tar.TypeDir:
			if err := noSymlinkBelow(destAbs, target); err != nil {
				return err
			}
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if st, err := os.Lstat(target); err == nil && st.Mode()&os.ModeSymlink != 0 {
				_ = os.Remove(target) // replace the link itself, never write through it
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC|syscall.O_NOFOLLOW, mode|0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// The link must point inside dest along real directories (no earlier link in its path).
			if resolved := filepath.Join(filepath.Dir(target), h.Linkname); resolved != destAbs {
				if err := noSymlinkBelow(destAbs, filepath.Dir(resolved)); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			src := filepath.Join(destAbs, h.Linkname)
			if err := noSymlinkBelow(destAbs, src); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Link(src, target); err != nil {
				return err
			}
		}
	}
}

// noSymlinkBelow fails when a path component between dest (exclusive) and p (inclusive) is a
// symlink. Components that do not exist yet end the walk.
func noSymlinkBelow(dest, p string) error {
	rel, err := filepath.Rel(dest, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("Tar member escapes destination: %q", p)
	}
	if rel == "." {
		return nil
	}
	cur := dest
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if err != nil {
			return nil
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("Tar member path goes through a symlink: %q", cur)
		}
	}
	return nil
}

func hasDotDot(name string) bool {
	for _, p := range strings.Split(filepath.ToSlash(name), "/") {
		if p == ".." {
			return true
		}
	}
	return false
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func isExecutable(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

func findChromeBinary(root string) string {
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() {
		return ""
	}
	if direct := filepath.Join(root, "chrome"); isFile(direct) {
		return direct
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() {
			if cand := filepath.Join(root, e.Name(), "chrome"); isFile(cand) {
				return cand
			}
		}
	}
	return ""
}

var httpGetBytes = func(u string, timeout time.Duration) ([]byte, error) {
	if !strings.HasPrefix(u, "https://") {
		return nil, fmt.Errorf("Refusing non-HTTPS download URL: %s", u)
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "oci-signup-helper/cloakbrowser")
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP Error %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

var httpDownloadFile = func(u, dest string, timeout time.Duration) (string, error) {
	if !strings.HasPrefix(u, "https://") {
		return "", fmt.Errorf("Refusing non-HTTPS download URL: %s", u)
	}
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "oci-signup-helper/cloakbrowser")
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP Error %d", resp.StatusCode)
	}
	out, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), resp.Body); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// CloakOptions are ensure_cloakbrowser_binary's keyword arguments.
type CloakOptions struct {
	Tag             string
	Mirror          string
	DisableDownload bool // allow_download=False
}

// EnsureCloakBrowserBinary returns the cached / verified CloakBrowser executable, downloading it
// once if needed, or "" when unavailable.
func EnsureCloakBrowserBinary(dataDir string, o CloakOptions) string {
	if explicit := strings.TrimSpace(os.Getenv("SELFHOST_CLOAKBROWSER_PATH")); explicit != "" && isExecutable(explicit) {
		return explicit
	}
	plat := detectPlatformTag()
	if plat == "" {
		cloakLog.Info(fmt.Sprintf("CloakBrowser auto-download unsupported on %s/%s", runtime.GOOS, runtime.GOARCH))
		return ""
	}
	tag := strings.TrimSpace(o.Tag)
	if tag == "" {
		tag = strings.TrimSpace(os.Getenv("SELFHOST_CLOAKBROWSER_TAG"))
	}
	if tag == "" {
		tag = DefaultCloakTags[plat]
	}
	if tag == "" || !validTagRE.MatchString(tag) {
		cloakLog.Warn(fmt.Sprintf("Invalid CloakBrowser release tag: %q", tag))
		return ""
	}
	if dataDir == "" {
		dataDir = os.Getenv("SELFHOST_DATA_DIR")
		if dataDir == "" {
			dataDir = "/data"
		}
	}
	baseDir := filepath.Join(dataDir, "browsers", "cloakbrowser")
	installDir := filepath.Join(baseDir, tag)
	if c := findChromeBinary(installDir); c != "" && isExecutable(c) {
		return c
	}
	if o.DisableDownload {
		return ""
	}

	downloadLock.Lock()
	defer downloadLock.Unlock()
	if c := findChromeBinary(installDir); c != "" && isExecutable(c) {
		return c
	}
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		cloakLog.Warn(fmt.Sprintf("Failed to install CloakBrowser %s (%s): %v", tag, plat, err))
		return ""
	}
	archiveName := fmt.Sprintf("cloakbrowser-%s.tar.gz", plat)
	directBase := fmt.Sprintf("https://github.com/%s/releases/download/%s", CloakBrowserRepo, tag)
	mirror := strings.TrimSpace(o.Mirror)
	if mirror == "" {
		mirror = strings.TrimSpace(os.Getenv("SELFHOST_MIRROR"))
	}
	if mirror != "" && !strings.HasPrefix(mirror, "https://") {
		cloakLog.Warn("Ignoring non-HTTPS SELFHOST_MIRROR for CloakBrowser download")
		mirror = ""
	}
	downloadBase := directBase
	if mirror != "" {
		downloadBase = mirror + directBase
	}
	tmpDir, err := os.MkdirTemp(baseDir, ".cb-dl-")
	if err != nil {
		cloakLog.Warn(fmt.Sprintf("Failed to install CloakBrowser %s (%s): %v", tag, plat, err))
		return ""
	}
	defer os.RemoveAll(tmpDir)

	final, err := func() (string, error) {
		cloakLog.Info(fmt.Sprintf("Downloading CloakBrowser %s (%s)...", tag, plat))
		// Prefer SHA256SUMS from github.com so a mirror cannot forge both binary and hash.
		sums, err := httpGetBytes(directBase+"/SHA256SUMS", 25*time.Second)
		if err != nil {
			if mirror == "" {
				return "", err
			}
			if sums, err = httpGetBytes(downloadBase+"/SHA256SUMS", 25*time.Second); err != nil {
				return "", err
			}
		}
		expected := parseSHA256Sums(string(sums), archiveName)
		if expected == "" {
			return "", fmt.Errorf("SHA256SUMS missing entry for %s", archiveName)
		}
		archivePath := filepath.Join(tmpDir, archiveName)
		actual, err := httpDownloadFile(downloadBase+"/"+archiveName, archivePath, 300*time.Second)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(actual, expected) {
			return "", fmt.Errorf("CloakBrowser checksum mismatch for %s: expected %s, got %s", archiveName, expected, actual)
		}
		extractDir := filepath.Join(tmpDir, "extracted")
		if err := os.MkdirAll(extractDir, 0o755); err != nil {
			return "", err
		}
		if err := safeExtractTarGz(archivePath, extractDir); err != nil {
			return "", err
		}
		_ = os.Remove(archivePath)
		chrome := findChromeBinary(extractDir)
		if chrome == "" {
			return "", fmt.Errorf("CloakBrowser archive %s did not contain 'chrome' binary", archiveName)
		}
		if st, err := os.Stat(chrome); err == nil {
			_ = os.Chmod(chrome, st.Mode()|0o111)
		}
		if _, err := os.Stat(installDir); err == nil {
			_ = os.RemoveAll(installDir)
		}
		if err := os.Rename(extractDir, installDir); err != nil {
			return "", err
		}
		bin := findChromeBinary(installDir)
		cloakLog.Info(fmt.Sprintf("CloakBrowser %s verified & cached at %s", tag, bin))
		return bin, nil
	}()
	if err != nil {
		cloakLog.Warn(fmt.Sprintf("Failed to install CloakBrowser %s (%s): %v", tag, plat, err))
		return ""
	}
	return final
}
