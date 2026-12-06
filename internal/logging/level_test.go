package logging

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setLevelEnv sets LevelEnvVar for the test, or unsets it when unset is true.
// It calls t.Setenv first so the original value is restored either way.
func setLevelEnv(t *testing.T, value string, unset bool) {
	t.Helper()
	t.Setenv(LevelEnvVar, value)
	if unset {
		if err := os.Unsetenv(LevelEnvVar); err != nil {
			t.Fatalf("unset %s: %v", LevelEnvVar, err)
		}
	}
}

// TestResolveLevelPrecedence pins the precedence: a LevelEnvVar value that
// ParseLevel recognises (in any case) wins; an empty, blank or unrecognised one
// counts as unset, and the [logging] level from the config applies; otherwise
// info.
func TestResolveLevelPrecedence(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		envUnset   bool
		configured string
		want       slog.Level
	}{
		{name: "env unset, config unset", envUnset: true, configured: "", want: slog.LevelInfo},
		{name: "env unset, config debug", envUnset: true, configured: "debug", want: slog.LevelDebug},
		{name: "env unset, config info", envUnset: true, configured: "info", want: slog.LevelInfo},
		{name: "env unset, config warn", envUnset: true, configured: "warn", want: slog.LevelWarn},
		{name: "env unset, config warning alias", envUnset: true, configured: "warning", want: slog.LevelWarn},
		{name: "env unset, config error", envUnset: true, configured: "error", want: slog.LevelError},
		{name: "env empty, config unset", env: "", configured: "", want: slog.LevelInfo},
		{name: "env empty, config debug", env: "", configured: "debug", want: slog.LevelDebug},
		{name: "env blank, config error", env: "   ", configured: "error", want: slog.LevelError},
		{name: "env debug, config unset", env: "debug", configured: "", want: slog.LevelDebug},
		{name: "env debug, config error", env: "debug", configured: "error", want: slog.LevelDebug},
		{name: "env ERROR in any case, config debug", env: "ERROR", configured: "debug", want: slog.LevelError},
		{name: "env info, config debug", env: "info", configured: "debug", want: slog.LevelInfo},
		// An env value ParseLevel does not recognise is a typo and counts as
		// unset, so the config level still applies.
		{name: "env unknown, config unset", env: "verbose", configured: "", want: slog.LevelInfo},
		{name: "env unknown, config debug", env: "verbose", configured: "debug", want: slog.LevelDebug},
		{name: "env unknown, config info", env: "verbose", configured: "info", want: slog.LevelInfo},
		{name: "env unknown, config warn", env: "verbose", configured: "warn", want: slog.LevelWarn},
		{name: "env unknown, config warning alias", env: "verbose", configured: "warning", want: slog.LevelWarn},
		{name: "env unknown, config error", env: "verbose", configured: "error", want: slog.LevelError},
		{name: "env DEBUG+2 is unknown, config error", env: "DEBUG+2", configured: "error", want: slog.LevelError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setLevelEnv(t, tt.env, tt.envUnset)
			if got := ResolveLevel(tt.configured); got != tt.want {
				t.Errorf("ResolveLevel(%q) with env %q (unset=%v) = %v, want %v",
					tt.configured, tt.env, tt.envUnset, got, tt.want)
			}
		})
	}
}

// TestNewConfiguredWithoutFileUsesTheLevel: with no [logging] file the logger
// writes to stderr only, at the given level, and the closer is safe to call.
func TestNewConfiguredWithoutFileUsesTheLevel(t *testing.T) {
	stderr := captureStderr(t)
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv(LevelEnvVar, "error")

	logger, closer := NewConfigured("", slog.LevelDebug)
	if closer == nil {
		t.Fatal("NewConfigured returned a nil closer")
	}
	if !logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("NewConfigured(\"\", debug) is not debug-enabled; it must use the given level, not " + LevelEnvVar)
	}
	logger.Debug("hello", "k", "v")

	if got := stderr(); !strings.Contains(got, `level=DEBUG msg=hello k=v`) {
		t.Errorf("stderr = %q, want the debug record", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("NewConfigured without a file created %d entries in the working directory", len(entries))
	}
	for i := 0; i < 2; i++ {
		if err := closer.Close(); err != nil {
			t.Errorf("Close() #%d = %v, want nil", i+1, err)
		}
	}
}

// TestNewConfiguredWithFileUsesTheLevel: with a file, records at or above the
// level reach the file and stderr; records below it reach neither.
func TestNewConfiguredWithFileUsesTheLevel(t *testing.T) {
	stderr := captureStderr(t)
	path := filepath.Join(t.TempDir(), "provider.log")
	t.Setenv(LevelEnvVar, "debug")

	logger, closer := NewConfigured(path, slog.LevelWarn)
	logger.Info("dropped")
	logger.Warn("kept")
	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	for name, got := range map[string]string{"file": readFile(t, path), "stderr": stderr()} {
		if !strings.Contains(got, "msg=kept") {
			t.Errorf("%s = %q, want the warn record", name, got)
		}
		if strings.Contains(got, "msg=dropped") {
			t.Errorf("%s = %q, want no info record at level warn", name, got)
		}
	}
}
