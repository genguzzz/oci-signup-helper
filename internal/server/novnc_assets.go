package server

// backend/novnc_assets.py: fast loading for the bundled noVNC viewer.
//
// noVNC ships as ~50 small ES modules. A browser discovers them one import level at a time
// and, with no-cache, revalidates each one. Three fixes, all transparent to noVNC itself:
//   - files are served under a content version (/novnc/v/<version>/...) and marked immutable;
//   - vnc.html gets <link rel="modulepreload"> tags for its whole import graph;
//   - text files are sent gzip-compressed, each compressed once.

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	EntryModule    = "app/ui.js"
	VersionLength  = 12
	ImmutableCache = "public, max-age=31536000, immutable"
	GzipMinBytes   = 1024
)

// GzipTypes is GZIP_TYPES (content-type prefixes).
var GzipTypes = []string{"text/", "application/javascript", "application/json", "image/svg+xml"}

var (
	importRE = regexp.MustCompile(`(?:\bimport|\bexport)\s*(?:[^'";]*?\bfrom\s*)?['"]([^'"]+\.js)['"]`)

	gzipMu    sync.Mutex
	gzipCache = map[string][]byte{}

	versionMu    sync.Mutex
	versionCache = map[string]string{}
	graphMu      sync.Mutex
	graphCache   = map[string][]string{}
)

// AssetVersion is asset_version(root): a short hash over every file's path, size and mtime
// under root ("" if missing). Cached per root for the life of the process (lru_cache).
func AssetVersion(root string) string {
	versionMu.Lock()
	defer versionMu.Unlock()
	if v, ok := versionCache[root]; ok {
		return v
	}
	v := computeAssetVersion(root)
	versionCache[root] = v
	return v
}

func computeAssetVersion(root string) string {
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return ""
	}
	digest := sha256.New()
	// os.walk(root): top-down, sorted dirnames and filenames, symlinked dirs not followed.
	var walk func(dir, relDir string)
	walk = func(dir, relDir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		var dirs, files []string
		for _, e := range entries {
			isDir := e.IsDir()
			isLink := e.Type()&os.ModeSymlink != 0
			if isLink {
				if st, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && st.IsDir() {
					isDir = true
				}
			}
			if isDir {
				if !isLink {
					dirs = append(dirs, e.Name())
				}
				continue
			}
			files = append(files, e.Name())
		}
		sort.Strings(dirs)
		sort.Strings(files)
		for _, name := range files {
			st, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			rel := name
			if relDir != "" {
				rel = relDir + "/" + name
			}
			fmt.Fprintf(digest, "%s\x00%d\x00%d\n", rel, st.Size(), st.ModTime().UnixNano())
		}
		for _, name := range dirs {
			sub := name
			if relDir != "" {
				sub = relDir + "/" + name
			}
			walk(filepath.Join(dir, name), sub)
		}
	}
	walk(root, "")
	return hex.EncodeToString(digest.Sum(nil))[:VersionLength]
}

// ModuleGraph is module_graph(root, entry): every ES module reachable from entry by static
// imports, as paths relative to root. Cached per (root, entry).
func ModuleGraph(root, entry string) []string {
	key := root + "\x00" + entry
	graphMu.Lock()
	defer graphMu.Unlock()
	if g, ok := graphCache[key]; ok {
		return g
	}
	g := computeModuleGraph(root, entry)
	graphCache[key] = g
	return g
}

// pyNormpath is posixpath.normpath.
func pyNormpath(p string) string {
	if p == "" {
		return "."
	}
	initial := 0
	if strings.HasPrefix(p, "/") {
		initial = 1
		if strings.HasPrefix(p, "//") && !strings.HasPrefix(p, "///") {
			initial = 2
		}
	}
	var comps []string
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." {
			continue
		}
		if c != ".." || (initial == 0 && len(comps) == 0) || (len(comps) > 0 && comps[len(comps)-1] == "..") {
			comps = append(comps, c)
		} else if len(comps) > 0 {
			comps = comps[:len(comps)-1]
		}
	}
	out := strings.Repeat("/", initial) + strings.Join(comps, "/")
	if out == "" {
		return "."
	}
	return out
}

func computeModuleGraph(root, entry string) []string {
	seen := []string{}
	seenSet := map[string]bool{}
	stack := []string{entry}
	for len(stack) > 0 {
		rel := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seenSet[rel] {
			continue
		}
		source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		seen = append(seen, rel)
		seenSet[rel] = true
		here := path.Dir(rel)
		if here == "." {
			here = ""
		}
		for _, m := range importRE.FindAllStringSubmatch(string(source), -1) {
			spec := m[1]
			if strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") {
				joined := spec
				if !strings.HasPrefix(spec, "/") && here != "" {
					joined = here + "/" + spec
				}
				target := strings.TrimLeft(pyNormpath(joined), "/")
				if !strings.HasPrefix(target, "..") {
					stack = append(stack, target)
				}
			}
		}
	}
	return seen
}

// WithModulePreload inserts <link rel="modulepreload"> tags (relative URLs) before </head>.
func WithModulePreload(html []byte, modules []string) []byte {
	marker := []byte("</head>")
	if len(modules) == 0 || !bytes.Contains(html, marker) {
		return html
	}
	var links strings.Builder
	for _, m := range modules {
		fmt.Fprintf(&links, `<link rel="modulepreload" href="%s">`, m)
	}
	return bytes.Replace(html, marker, append([]byte(links.String()), marker...), 1)
}

// SplitVersion strips a leading "<version>/" from rel; true when it is the current version.
func SplitVersion(rel, version string) (string, bool) {
	head, rest, found := strings.Cut(rel, "/")
	if found && len(head) == VersionLength && strings.Trim(head, "0123456789abcdef") == "" {
		return rest, head == version
	}
	return rel, false
}

// Gzipped gzips body once per key (path + ETag) and reuses the result.
func Gzipped(key string, body []byte) []byte {
	gzipMu.Lock()
	cached, ok := gzipCache[key]
	gzipMu.Unlock()
	if ok {
		return cached
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, 6)
	// mtime=0 (zero ModTime) and OS byte 255, like gzip.compress(..., mtime=0).
	_, _ = zw.Write(body)
	_ = zw.Close()
	cached = buf.Bytes()
	gzipMu.Lock()
	gzipCache[key] = cached
	gzipMu.Unlock()
	return cached
}

// ShouldGzip is should_gzip(content_type, size, accept_encoding).
func ShouldGzip(contentType string, size int, acceptEncoding string) bool {
	if size < GzipMinBytes || !strings.Contains(strings.ToLower(acceptEncoding), "gzip") {
		return false
	}
	for _, p := range GzipTypes {
		if strings.HasPrefix(contentType, p) {
			return true
		}
	}
	return false
}
