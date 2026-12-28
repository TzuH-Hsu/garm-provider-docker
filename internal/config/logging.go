package config

import (
	"fmt"
	"slices"
	"strings"
)

// allLogLevels is every valid [logging] level value: GARM's own [logging]
// log_level values, plus "warning", which internal/logging.ParseLevel also
// accepts. The empty string means info, like an omitted key.
var allLogLevels = []string{"debug", "info", "warn", "warning", "error"}

// Logging is the [logging] table. GARM keeps a provider's stderr only when the
// call fails, so a log file is the only record of a successful call.
type Logging struct {
	// File is an absolute path the provider appends every log line to, in
	// addition to stderr. Empty disables it. An unusable path never fails a
	// GARM call. See internal/logging.NewWithFileAt.
	File string `toml:"file"`

	// Level is the log level for stderr and File. Empty means info. The
	// GARM_PROVIDER_DOCKER_LOG_LEVEL environment variable overrides it (see
	// internal/logging.ResolveLevel). GARM never passes a GARM* variable to a
	// provider, so this key is how GARM's calls get another level.
	Level string `toml:"level"`
}

func (l Logging) validate() error {
	if l.Level != "" && !slices.Contains(allLogLevels, l.Level) {
		return fmt.Errorf("level %q is invalid: must be one of %s", l.Level, strings.Join(allLogLevels, ", "))
	}
	return nil
}
