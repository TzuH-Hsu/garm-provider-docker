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
			// Every rejection repeats the trust requirement, so the operator sees it.
			if !strings.Contains(err.Error(), "fork pull requests") {
				t.Errorf("CheckDepCache error %q does not state the untrusted-trigger requirement", err)
			}
		})
	}
}

// The requirement is stated even when the pool is accepted: a pool editor needs it most
// when the opt-in succeeds.
func TestDepCacheRequirementIsDocumentedInTheSchema(t *testing.T) {
	if !strings.Contains(SchemaJSON(), "must not run fork pull requests") {
		t.Fatal("the extra_specs schema does not state that a dep_cache pool must not run untrusted triggers")
	}
}
