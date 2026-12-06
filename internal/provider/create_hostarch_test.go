package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cloudbase/garm-provider-common/params"
	"github.com/docker/docker/api/types/network"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

// assertNoDockerSideEffects fails if a rejected CreateInstance touched the daemon
// beyond its read-only version query: no pull, container, exec or network.
func assertNoDockerSideEffects(t *testing.T, p *Provider, fake *docker.FakeClient) {
	t.Helper()
	if n := listAll(t, p); n != 0 {
		t.Errorf("rejection left %d containers behind, want 0", n)
	}
	if len(fake.Created) != 0 {
		t.Errorf("rejection must not create a container, got %d creates", len(fake.Created))
	}
	if len(fake.PulledImages) != 0 {
		t.Errorf("rejection must not pull an image, got %v", fake.PulledImages)
	}
	if len(fake.Execs) != 0 {
		t.Errorf("rejection must not deliver credentials, got %d execs", len(fake.Execs))
	}
	nets, err := fake.NetworkList(context.Background(), network.ListOptions{})
	if err != nil {
		t.Fatalf("NetworkList returned unexpected error: %v", err)
	}
	if len(nets) != 0 {
		t.Errorf("rejection must not create a network, got %d", len(nets))
	}
}

// TestCreateInstanceRejectsArchMismatch covers a pool whose arch differs from the
// Docker host's. The daemon resolves every image to its own platform, so creating it
// would run a host-arch runner labeled with the pool's arch.
func TestCreateInstanceRejectsArchMismatch(t *testing.T) {
	tests := []struct {
		name       string
		poolArch   params.OSArch
		daemonArch string
	}{
		{"amd64 pool on arm64 host", params.Amd64, "arm64"},
		{"arm64 pool on amd64 host", params.Arm64, "amd64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTestProvider(t)
			fake.ServerArch = tt.daemonArch
			// Never contacted: the arch check runs before any credential fetch.
			b := jitBootstrap("https://metadata.invalid/")
			b.OSArch = tt.poolArch

			_, err := p.CreateInstance(context.Background(), b)
			if err == nil {
				t.Fatal("expected an arch mismatch error, got nil")
			}
			want := `pool arch "` + string(tt.poolArch) + `" does not match the Docker host arch "` + tt.daemonArch + `"`
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error = %q, want it to contain %q", err, want)
			}
			assertNoDockerSideEffects(t, p, fake)
		})
	}
}

// TestCreateInstanceFailsClosedWhenHostArchUnknown covers a daemon whose arch cannot
// be read: CreateInstance must fail rather than create an unverified runner.
func TestCreateInstanceFailsClosedWhenHostArchUnknown(t *testing.T) {
	versionErr := errors.New("version endpoint unavailable")
	tests := []struct {
		name       string
		daemonArch string
		err        error
		wantErr    string
	}{
		{"version query fails", "amd64", versionErr, versionErr.Error()},
		{"empty arch reported", "", nil, "did not report its architecture"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTestProvider(t)
			fake.ServerArch = tt.daemonArch
			fake.ServerVersionErr = tt.err
			b := jitBootstrap("https://metadata.invalid/")

			_, err := p.CreateInstance(context.Background(), b)
			if err == nil {
				t.Fatal("expected an error when the Docker host arch is unknown, got nil")
			}
			if tt.err != nil && !errors.Is(err, tt.err) {
				t.Errorf("error = %v, want it to wrap %v", err, tt.err)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
			assertNoDockerSideEffects(t, p, fake)
		})
	}
}

// TestCreateInstanceQueriesHostArchOnce checks that a matching create proceeds and
// that the daemon arch is cached on the Provider, so a repeat call does not re-query.
func TestCreateInstanceQueriesHostArchOnce(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()

	p, fake := newTestProvider(t)
	for _, name := range []string{"Test-Instance-01", "Test-Instance-02"} {
		b := jitBootstrap(srv.URL)
		b.Name = name
		if _, err := p.CreateInstance(context.Background(), b); err != nil {
			t.Fatalf("CreateInstance(%s) on a matching host returned unexpected error: %v", name, err)
		}
	}
	if fake.ServerVersionCalls != 1 {
		t.Errorf("ServerVersion calls = %d, want 1", fake.ServerVersionCalls)
	}
}
