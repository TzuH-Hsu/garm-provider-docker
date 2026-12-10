package config

import (
	"reflect"
	"testing"
)

func TestLoadDindCacheDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if !reflect.DeepEqual(cfg.DindCache, defaultDindCache()) {
		t.Errorf("DindCache = %+v, want the defaults %+v", cfg.DindCache, defaultDindCache())
	}
	if cfg.DindCache.Enabled {
		t.Error("the DinD image cache must be off by default")
	}
}

func TestLoadDindCache(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr bool
		check   func(t *testing.T, d DindCache)
	}{
		{name: "enabled with defaults", toml: "[dind_cache]\nenabled = true\n", check: func(t *testing.T, d DindCache) {
			if !d.Enabled || d.SlotsPerPool != 1 || d.MaxSizeGiB != 20 || d.MinFreeGiB != 10 || d.MaxIdleDays != 14 || d.Retain != DindCacheRetainPulled || d.ScrubTimeoutSeconds != 300 {
				t.Errorf("DindCache = %+v", d)
			}
		}},
		{name: "every key set", toml: "[dind_cache]\nenabled = true\nslots_per_pool = 4\nmax_size_gib = 50\nmin_free_gib = 0\nmax_idle_days = 0\nretain = \"all\"\nscrub_timeout_seconds = 600\n", check: func(t *testing.T, d DindCache) {
			if d.SlotsPerPool != 4 || d.MaxSizeGiB != 50 || d.MinFreeGiB != 0 || d.MaxIdleDays != 0 || d.Retain != DindCacheRetainAll || d.ScrubTimeoutSeconds != 600 {
				t.Errorf("DindCache = %+v", d)
			}
		}},
		{name: "disabled table is not validated", toml: "[dind_cache]\nslots_per_pool = 99\n"},
		{name: "slots too low", toml: "[dind_cache]\nenabled = true\nslots_per_pool = 0\n", wantErr: true},
		{name: "slots too high", toml: "[dind_cache]\nenabled = true\nslots_per_pool = 9\n", wantErr: true},
		{name: "max size zero", toml: "[dind_cache]\nenabled = true\nmax_size_gib = 0\n", wantErr: true},
		{name: "min free negative", toml: "[dind_cache]\nenabled = true\nmin_free_gib = -1\n", wantErr: true},
		{name: "idle negative", toml: "[dind_cache]\nenabled = true\nmax_idle_days = -1\n", wantErr: true},
		{name: "unknown retain", toml: "[dind_cache]\nenabled = true\nretain = \"built\"\n", wantErr: true},
		{name: "scrub timeout too short", toml: "[dind_cache]\nenabled = true\nscrub_timeout_seconds = 29\n", wantErr: true},
		{name: "scrub timeout past the wedge bound", toml: "[dind_cache]\nenabled = true\nscrub_timeout_seconds = 601\n", wantErr: true},
		{name: "trust defaults", toml: "[dind_cache]\nenabled = true\n", check: func(t *testing.T, d DindCache) {
			if d.Untrusted != DindCacheUntrustedWipe || !d.TrustEnforced() {
				t.Errorf("untrusted = %q, TrustEnforced = %v, want wipe and enforced", d.Untrusted, d.TrustEnforced())
			}
			if !reflect.DeepEqual(d.TrustedEvents, []string{"push", "schedule", "workflow_dispatch", "merge_group"}) {
				t.Errorf("trusted_events = %v", d.TrustedEvents)
			}
			if !reflect.DeepEqual(d.UntrustedActors, []string{"dependabot[bot]", "renovate[bot]"}) {
				t.Errorf("untrusted_actors = %v", d.UntrustedActors)
			}
		}},
		{name: "trust keys set", toml: "[dind_cache]\nenabled = true\ntrusted_events = [\"push\"]\nuntrusted_actors = [\"my-bot[bot]\", \"someone\"]\nuntrusted = \"keep\"\n", check: func(t *testing.T, d DindCache) {
			if d.TrustEnforced() || len(d.TrustedEvents) != 1 || len(d.UntrustedActors) != 2 {
				t.Errorf("DindCache = %+v", d)
			}
		}},
		{name: "empty trusted events wipe every slot", toml: "[dind_cache]\nenabled = true\ntrusted_events = []\n", check: func(t *testing.T, d DindCache) {
			if len(d.TrustedEvents) != 0 || !d.TrustEnforced() {
				t.Errorf("DindCache = %+v", d)
			}
		}},
		{name: "unknown untrusted", toml: "[dind_cache]\nenabled = true\nuntrusted = \"warn\"\n", wantErr: true},
		{name: "event with a space", toml: "[dind_cache]\nenabled = true\ntrusted_events = [\"push pull_request\"]\n", wantErr: true},
		{name: "event in upper case", toml: "[dind_cache]\nenabled = true\ntrusted_events = [\"Push\"]\n", wantErr: true},
		{name: "actor with a space", toml: "[dind_cache]\nenabled = true\nuntrusted_actors = [\"a b\"]\n", wantErr: true},
		{name: "actor with a shell metacharacter", toml: "[dind_cache]\nenabled = true\nuntrusted_actors = [\"bot*\"]\n", wantErr: true},
		{name: "disabled trust keys are not validated", toml: "[dind_cache]\nuntrusted = \"maybe\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(writeConfig(t, tt.toml))
			if tt.wantErr {
				if err == nil {
					t.Fatal("Load returned nil, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load returned unexpected error: %v", err)
			}
			if tt.check != nil {
				tt.check(t, cfg.DindCache)
			}
		})
	}
}

// TestDindCacheScrubBoundStaysUnderTheHelperWedgeBound keeps the scrub helper, with
// the provider's wait slack, shorter than the 15 minutes at which a running helper is
// reaped as wedged, so no cleanup can release a slot under a live scrub daemon.
func TestDindCacheScrubBoundStaysUnderTheHelperWedgeBound(t *testing.T) {
	const wedgeBoundSeconds = 15 * 60
	if MaxDindCacheScrubTimeoutSeconds+30 >= wedgeBoundSeconds {
		t.Errorf("MaxDindCacheScrubTimeoutSeconds = %d is too close to the %d s wedge bound", MaxDindCacheScrubTimeoutSeconds, wedgeBoundSeconds)
	}
}

func TestDindCacheTrustListIsBounded(t *testing.T) {
	d := defaultDindCache()
	d.Enabled = true
	for range maxDindCacheTrustListLen {
		d.TrustedEvents = append(d.TrustedEvents, "push")
	}
	if err := d.validate(); err == nil {
		t.Error("an over-long trusted_events list was accepted")
	}
}

func TestDindCacheTrustNotEnforcedWhenDisabled(t *testing.T) {
	if (DindCache{Untrusted: DindCacheUntrustedWipe}).TrustEnforced() {
		t.Error("trust is enforced with the cache disabled")
	}
}
