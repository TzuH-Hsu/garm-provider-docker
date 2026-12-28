package provider

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCreateInstanceCredentialPathFailureLogsNoToken: a create that fails on a rejected
// instance token, and whose rollback fails too, must not log the token.
func TestCreateInstanceCredentialPathFailureLogsNoToken(t *testing.T) {
	const (
		correctToken = "correct-super-secret-instance-token"
		wrongToken   = "wrong-super-secret-instance-token"
	)

	// The metadata server answers 401 to any token but correctToken.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+correctToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("should not be reached"))
	}))
	defer srv.Close()

	p, fake := newTestProvider(t)
	// Fail the rollback as well, so at least one line is logged.
	fake.VolumeRemoveErr = errors.New("simulated volume-remove failure to force a rollback-failure log line")

	// Capture every slog record emitted during the call.
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	b := jitBootstrap(srv.URL)
	b.InstanceToken = wrongToken // the "credential-bearing" value under test

	if _, err := p.CreateInstance(context.Background(), b); err == nil {
		t.Fatal("expected CreateInstance to fail (bad instance token + forced rollback failure), got nil error")
	}

	logged := buf.String()
	if logged == "" {
		t.Fatal("expected at least one log line from the forced rollback failure, got none — test setup did not exercise the intended path")
	}
	t.Logf("captured log output:\n%s", logged)

	if strings.Contains(logged, wrongToken) {
		t.Errorf("REDACTION FAILURE: log output contains the instance token %q:\n%s", wrongToken, logged)
	}
	if strings.Contains(logged, correctToken) {
		t.Errorf("REDACTION FAILURE: log output contains the metadata server's expected token %q:\n%s", correctToken, logged)
	}
}

// TestCreateInstanceHappyPathLogsNoToken: a successful create logs too (the
// resolved-caches line in cache.go, for example) and must not log the token.
func TestCreateInstanceHappyPathLogsNoToken(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()

	p, _ := newTestProvider(t)

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	if _, err := p.CreateInstance(context.Background(), jitBootstrap(srv.URL)); err != nil {
		t.Fatalf("CreateInstance returned unexpected error: %v", err)
	}

	logged := buf.String()
	if strings.Contains(logged, testInstanceToken) {
		t.Errorf("REDACTION FAILURE: happy-path log output contains the instance token:\n%s", logged)
	}
	if strings.Contains(logged, srv.URL) {
		t.Errorf("log output leaks the metadata URL:\n%s", logged)
	}
}
