package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
	"github.com/xeipuuv/gojsonschema"
)

// loadHostGC writes a minimal config with the given [host_gc] body and loads it.
func loadHostGC(t *testing.T, body string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "runner_image = \"ghcr.io/example/runner@sha256:" + strings.Repeat("a", 64) + "\"\n"
	if body != "" {
		content += "[host_gc]\n" + body + "\n"
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestLoadHostGCDefaults(t *testing.T) {
	cfg, err := loadHostGC(t, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := cfg.HostGC, defaultHostGC(); got != want {
		t.Fatalf("HostGC = %+v, want the documented defaults %+v", got, want)
	}
	if cfg.HostGC.EffectiveMode() != HostGCModeLog {
		t.Fatalf("EffectiveMode = %q, want log (the first release's default)", cfg.HostGC.EffectiveMode())
	}
	if cfg.HostGC.VolumeGrace() < timing.MinVolumeGrace {
		t.Fatalf("default volume grace %v is below the floor %v", cfg.HostGC.VolumeGrace(), timing.MinVolumeGrace)
	}
}

func TestHostGCZeroValueIsOff(t *testing.T) {
	var h HostGC
	if h.EffectiveMode() != HostGCModeOff {
		t.Fatalf("a hand-built zero HostGC must be off, got %q", h.EffectiveMode())
	}
	if err := h.validate(); err != nil {
		t.Fatalf("zero HostGC must validate: %v", err)
	}
}

func TestLoadHostGCValidation(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "log", body: `mode = "log"`},
		{name: "off", body: `mode = "off"`},
		{name: "act", body: `mode = "act"`},
		{name: "unknown mode", body: `mode = "dry"`, wantErr: "mode"},
		{name: "grace below the in-flight floor", body: "volume_grace_minutes = 24", wantErr: "volume_grace_minutes"},
		{name: "grace at the floor", body: "volume_grace_minutes = 25"},
		{name: "grace above the ceiling", body: "volume_grace_minutes = 1441", wantErr: "volume_grace_minutes"},
		{name: "image grace zero", body: "image_grace_hours = 0", wantErr: "image_grace_hours"},
		{name: "image grace too long", body: "image_grace_hours = 721", wantErr: "image_grace_hours"},
		{name: "evidenced grace zero", body: "evidenced_image_grace_days = 0", wantErr: "evidenced_image_grace_days"},
		{name: "evidenced grace too long", body: "evidenced_image_grace_days = 91", wantErr: "evidenced_image_grace_days"},
		{name: "keep previous zero", body: "keep_previous_images = 0"},
		{name: "keep previous four", body: "keep_previous_images = 4", wantErr: "keep_previous_images"},
		{name: "probe off", body: "probe_interval_minutes = 0"},
		{name: "probe too often", body: "probe_interval_minutes = 4", wantErr: "probe_interval_minutes"},
		{name: "probe too rare", body: "probe_interval_minutes = 1441", wantErr: "probe_interval_minutes"},
		{name: "soft percent zero", body: "soft_free_percent = 0", wantErr: "soft_free_percent"},
		{name: "hard above soft", body: "hard_free_percent = 30", wantErr: "hard_free_percent"},
		{name: "hard cap above soft cap", body: "hard_free_cap_gib = 60", wantErr: "hard_free_cap_gib"},
		{name: "cap zero", body: "hard_free_cap_gib = 0", wantErr: "hard_free_cap_gib"},
		{name: "hard inodes above soft", body: "hard_free_inodes_percent = 11", wantErr: "hard_free_inodes_percent"},
		{name: "negative reserve", body: "job_reserve_gib = -1", wantErr: "job_reserve_gib"},
		{name: "layer filesystem use", body: `layer_filesystem = "use"`},
		{name: "layer filesystem ignore", body: `layer_filesystem = "ignore"`},
		{name: "layer filesystem unknown", body: `layer_filesystem = "count"`, wantErr: "layer_filesystem"},
		{name: "refuse with act", body: "mode = \"act\"\nhard_pressure_action = \"refuse\""},
		{name: "refuse needs act", body: `hard_pressure_action = "refuse"`, wantErr: `needs mode = "act"`},
		{name: "refuse needs the probe", body: "mode = \"act\"\nhard_pressure_action = \"refuse\"\nprobe_interval_minutes = 0", wantErr: "probe_interval_minutes"},
		{name: "unknown hard pressure action", body: `hard_pressure_action = "block"`, wantErr: "hard_pressure_action"},
		{name: "evict pressure is not available yet", body: `evict_current_caches = "pressure"`, wantErr: "not available in this release"},
		{name: "off skips the rest", body: "mode = \"off\"\nvolume_grace_minutes = 1"},
		{name: "off skips refuse", body: "mode = \"off\"\nhard_pressure_action = \"refuse\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadHostGC(t, tt.body)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load error = %v, want one naming %q", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), "[host_gc]") {
				t.Fatalf("Load error %q does not name the table", err)
			}
		})
	}
}

func TestHostGCThresholds(t *testing.T) {
	h := defaultHostGC()
	const gib = int64(1) << 30
	// 1 TiB: 20% is 204.8 GiB, so the 50 GiB cap applies.
	if got := h.SoftFreeBytes(1024 * gib); got != 50*gib {
		t.Fatalf("SoftFreeBytes(1TiB) = %d, want the cap", got)
	}
	// 100 GiB: 10% is 10 GiB, under the 20 GiB cap.
	if got := h.HardFreeBytes(100 * gib); got != 10*gib {
		t.Fatalf("HardFreeBytes(100GiB) = %d, want 10%%", got)
	}
}

func TestHostGCSchemaMatchesTheLoader(t *testing.T) {
	schema, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(JSONSchema()))
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	cases := map[string]bool{
		`{"runner_image":"x","host_gc":{}}`:                                                                        true,
		`{"runner_image":"x","host_gc":{"mode":"off"}}`:                                                            true,
		`{"runner_image":"x","host_gc":{"probe_interval_minutes":0}}`:                                              true,
		`{"runner_image":"x","host_gc":{"probe_interval_minutes":5}}`:                                              true,
		`{"runner_image":"x","host_gc":{"layer_filesystem":"use"}}`:                                                true,
		`{"runner_image":"x","host_gc":{"mode":"act"}}`:                                                            true,
		`{"runner_image":"x","host_gc":{"mode":"act","hard_pressure_action":"refuse"}}`:                            true,
		`{"runner_image":"x","host_gc":{"mode":"off","hard_pressure_action":"refuse"}}`:                            true,
		`{"runner_image":"x","host_gc":{"mode":"log","hard_pressure_action":"refuse"}}`:                            false,
		`{"runner_image":"x","host_gc":{"mode":"act","hard_pressure_action":"refuse","probe_interval_minutes":0}}`: false,
		`{"runner_image":"x","host_gc":{"hard_pressure_action":"block"}}`:                                          false,
		`{"runner_image":"x","host_gc":{"probe_interval_minutes":3}}`:                                              false,
		`{"runner_image":"x","host_gc":{"volume_grace_minutes":10}}`:                                               false,
		`{"runner_image":"x","host_gc":{"hard_pressure_action":"refuse"}}`:                                         false,
		`{"runner_image":"x","host_gc":{"evict_current_caches":"pressure"}}`:                                       false,
		`{"runner_image":"x","host_gc":{"grace":30}}`:                                                              false,
	}
	for doc, wantValid := range cases {
		res, err := schema.Validate(gojsonschema.NewStringLoader(doc))
		if err != nil {
			t.Fatalf("validate %s: %v", doc, err)
		}
		if res.Valid() != wantValid {
			t.Errorf("schema validity of %s = %v, want %v (%v)", doc, res.Valid(), wantValid, res.Errors())
		}
	}
}
