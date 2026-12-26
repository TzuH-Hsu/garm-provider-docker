package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCPUs(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    int64
		wantErr bool
	}{
		{name: "whole number", in: "2", want: 2_000_000_000},
		{name: "fraction", in: "1.5", want: 1_500_000_000},
		{name: "fraction below one", in: "0.5", want: 500_000_000},
		{name: "trailing zeros", in: "2.50", want: 2_500_000_000},
		{name: "smallest limit", in: "0.01", want: 10_000_000},
		{name: "nine decimals", in: "1.000000001", want: 1_000_000_001},
		{name: "zero means unlimited", in: "0", want: 0},
		{name: "zero with decimals means unlimited", in: "0.00", want: 0},
		{name: "whitespace around value is tolerated", in: " 2 ", want: 2_000_000_000},
		{name: "largest whole number", in: "9223372036", want: 9_223_372_036_000_000_000},
		{name: "empty string", in: "", wantErr: true},
		{name: "blank string", in: "  ", wantErr: true},
		{name: "not a number", in: "bogus", wantErr: true},
		{name: "below the smallest limit", in: "0.009", wantErr: true},
		{name: "ten decimals", in: "1.0000000001", wantErr: true},
		{name: "negative rejected", in: "-1", wantErr: true},
		{name: "plus sign rejected", in: "+1", wantErr: true},
		{name: "sign after the point rejected", in: "1.-5", wantErr: true},
		{name: "no digit before the point", in: ".5", wantErr: true},
		{name: "no digit after the point", in: "1.", wantErr: true},
		{name: "two points", in: "1.5.0", wantErr: true},
		{name: "decimal comma", in: "1,5", wantErr: true},
		{name: "exponent", in: "1e3", wantErr: true},
		{name: "ratio", in: "3/2", wantErr: true},
		{name: "unit suffix", in: "500m", wantErr: true},
		{name: "infinity", in: "Inf", wantErr: true},
		{name: "overflow of the whole part", in: "9223372037", wantErr: true},
		{name: "overflow through the fraction", in: "9223372036.9", wantErr: true},
		{name: "overflow of int64", in: "99999999999999999999", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseCPUs(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseCPUs(%q) = %d, nil; want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseCPUs(%q) returned unexpected error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Errorf("ParseCPUs(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

// TestParsePositiveCPUs covers the positive-only parse used for a pool's CPU
// override: every zero spelling is rejected.
func TestParsePositiveCPUs(t *testing.T) {
	for _, in := range []string{"0", "00", "0.0", "-1", ""} {
		if got, err := ParsePositiveCPUs(in); err == nil {
			t.Errorf("ParsePositiveCPUs(%q) = %d, nil; want a rejection (non-positive)", in, got)
		}
	}
	got, err := ParsePositiveCPUs("1.5")
	if err != nil {
		t.Fatalf("ParsePositiveCPUs(1.5) returned unexpected error: %v", err)
	}
	if got != 1_500_000_000 {
		t.Errorf("ParsePositiveCPUs(1.5) = %d, want 1500000000", got)
	}
}

// TestConfigValidateCPUs: a malformed value is rejected in [resources] and in a
// flavor, with an error that names the key.
func TestConfigValidateCPUs(t *testing.T) {
	const digestRef = "ghcr.io/example/runner@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

	tests := []struct {
		name      string
		resources Resources
		flavor    Flavor
		wantErr   string
	}{
		{name: "valid values", resources: Resources{RunnerCPUs: "4", DindCPUs: "1.5"}, flavor: Flavor{RunnerCPUs: "0.5", DindCPUs: "1"}},
		{name: "malformed runner_cpus", resources: Resources{RunnerCPUs: "bogus"}, wantErr: "runner_cpus"},
		{name: "malformed dind_cpus", resources: Resources{DindCPUs: "0.001"}, wantErr: "dind_cpus"},
		{name: "malformed flavor runner_cpus", flavor: Flavor{RunnerCPUs: "bogus"}, wantErr: "runner_cpus"},
		{name: "malformed flavor dind_cpus", flavor: Flavor{DindCPUs: "-1"}, wantErr: "dind_cpus"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validBaseConfig(digestRef, false)
			cfg.Resources = tt.resources
			cfg.Flavors = map[string]Flavor{"f": tt.flavor}
			err := cfg.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() returned unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Validate() succeeded, want error")
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %q does not name the key %q", err, tt.wantErr)
			}
		})
	}
}

func TestConfigEffectiveNanoCPUs(t *testing.T) {
	var cfg Config
	cfg.Resources = Resources{RunnerCPUs: "4", DindCPUs: "2"}
	cfg.Flavors = map[string]Flavor{
		"small":     {RunnerCPUs: "1.5", DindCPUs: "0.5"},
		"empty":     {},
		"unlimited": {RunnerCPUs: "0", DindCPUs: "0"},
	}

	tests := []struct {
		name                 string
		cfg                  Config
		flavorName           string
		wantRunner, wantDind int64
	}{
		{name: "unset is unlimited"},
		{name: "no flavor uses the config-wide value", cfg: cfg, wantRunner: 4_000_000_000, wantDind: 2_000_000_000},
		{name: "unknown flavor uses the config-wide value", cfg: cfg, flavorName: "missing", wantRunner: 4_000_000_000, wantDind: 2_000_000_000},
		{name: "flavor override wins", cfg: cfg, flavorName: "small", wantRunner: 1_500_000_000, wantDind: 500_000_000},
		{name: "flavor without override falls back", cfg: cfg, flavorName: "empty", wantRunner: 4_000_000_000, wantDind: 2_000_000_000},
		{name: "a flavor's 0 lifts the limit, as for memory", cfg: cfg, flavorName: "unlimited"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner, err := tt.cfg.EffectiveRunnerNanoCPUs(tt.flavorName)
			if err != nil {
				t.Fatalf("EffectiveRunnerNanoCPUs(%q) returned unexpected error: %v", tt.flavorName, err)
			}
			if runner != tt.wantRunner {
				t.Errorf("EffectiveRunnerNanoCPUs(%q) = %d, want %d", tt.flavorName, runner, tt.wantRunner)
			}
			dind, err := tt.cfg.EffectiveDindNanoCPUs(tt.flavorName)
			if err != nil {
				t.Fatalf("EffectiveDindNanoCPUs(%q) returned unexpected error: %v", tt.flavorName, err)
			}
			if dind != tt.wantDind {
				t.Errorf("EffectiveDindNanoCPUs(%q) = %d, want %d", tt.flavorName, dind, tt.wantDind)
			}
		})
	}
}

// TestLoadCPUs reads the keys from TOML, so a wrong tag on a struct field fails here.
func TestLoadCPUs(t *testing.T) {
	cfg, err := Load("testdata/full_non_default.toml")
	if err != nil {
		t.Fatalf("Load returned unexpected error: %v", err)
	}
	if want := (Resources{RunnerMemory: "8GiB", DindMemory: "4GiB", RunnerCPUs: "4", DindCPUs: "1.5"}); cfg.Resources != want {
		t.Errorf("Resources = %+v, want %+v", cfg.Resources, want)
	}
	if got := cfg.Flavors["small"]; got.RunnerCPUs != "1" || got.DindCPUs != "0.5" {
		t.Errorf("flavor small CPUs = %q / %q, want 1 / 0.5", got.RunnerCPUs, got.DindCPUs)
	}
}

// TestLoadRejectsUnquotedCPUs: the values are strings, like the memory sizes. A
// bare number must stop the load and name the key, not be dropped.
func TestLoadRejectsUnquotedCPUs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := `runner_image = "ghcr.io/example/runner@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef"

[resources]
runner_cpus = 1.5
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile returned unexpected error: %v", err)
	}
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load succeeded with an unquoted runner_cpus, want an error")
	}
	if !strings.Contains(err.Error(), "runner_cpus") {
		t.Errorf("error %q does not name runner_cpus", err)
	}
}

// TestSchemaListsCPUKeys: both tables set additionalProperties:false, so a key
// missing from the published schema would make a valid config look invalid.
func TestSchemaListsCPUKeys(t *testing.T) {
	type table struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	var schema struct {
		Properties struct {
			Resources table `json:"resources"`
			Flavors   struct {
				AdditionalProperties table `json:"additionalProperties"`
			} `json:"flavors"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(JSONSchema()), &schema); err != nil {
		t.Fatalf("JSONSchema() is not valid JSON: %v", err)
	}
	for _, key := range []string{"runner_cpus", "dind_cpus"} {
		if _, ok := schema.Properties.Resources.Properties[key]; !ok {
			t.Errorf("schema has no resources.%s", key)
		}
		if _, ok := schema.Properties.Flavors.AdditionalProperties.Properties[key]; !ok {
			t.Errorf("schema has no flavors.*.%s", key)
		}
	}
}
