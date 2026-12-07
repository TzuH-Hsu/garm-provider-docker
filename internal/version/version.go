// Package version holds the provider's build-time version metadata.
package version

import "strings"

// Version is the provider's version string. It is overridden at build time
// via:
//
//	-ldflags "-X github.com/TzuH-Hsu/garm-provider-docker/internal/version.Version=v1.2.3"
//
// A build that stamps main.Version instead (the GARM container image builds
// every listed provider that way) reaches it through UseMainStamp.
var Version = "v0.0.0-unknown"

// UseMainStamp makes a non-blank main.Version stamp the reported version.
// A blank stamp leaves Version as it is.
func UseMainStamp(mainStamp string) {
	Version = resolve(mainStamp, Version)
}

// resolve returns the main package stamp when one was set, otherwise the
// package stamp.
func resolve(mainStamp, pkgStamp string) string {
	if s := strings.TrimSpace(mainStamp); s != "" {
		return s
	}
	return pkgStamp
}
