//go:build !embedweb

package webui

import "io/fs"

func embedded() (fs.FS, bool) { return nil, false }
