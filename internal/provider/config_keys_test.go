package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

func TestUnknownConfigKeysAreWarnedAboutOncePerCreate(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newTestProvider(t)
	p.cfg.UnknownKeys = []string{"network.internl", "later"}
	fake.PresentImages[p.cfg.EffectiveRunnerImage("")] = true
	ctx := context.Background()
	const line = "the provider config has keys this version does not know"

	logs := captureLogs(t)
	b := jitBootstrap(srv.URL)
	if _, err := p.CreateInstance(ctx, b); err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	if got := strings.Count(logs.String(), line); got != 1 {
		t.Fatalf("CreateInstance logged the warning %d times, want 1:\n%s", got, logs)
	}
	for _, want := range []string{"level=WARN", `unknown_keys="network.internl, later"`, "count=2"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("warning lacks %s", want)
		}
	}

	// GARM calls these on every consolidation pass and for every runner it reaps.
	logs.Reset()
	for range 3 {
		if _, err := p.ListInstances(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.GetInstance(ctx, b.Name); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteInstance(ctx, b.Name); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), line) {
		t.Error("a call other than CreateInstance or GetVersion logged the warning")
	}

	// The documented way to check a config by hand.
	p.GetVersion(ctx)
	if !strings.Contains(logs.String(), line) {
		t.Error("GetVersion did not log the warning")
	}
}

func TestUnknownConfigKeysWarningIsBounded(t *testing.T) {
	p, _ := newTestProvider(t)
	logs := captureLogs(t)
	p.warnUnknownConfigKeys(context.Background(), "GetVersion")
	if logs.Len() != 0 {
		t.Errorf("a config with no unknown key logged: %s", logs)
	}
	for range 500 {
		p.cfg.UnknownKeys = append(p.cfg.UnknownKeys, strings.Repeat("k", spec.SlotTrustMaxBytes))
	}
	p.warnUnknownConfigKeys(context.Background(), "GetVersion")
	if logs.Len() > 4<<10 || !strings.Contains(logs.String(), "count=500") {
		t.Errorf("warning of %d bytes, want a bounded one with the full count: %.300s", logs.Len(), logs)
	}
}
