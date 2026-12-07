package server

import (
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/genguzzz/oci-signup-helper/internal/webui"
)

// extraMimeTypes is EXTRA_MIME_TYPES.
var extraMimeTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".mjs":   "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".json":  "application/json; charset=utf-8",
	".map":   "application/json; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".jpg":   "image/jpeg",
	".jpeg":  "image/jpeg",
	".webp":  "image/webp",
	".gif":   "image/gif",
	".ico":   "image/x-icon",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttf":   "font/ttf",
	".wasm":  "application/wasm",
}

// pyMimeTypes holds Python mimetypes defaults that Go's builtin table lacks or spells
// differently. Both tables are overridden by the system mime.types files, as in Python.
var pyMimeTypes = map[string]string{
	".txt":         "text/plain",
	".htm":         "text/html",
	".html":        "text/html",
	".js":          "text/javascript",
	".css":         "text/css",
	".json":        "application/json",
	".xml":         "text/xml",
	".csv":         "text/csv",
	".md":          "text/markdown",
	".pdf":         "application/pdf",
	".zip":         "application/zip",
	".mp4":         "video/mp4",
	".webm":        "video/webm",
	".mp3":         "audio/mpeg",
	".wav":         "audio/x-wav",
	".otf":         "font/otf",
	".bmp":         "image/bmp",
	".avif":        "image/avif",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".gif":         "image/gif",
	".ico":         "image/vnd.microsoft.icon",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".wasm":        "application/wasm",
	".webmanifest": "application/manifest+json",
}

// pyExt is pathlib's Path.suffix ("" for dotfiles like ".hidden").
func pyExt(name string) string {
	base := filepath.Base(name)
	i := strings.LastIndex(base, ".")
	if i <= 0 || i == len(base)-1 {
		return ""
	}
	return base[i:]
}

// pyGuessType is mimetypes.guess_type(name)[0] ("" for None): Python's spelling for the
// common types listed above, else Go's table (which also loads the system mime.types).
// TODO(port): Python's full builtin table and suffix/encoding handling (.tar.gz) are not copied.
func pyGuessType(name string) string {
	ext := strings.ToLower(pyExt(name))
	if ext == "" {
		return ""
	}
	if py, ok := pyMimeTypes[ext]; ok {
		return py
	}
	if t := mime.TypeByExtension(ext); t != "" {
		if mt, _, err := mime.ParseMediaType(t); err == nil {
			return mt
		}
	}
	return ""
}

// guessContentType is _guess_content_type.
func guessContentType(target string) string {
	ext := strings.ToLower(pyExt(target))
	if ct, ok := extraMimeTypes[ext]; ok {
		return ct
	}
	ctype := pyGuessType(target)
	if ctype == "" {
		return "application/octet-stream"
	}
	if strings.HasPrefix(ctype, "text/") || ctype == "application/javascript" || ctype == "application/json" {
		return ctype + "; charset=utf-8"
	}
	return ctype
}

// resolvePath is Path.resolve() (non-strict): symlinks of the existing prefix resolved.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real
	}
	// Resolve the longest existing parent, keep the rest lexically.
	dir, rest := abs, ""
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			return abs
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest)
		}
	}
}

// isRelativeTo is Path.is_relative_to(base).
func isRelativeTo(p, base string) bool {
	if p == base {
		return true
	}
	return strings.HasPrefix(p, strings.TrimSuffix(base, string(filepath.Separator))+string(filepath.Separator))
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// serveStatic is _serve_static: the Vue SPA from web/dist with index.html fallback.
func (q *request) serveStatic(reqPath string) {
	root := resolvePath(q.s.webDist)
	if !isFile(filepath.Join(root, "index.html")) {
		if efs, ok := webui.FS(); ok {
			q.serveEmbeddedStatic(efs, reqPath)
			return
		}
	}
	rel := strings.TrimLeft(pyUnquote(reqPath), "/")
	isIndexFallback := false
	var target string
	if rel == "" {
		target = filepath.Join(root, "index.html")
		isIndexFallback = true
	} else {
		candidate := ""
		if !strings.ContainsRune(rel, 0) {
			candidate = resolvePath(root + string(filepath.Separator) + rel)
		}
		if candidate != "" && isRelativeTo(candidate, root) && isFile(candidate) {
			target = candidate
			isIndexFallback = filepath.Base(target) == "index.html"
		} else {
			target = filepath.Join(root, "index.html")
			isIndexFallback = true
		}
	}
	if !isFile(target) {
		q.sendErrorJSON(404, "not found")
		return
	}
	data, err := os.ReadFile(target)
	if err != nil {
		q.sendErrorJSON(404, "not found")
		return
	}
	ctype := guessContentType(target)
	isHashedAsset := !isIndexFallback && (strings.HasPrefix(rel, "assets/") || strings.Contains("/"+rel, "/assets/"))
	cacheControl := "no-cache"
	if isHashedAsset {
		cacheControl = "public, max-age=31536000, immutable"
	}
	q.sendBody(200, ctype, cacheControl, data, false, nil)
}

// serveEmbeddedStatic serves the SPA embedded in the binary (webui, -tags embedweb) with the same
// index.html fallback and cache headers as the on-disk path. Used when no web/dist is on disk.
func (q *request) serveEmbeddedStatic(efs fs.FS, reqPath string) {
	rel := strings.TrimLeft(pyUnquote(reqPath), "/")
	target := "index.html"
	isIndexFallback := true
	if rel != "" && fs.ValidPath(rel) && !strings.ContainsRune(rel, 0) {
		if st, err := fs.Stat(efs, rel); err == nil && st.Mode().IsRegular() {
			target = rel
			isIndexFallback = path.Base(rel) == "index.html"
		}
	}
	data, err := fs.ReadFile(efs, target)
	if err != nil {
		q.sendErrorJSON(404, "not found")
		return
	}
	isHashedAsset := !isIndexFallback && (strings.HasPrefix(rel, "assets/") || strings.Contains("/"+rel, "/assets/"))
	cacheControl := "no-cache"
	if isHashedAsset {
		cacheControl = "public, max-age=31536000, immutable"
	}
	q.sendBody(200, guessContentType(target), cacheControl, data, false, nil)
}

// serveRunScreenshot is _serve_run_screenshot.
func (q *request) serveRunScreenshot(path string) {
	rawRel := path[len("/api/screenshots/"):]
	parts := strings.Split(rawRel, "/")
	if len(parts) != 3 {
		q.sendErrorJSON(400, "invalid screenshot path")
		return
	}
	for _, p := range parts {
		if p == "" {
			q.sendErrorJSON(400, "invalid screenshot path")
			return
		}
	}
	for _, seg := range parts {
		if strings.Contains(seg, "..") || seg == "." || !safePathSegmentRE.MatchString(seg) {
			q.sendErrorJSON(400, "invalid screenshot path")
			return
		}
	}
	baseDir := resolvePath(filepath.Join(q.s.Cfg.DataDir, "screenshots"))
	candidate := resolvePath(filepath.Join(baseDir, parts[0], parts[1], parts[2]))
	if !isRelativeTo(candidate, baseDir) {
		q.sendErrorJSON(400, "invalid screenshot path")
		return
	}
	if !isFile(candidate) {
		q.sendErrorJSON(404, "screenshot not found")
		return
	}
	data, err := os.ReadFile(candidate)
	if err != nil {
		q.sendErrorJSON(404, "screenshot not found")
		return
	}
	q.sendBody(200, "image/png", "no-store", data, false, nil)
}
