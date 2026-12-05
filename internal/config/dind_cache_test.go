package config

import "testing"

func TestLoadDindCacheDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if cfg.DindCache != defaultDindCache() {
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
