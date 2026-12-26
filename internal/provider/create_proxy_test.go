package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/cloudbase/garm-provider-common/params"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// proxyEntries returns the proxy variables among env, sorted.
func proxyEntries(env []string) []string {
	var got []string
	for _, e := range env {
		if name, _, _ := strings.Cut(e, "="); slices.Contains(proxyEnvVars, name) {
			got = append(got, e)
		}
	}
	slices.Sort(got)
	return got
}

// A proxy set on the pool or scale set in GARM reaches the runner and the DinD sidecar.
func TestCreateInstancePassesGarmProxy(t *testing.T) {
	const secret = "s3cret"
	tests := []struct {
		name  string
		proxy params.ProxyConfig
		want  []string
	}{
		{name: "none"},
		{name: "no_proxy alone has no effect", proxy: params.ProxyConfig{NoProxy: "10.0.0.0/8"}},
		{
			name:  "all three",
			proxy: params.ProxyConfig{HTTPProxy: "http://p:3128", HTTPSProxy: "http://u:" + secret + "@p:3129", NoProxy: "localhost,10.0.0.0/8"},
			want: []string{
				"HTTPS_PROXY=http://u:" + secret + "@p:3129", "HTTP_PROXY=http://p:3128", "NO_PROXY=localhost,10.0.0.0/8,127.0.0.1",
				"http_proxy=http://p:3128", "https_proxy=http://u:" + secret + "@p:3129", "no_proxy=localhost,10.0.0.0/8,127.0.0.1",
			},
		},
		{
			name:  "https only",
			proxy: params.ProxyConfig{HTTPSProxy: "http://p:3129"},
			want: []string{
				"HTTPS_PROXY=http://p:3129", "NO_PROXY=localhost,127.0.0.1",
				"https_proxy=http://p:3129", "no_proxy=localhost,127.0.0.1",
			},
		},
		{
			name:  "no_proxy for everything",
			proxy: params.ProxyConfig{HTTPSProxy: "http://p:3129", NoProxy: "*"},
			want:  []string{"HTTPS_PROXY=http://p:3129", "NO_PROXY=*", "https_proxy=http://p:3129", "no_proxy=*"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(prev)
			srv := newJITMetadataServer(t)
			defer srv.Close()
			p, fake := newDindTestProvider(t)
			p.cfg.ExtraSpecs.AllowedEnv = []string{"https_proxy"}
			b := jitBootstrap(srv.URL)
			b.ProxyConfig = tt.proxy
			if tt.proxy.HasProxy() {
				b.ExtraSpecs = json.RawMessage(`{"extra_env": {"https_proxy": "http://from-the-pool"}}`)
			}

			if _, err := p.CreateInstance(context.Background(), b); err != nil {
				t.Fatalf("CreateInstance: %v", err)
			}

			for _, name := range []string{spec.RunnerContainerName(b.Name), spec.DindContainerName(b.Name)} {
				c, err := fake.ContainerInspect(context.Background(), name)
				if err != nil {
					t.Fatal(err)
				}
				if got := proxyEntries(c.Config.Env); !slices.Equal(got, tt.want) {
					t.Errorf("%s proxy variables = %v, want %v", name, got, tt.want)
				}
			}
			if strings.Contains(logs.String(), secret) {
				t.Error("the log shows the proxy's password")
			}
		})
	}
}
