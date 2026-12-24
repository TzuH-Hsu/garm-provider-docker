package extraspecs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

func TestParseDepCache(t *testing.T) {
	tests := []struct {
		payload string
		want    []string
		wantErr bool
	}{
		{payload: `{}`},
		{payload: `{"dep_cache": []}`, want: []string{}},
		{payload: `{"dep_cache": ["go"]}`, want: []string{"go"}},
		{payload: `{"dep_cache": ["npm", "go"]}`, want: []string{"npm", "go"}},
		{payload: `{"dep_cache": ["cargo"]}`, wantErr: true},
		{payload: `{"dep_cache": ["go", "go"]}`, wantErr: true},
		{payload: `{"dep_cache": "go"}`, wantErr: true},
		{payload: `{"dep_cache": true}`, wantErr: true},
		{payload: `{"dep_cache": [""]}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.payload, func(t *testing.T) {
			s, err := Parse(json.RawMessage(tt.payload))
			if (err != nil) != tt.wantErr {
				t.Fatalf("Parse(%s) error = %v, wantErr %v", tt.payload, err, tt.wantErr)
			}
			if err == nil && !slices.Equal(s.DepCache, tt.want) {
				t.Errorf("DepCache = %v, want %v", s.DepCache, tt.want)
			}
		})
	}
}

// Resolve hands the tools on sorted, so the environment and the log line are stable.
func TestResolveSortsTheDepCacheTools(t *testing.T) {
	s := ExtraSpecs{DepCache: []string{"npm", "go"}}
	r, err := s.Resolve(testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.DepCacheTools, []string{"go", "npm"}) {
		t.Fatalf("DepCacheTools = %v, want sorted", r.DepCacheTools)
	}
}

func TestCheckDepCache(t *testing.T) {
	on := testConfig()
	on.DepCache = config.DepCache{Enabled: true, AllowedTools: []string{config.DepToolGo}}
	on.ExtraSpecs.AllowedEnv = []string{"ACTIONS_RUNNER_HOOK_JOB_STARTED"}
	onAct := on
	onAct.HostGC.Mode = config.HostGCModeAct
	onPip := onAct
	onPip.DepCache.AllowedTools = []string{config.DepToolGo, config.DepToolPip, config.DepToolUV}
	off := testConfig()
	off.DepCache = config.DepCache{Enabled: false, AllowedTools: []string{config.DepToolGo}}

	tests := []struct {
		name    string
		cfg     config.Config
		payload string
		wantErr string
	}{
		{name: "not opted in", cfg: off, payload: `{}`},
		{name: "empty list needs nothing", cfg: off, payload: `{"dep_cache": []}`},
		{name: "ceiling off", cfg: off, payload: `{"dep_cache": ["go"]}`, wantErr: "[dep_cache].enabled"},
		{name: "go allowed", cfg: on, payload: `{"dep_cache": ["go"]}`},
		{name: "tool outside allowed_tools", cfg: on, payload: `{"dep_cache": ["go", "pip"]}`, wantErr: "allowed_tools"},
		{name: "explicit trusted tier", cfg: on, payload: `{"dep_cache": ["go"], "cache_tier": "trusted"}`},
		{name: "untrusted tier needs act", cfg: on, payload: `{"dep_cache": ["go"], "cache_tier": "untrusted"}`, wantErr: `mode = "act"`},
		{name: "untrusted tier with act", cfg: onAct, payload: `{"dep_cache": ["go"], "cache_tier": "untrusted"}`},
		{name: "pip on the untrusted tier", cfg: onPip, payload: `{"dep_cache": ["pip"], "cache_tier": "untrusted"}`, wantErr: "untrusted-tier"},
		{name: "uv on the untrusted tier", cfg: onPip, payload: `{"dep_cache": ["go", "uv"], "cache_tier": "untrusted"}`, wantErr: "untrusted-tier"},
		{name: "pip on the trusted tier", cfg: onPip, payload: `{"dep_cache": ["pip"]}`},
		{name: "own job-started hook", cfg: on, payload: `{"dep_cache": ["go"], "extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": "/opt/own/hook.sh"}}`, wantErr: "ACTIONS_RUNNER_HOOK_JOB_STARTED"},
		{name: "emptied job-started hook", cfg: on, payload: `{"dep_cache": ["go"], "extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": ""}}`, wantErr: "ACTIONS_RUNNER_HOOK_JOB_STARTED"},
		{name: "own job-started hook on the untrusted tier", cfg: onAct, payload: `{"dep_cache": ["go"], "cache_tier": "untrusted", "extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": "/opt/own/hook.sh"}}`, wantErr: "ACTIONS_RUNNER_HOOK_JOB_STARTED"},
		{name: "stock job-started hook named by the pool", cfg: on, payload: `{"dep_cache": ["go"], "extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": "/opt/garm/hooks/job-started.sh"}}`},
		{name: "own job-started hook without dep_cache", cfg: on, payload: `{"extra_env": {"ACTIONS_RUNNER_HOOK_JOB_STARTED": "/opt/own/hook.sh"}}`},
		{name: "untrusted tier without dep_cache needs nothing", cfg: off, payload: `{"cache_tier": "untrusted"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Parse(json.RawMessage(tt.payload))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			r, err := s.Resolve(tt.cfg)
			if err != nil {
				t.Fatalf("Resolve: %v (dep_cache never fails Resolve)", err)
			}
			err = CheckDepCache(tt.cfg, r)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("CheckDepCache: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("CheckDepCache = %v, want an error naming %q", err, tt.wantErr)
			}
			// Every rejection states the trust gate and how to route, so the operator
			// sees it.
			if !strings.Contains(err.Error(), "fork pull requests") || !strings.Contains(err.Error(), `cache_tier = "untrusted"`) {
				t.Errorf("CheckDepCache error %q does not state the untrusted-trigger requirement", err)
			}
		})
	}
}

// The requirement is stated even when the pool is accepted: a pool editor needs it most
// when the opt-in succeeds.
func TestDepCacheRequirementIsDocumentedInTheSchema(t *testing.T) {
	if !strings.Contains(SchemaJSON(), "trust gate") {
		t.Fatal("the extra_specs schema does not state that a trusted-tier dep_cache pool fails untrusted triggers")
	}
}

func TestParseCacheTier(t *testing.T) {
	tests := []struct {
		payload string
		want    string
		wantErr bool
	}{
		{payload: `{}`},
		{payload: `{"cache_tier": "trusted"}`, want: "trusted"},
		{payload: `{"cache_tier": "untrusted"}`, want: "untrusted"},
		{payload: `{"cache_tier": "public"}`, wantErr: true},
		{payload: `{"cache_tier": ""}`, wantErr: true},
		{payload: `{"cache_tier": true}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.payload, func(t *testing.T) {
			s, err := Parse(json.RawMessage(tt.payload))
			if (err != nil) != tt.wantErr {
				t.Fatalf("Parse(%s) error = %v, wantErr %v", tt.payload, err, tt.wantErr)
			}
			if err == nil && s.CacheTier != tt.want {
				t.Errorf("CacheTier = %q, want %q", s.CacheTier, tt.want)
			}
		})
	}
}

// Resolve defaults the tier to trusted.
func TestResolveCacheTier(t *testing.T) {
	for payload, want := range map[string]bool{`{}`: false, `{"cache_tier": "trusted"}`: false, `{"cache_tier": "untrusted"}`: true} {
		s, err := Parse(json.RawMessage(payload))
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.Resolve(testConfig())
		if err != nil {
			t.Fatal(err)
		}
		if r.CacheTier.Untrusted() != want {
			t.Errorf("%s: untrusted tier = %v, want %v", payload, r.CacheTier.Untrusted(), want)
		}
	}
}
