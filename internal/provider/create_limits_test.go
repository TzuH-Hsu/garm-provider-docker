package provider

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// TestCreateInstanceAppliesLimits follows the memory and CPU limits from the config
// and extra_specs to the two containers. Every value differs, so a swapped pair fails.
func TestCreateInstanceAppliesLimits(t *testing.T) {
	type limits struct{ memory, nanoCPUs int64 }

	tests := []struct {
		name       string
		resources  config.Resources
		extraSpecs string
		runner     limits
		dind       limits
	}{
		{name: "unset is unlimited"},
		{
			name:      "config-wide limits",
			resources: config.Resources{RunnerMemory: "8GiB", DindMemory: "4GiB", RunnerCPUs: "3", DindCPUs: "1.5"},
			runner:    limits{8 << 30, 3_000_000_000},
			dind:      limits{4 << 30, 1_500_000_000},
		},
		{
			name:       "flavor and pool overrides",
			resources:  config.Resources{RunnerMemory: "8GiB", DindMemory: "4GiB", RunnerCPUs: "3", DindCPUs: "1.5"},
			extraSpecs: `{"flavor": "small", "dind_cpus": "0.25"}`,
			runner:     limits{2 << 30, 1_000_000_000},
			dind:       limits{4 << 30, 250_000_000},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newJITMetadataServer(t)
			defer srv.Close()

			p, fake := newDindTestProvider(t)
			p.cfg.Resources = tt.resources
			p.cfg.Flavors = map[string]config.Flavor{"small": {RunnerMemory: "2GiB", RunnerCPUs: "1"}}
			b := jitBootstrap(srv.URL)
			if tt.extraSpecs != "" {
				b.ExtraSpecs = json.RawMessage(tt.extraSpecs)
			}
			inst, err := p.CreateInstance(context.Background(), b)
			if err != nil {
				t.Fatalf("CreateInstance returned unexpected error: %v", err)
			}

			got := map[string]limits{}
			for _, c := range fake.Created {
				got[c.Name] = limits{c.Resources.Memory, c.Resources.NanoCPUs}
			}
			for name, want := range map[string]limits{
				spec.RunnerContainerName(inst.Name): tt.runner,
				spec.DindContainerName(inst.Name):   tt.dind,
			} {
				l, ok := got[name]
				if !ok {
					t.Errorf("container %q was not created", name)
					continue
				}
				if l != want {
					t.Errorf("%s limits = %+v, want %+v", name, l, want)
				}
			}
		})
	}
}
