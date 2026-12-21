// Package logging builds the provider's slog logger. Logs go to stderr because
// stdout carries the JSON GARM parses.
//
// Credentials must never be logged. Keep them out of log call arguments, pass
// derived error text through Redact, and pass a runner container's own output
// through SafeLogLines.
package logging

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
)

// LevelEnvVar overrides the [logging] level from the config file, so an operator
// can debug one invocation without editing the shared config file. It is also
// the only setting that applies before the config has loaded. GARM never passes
// a variable whose name starts with GARM to a provider, so it reaches GARM's
// calls only through a wrapper script.
const LevelEnvVar = "GARM_PROVIDER_DOCKER_LOG_LEVEL"

// ResolveLevel returns the effective level once the config has loaded: the
// LevelEnvVar level when ParseLevel recognises its value, else ParseLevel of
// configured, the validated [logging] level (empty means info). An empty, blank
// or unrecognised LevelEnvVar counts as unset: a typo in the override must not
// replace a deliberate config level.
func ResolveLevel(configured string) slog.Level {
	if level, ok := parseKnownLevel(os.Getenv(LevelEnvVar)); ok {
		return level
	}
	return ParseLevel(configured)
}

// New returns a text logger that writes to stderr at the LevelFromEnv level.
func New() *slog.Logger {
	return NewAt(LevelFromEnv())
}

// NewAt is New with an explicit level, for the detached status watcher, which
// starts with an empty environment.
func NewAt(level slog.Level) *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		Level: level,
	}))
}

// LevelFromEnv returns ParseLevel of LevelEnvVar.
func LevelFromEnv() slog.Level {
	return ParseLevel(os.Getenv(LevelEnvVar))
}

// ParseLevel maps debug, info, warn, warning or error, in any case, to a
// slog.Level. Anything else means LevelInfo: a typo should neither silence output
// nor crash the provider.
func ParseLevel(name string) slog.Level {
	level, _ := parseKnownLevel(name)
	return level
}

// parseKnownLevel is ParseLevel that also reports whether name was one of the
// recognised names. An unrecognised name returns LevelInfo and false.
func parseKnownLevel(name string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}

const redactedPlaceholder = "[REDACTED]"

// Redact returns s with every occurrence of secret replaced by a placeholder. An
// empty secret leaves s unchanged.
func Redact(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, redactedPlaceholder)
}

// QuoteURL returns raw quoted for an error or log message, or a note instead of the
// value when raw could hold a password (user:password@). It looks for '@', and for
// '%', which can encode one, instead of parsing raw, because a URL that does not
// parse can hold a password too.
func QuoteURL(raw string) string {
	if HasPossibleUserinfo(raw) {
		return "(value not shown: it may contain a password)"
	}
	return strconv.Quote(raw)
}

// HasPossibleUserinfo reports whether QuoteURL hides raw. A caller must then also
// leave out the error of parsing raw, which repeats parts of it.
func HasPossibleUserinfo(raw string) bool {
	return strings.ContainsAny(raw, "@%")
}
