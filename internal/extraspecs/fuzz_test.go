package extraspecs

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

// FuzzParseAndResolve checks the boundary between a pool and the operator: whatever a
// pool sends, the result stays within the operator's ceilings and allowlists.
func FuzzParseAndResolve(f *testing.F) {
	for _, seed := range []string{
		``, `{}`, `null`, `[]`,
		`{"runner_memory": "2GiB", "dind_memory": "1GiB", "flavor": "small"}`,
		`{"runner_memory": "0GiB"}`, `{"runner_memory": "9GiB"}`,
		`{"extra_env": {"ALLOWED": "x", "allowed": "y"}}`,
		`{"extra_env": {"RUN_AS_ROOT": "true"}}`,
		`{"dind_mode": "privileged-sidecar", "job_hooks": "off"}`,
		`{"runner_install_template": "eA==", "flavor": "small"}`,
		`{"flavor": "small", "Flavor": "other"}`,
		`{"runner_cpus": "2", "dind_cpus": "0.5", "flavor": "small"}`,
		`{"runner_cpus": "0"}`, `{"dind_cpus": "4.01"}`,
		`{"dep_cache": ["go"], "cache_tier": "untrusted"}`,
	} {
		f.Add([]byte(seed))
	}

	const ceiling, smallCeiling = 8 << 30, 1 << 30
	const cpuCeiling, smallCPUCeiling = 4_000_000_000, 1_000_000_000
	cfg := config.Config{
		RunnerImage:      "runner@sha256:0",
		DindMode:         config.DindModeNone,
		AllowedDindModes: []string{config.DindModeNone},
		JobHooks:         config.JobHooksFail,
		Resources:        config.Resources{RunnerMemory: "8GiB", DindMemory: "8GiB", RunnerCPUs: "4", DindCPUs: "4"},
		Flavors:          map[string]config.Flavor{"small": {RunnerMemory: "1GiB", DindMemory: "1GiB", RunnerCPUs: "1", DindCPUs: "1"}},
		ExtraSpecs:       config.ExtraSpecsPolicy{AllowedEnv: []string{"ALLOWED", "RUN_AS_ROOT"}},
	}

	f.Fuzz(func(t *testing.T, raw []byte) {
		s, err := Parse(json.RawMessage(raw))
		if err != nil {
			return
		}
		r, err := s.Resolve(cfg)
		if err != nil {
			return
		}
		limit, cpuLimit := int64(ceiling), int64(cpuCeiling)
		if r.Flavor == "small" {
			limit, cpuLimit = smallCeiling, smallCPUCeiling
		} else if r.Flavor != "" {
			t.Errorf("resolved the unknown flavor %q", r.Flavor)
		}
		for name, got := range map[string]int64{"runner": r.RunnerMemoryBytes, "dind": r.DindMemoryBytes} {
			if got <= 0 || got > limit {
				t.Errorf("%s memory = %d, want more than 0 and at most %d", name, got, limit)
			}
		}
		for name, got := range map[string]int64{"runner": r.RunnerNanoCPUs, "dind": r.DindNanoCPUs} {
			if got <= 0 || got > cpuLimit {
				t.Errorf("%s CPU limit = %d, want more than 0 and at most %d", name, got, cpuLimit)
			}
		}
		if !slices.Contains(cfg.AllowedDindModes, r.DindMode) {
			t.Errorf("dind_mode %q is not allowed", r.DindMode)
		}
		if r.RunnerImage != cfg.RunnerImage {
			t.Errorf("runner image = %q, which only the operator may set", r.RunnerImage)
		}
		for name := range r.ExtraEnv {
			if name != "ALLOWED" || reservedEnvName(name) {
				t.Errorf("extra_env passed %q", name)
			}
		}
	})
}
