// Package webui optionally embeds the built SPA (web/dist) into the binary.
//
// The release/deploy build copies web/dist to internal/webui/dist and builds with -tags embedweb,
// so the binary is a single file. Without the tag (tests, go vet) nothing is embedded and the
// server serves web/dist from disk as before.
package webui

import "io/fs"

// FS returns the embedded SPA root and true, or nil and false when the binary was built
// without the embedweb tag.
func FS() (fs.FS, bool) { return embedded() }
