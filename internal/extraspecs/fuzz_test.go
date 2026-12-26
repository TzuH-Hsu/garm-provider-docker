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
	} {
		f.Add([]byte(seed))
	}

	const ceiling, smallCeiling = 8 << 30, 1 << 30
	cfg := config.Config{
		RunnerImage:      "runner@sha256:0",
		DindMode:         config.DindModeNone,
		AllowedDindModes: []string{config.DindModeNone},
		JobHooks:         config.JobHooksFail,
		Resources:        config.Resources{RunnerMemory: "8GiB", DindMemory: "8GiB"},
		Flavors:          map[string]config.Flavor{"small": {RunnerMemory: "1GiB", DindMemory: "1GiB"}},
		ExtraSpecs:       config.ExtraSpecsPolicy{AllowedEnv: []string{"ALLOWED"}},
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
		limit := int64(ceiling)
		if r.Flavor == "small" {
			limit = smallCeiling
		} else if r.Flavor != "" {
			t.Errorf("resolved the unknown flavor %q", r.Flavor)
		}
		for name, got := range map[string]int64{"runner": r.RunnerMemoryBytes, "dind": r.DindMemoryBytes} {
			if got <= 0 || got > limit {
				t.Errorf("%s memory = %d, want more than 0 and at most %d", name, got, limit)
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
