// Package version mirrors backend/_version.py: the build version, stamped at release time.
package version

import "os"

// Stamped is set with -ldflags "-X github.com/genguzzz/oci-signup-helper/internal/version.Stamped=vX.Y.Z".
var Stamped = ""

// Version returns the stamped version, else SELFHOST_BUILD_VERSION, else "dev".
func Version() string {
	if Stamped != "" {
		return Stamped
	}
	if v := os.Getenv("SELFHOST_BUILD_VERSION"); v != "" {
		return v
	}
	return "dev"
}
