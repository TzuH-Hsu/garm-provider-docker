package extraspecs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

// cpuTestConfig has runner and sidecar ceilings of 4 and 2 CPUs, and a flavor "big"
// that raises the runner's to 8.
func cpuTestConfig() config.Config {
	cfg := testConfig()
	cfg.Resources = config.Resources{RunnerCPUs: "4", DindCPUs: "2"}
	cfg.Flavors = map[string]config.Flavor{"big": {RunnerCPUs: "8"}}
	return cfg
}

func TestResolveCPUs(t *testing.T) {
	unlimited := testConfig()
	unlimited.Resources = config.Resources{}

	tests := []struct {
		name                 string
		cfg                  config.Config
		raw                  string
		wantRunner, wantDind int64
		wantErr              string // the field the error must name
	}{
		{name: "nothing set is unlimited", cfg: unlimited, raw: `{}`},
		{name: "no override uses the ceiling", cfg: cpuTestConfig(), raw: `{}`, wantRunner: 4_000_000_000, wantDind: 2_000_000_000},
		{name: "flavor ceiling", cfg: cpuTestConfig(), raw: `{"flavor": "big"}`, wantRunner: 8_000_000_000, wantDind: 2_000_000_000},
		{name: "override within and at the ceiling", cfg: cpuTestConfig(), raw: `{"runner_cpus": "1.5", "dind_cpus": "2"}`, wantRunner: 1_500_000_000, wantDind: 2_000_000_000},
		{name: "override at a flavor's raised ceiling", cfg: cpuTestConfig(), raw: `{"flavor": "big", "runner_cpus": "8.0"}`, wantRunner: 8_000_000_000, wantDind: 2_000_000_000},
		{name: "override without a ceiling", cfg: unlimited, raw: `{"runner_cpus": "64"}`, wantRunner: 64_000_000_000},
		{name: "runner over the ceiling", cfg: cpuTestConfig(), raw: `{"runner_cpus": "4.01"}`, wantErr: "runner_cpus"},
		{name: "sidecar over the ceiling", cfg: cpuTestConfig(), raw: `{"dind_cpus": "3"}`, wantErr: "dind_cpus"},
		{name: "runner over a flavor's ceiling", cfg: cpuTestConfig(), raw: `{"flavor": "big", "runner_cpus": "9"}`, wantErr: "runner_cpus"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			specs, err := Parse(json.RawMessage(tt.raw))
			if err != nil {
				t.Fatalf("Parse(%s): %v", tt.raw, err)
			}
			got, err := specs.Resolve(tt.cfg)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("Resolve(%s) = nil error, want a rejection", tt.raw)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error %q does not name %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%s): %v", tt.raw, err)
			}
			if got.RunnerNanoCPUs != tt.wantRunner || got.DindNanoCPUs != tt.wantDind {
				t.Errorf("NanoCPUs runner/dind = %d/%d, want %d/%d", got.RunnerNanoCPUs, got.DindNanoCPUs, tt.wantRunner, tt.wantDind)
			}
		})
	}
}

// TestParseCPUPattern: the published schema itself rejects what the parser would,
// above all zero, which Docker reads as unlimited.
func TestParseCPUPattern(t *testing.T) {
	for _, field := range []string{"runner_cpus", "dind_cpus"} {
		for _, bad := range []string{`"0"`, `"00"`, `"0.0"`, `"0.00"`, `"0.009"`, `"1.0000000001"`, `"0.0100000000"`, `"-1"`, `"+1"`, `""`, `"lots"`, `"1."`, `".5"`, `"1e3"`, `"2 "`, `"1,5"`, `2`, `1.5`} {
			raw := `{"` + field + `": ` + bad + `}`
			if _, err := Parse(json.RawMessage(raw)); err == nil {
				t.Errorf("Parse(%s) = nil error, want a rejection", raw)
			}
		}
		for _, good := range []string{`"1"`, `"1.5"`, `"0.5"`, `"0.10"`, `"0.01"`, `"0.015"`, `"16"`, `"10.0"`} {
			raw := `{"` + field + `": ` + good + `}`
			if _, err := Parse(json.RawMessage(raw)); err != nil {
				t.Errorf("Parse(%s): %v", raw, err)
			}
		}
	}
}

// TestResolveRejectsCPUsPastTheSchema: the parser rejects these on its own, should the
// schema ever let them through.
func TestResolveRejectsCPUsPastTheSchema(t *testing.T) {
	for _, s := range []ExtraSpecs{{RunnerCPUs: "0"}, {DindCPUs: "0.0"}, {RunnerCPUs: "1.0000000001"}} {
		if _, err := s.Resolve(cpuTestConfig()); err == nil {
			t.Errorf("Resolve(%+v) = nil error, want a rejection; a zero would remove the operator's ceiling", s)
		}
	}
}
