package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xeipuuv/gojsonschema"
)

// loadDepCache writes a minimal config with the given extra tables and loads it.
func loadDepCache(t *testing.T, body string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "runner_image = \"ghcr.io/example/runner@sha256:" + strings.Repeat("a", 64) + "\"\n" + body + "\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestLoadDepCacheDefaults(t *testing.T) {
	cfg, err := loadDepCache(t, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := DepCache{
		Enabled:             false,
		AllowedTools:        []string{DepToolGo},
		Path:                "/opt/dep-cache",
		Generation:          "1",
		RotateDays:          30,
		UntrustedRotateDays: 7,
		Scope:               DepCacheScopeRepository,
		AllowOrgShared:      false,
		Untrusted:           DepCacheUntrustedFail,
		TrustedEvents:       []string{"push", "schedule", "workflow_dispatch", "merge_group", "pull_request"},
		UntrustedActors:     []string{"dependabot[bot]", "renovate[bot]"},
	}
	if !reflect.DeepEqual(cfg.DepCache, want) {
		t.Fatalf("DepCache = %+v, want the documented defaults %+v", cfg.DepCache, want)
	}
}

func TestDepCacheZeroValueIsOff(t *testing.T) {
	c := validBaseConfig("ghcr.io/example/runner@sha256:"+strings.Repeat("a", 64), false)
	if err := c.Validate(); err != nil {
		t.Fatalf("a hand-built config without [dep_cache] must validate: %v", err)
	}
	if c.DepCache.Enabled {
		t.Fatal("a hand-built config must have the dependency cache off")
	}
}

func TestLoadDepCacheValidation(t *testing.T) {
	const act = "[host_gc]\nmode = \"act\"\n"
	const on = "[dep_cache]\nenabled = true\n"
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "off by default"},
		{name: "on with act", body: act + on},
		{name: "on needs the cache", body: act + "[cache]\nenabled = false\n" + on, wantErr: "[cache].enabled"},
		{name: "rotation needs act", body: on, wantErr: `mode = "act"`},
		{name: "rotation needs act, not log", body: "[host_gc]\nmode = \"log\"\n" + on, wantErr: `mode = "act"`},
		{name: "rotation needs act, not off", body: "[host_gc]\nmode = \"off\"\n" + on, wantErr: `mode = "act"`},
		{name: "log with rotation off", body: "[host_gc]\nmode = \"log\"\n" + on + "rotate_days = 0\n"},
		{name: "rotate 3 days", body: act + on + "rotate_days = 3\n", wantErr: "rotate_days"},
		{name: "rotate 6 days", body: act + on + "rotate_days = 6\n", wantErr: "rotate_days"},
		{name: "rotate 7 days", body: act + on + "rotate_days = 7\n"},
		{name: "rotate 365 days", body: act + on + "rotate_days = 365\n"},
		{name: "rotate 366 days", body: act + on + "rotate_days = 366\n", wantErr: "rotate_days"},
		{name: "rotate negative", body: act + on + "rotate_days = -1\n", wantErr: "rotate_days"},
		{name: "generation of 32 characters", body: act + on + `generation = "` + strings.Repeat("g", 32) + `"`},
		{name: "generation of 33 characters", body: act + on + `generation = "` + strings.Repeat("g", 33) + `"`, wantErr: "generation"},
		{name: "generation empty", body: act + on + `generation = ""`, wantErr: "generation"},
		{name: "generation with a slash", body: act + on + `generation = "a/b"`, wantErr: "generation"},
		{name: "generation with a leading dot", body: act + on + `generation = ".a"`, wantErr: "generation"},
		{name: "unknown tool", body: act + on + `allowed_tools = ["go", "cargo"]`, wantErr: "allowed_tools"},
		{name: "duplicate tool", body: act + on + `allowed_tools = ["go", "go"]`, wantErr: "allowed_tools"},
		{name: "pip is not available yet", body: act + on + `allowed_tools = ["pip"]`, wantErr: "not available in this release"},
		{name: "uv is not available yet", body: act + on + `allowed_tools = ["uv"]`, wantErr: "not available in this release"},
		{name: "npm is not available yet", body: act + on + `allowed_tools = ["npm"]`, wantErr: "not available in this release"},
		{name: "no tools", body: act + on + `allowed_tools = []`},
		{name: "path relative", body: act + on + `path = "opt/dep-cache"`, wantErr: "path"},
		{name: "path not canonical", body: act + on + `path = "/opt/dep-cache/"`, wantErr: "path"},
		{name: "path root", body: act + on + `path = "/"`, wantErr: "path"},
		{name: "path inside toolcache_path", body: act + on + `path = "/opt/hostedtoolcache/deps"`, wantErr: "toolcache_path"},
		{name: "path equal to toolcache_path", body: act + on + `path = "/opt/hostedtoolcache"`, wantErr: "toolcache_path"},
		{name: "path containing toolcache_path", body: act + "[cache]\ntoolcache_path = \"/srv/tools\"\n" + on + `path = "/srv"`, wantErr: "toolcache_path"},
		{name: "path hiding the job hooks", body: act + on + `path = "/opt/garm/hooks"`, wantErr: "/opt/garm"},
		{name: "path with a tab", body: act + on + `path = "/opt/dep\tcache"`, wantErr: "control characters"},
		{name: "path inside pnpm_store_path", body: act + on + `path = "/opt/pnpm-store/deps"`, wantErr: "pnpm_store_path"},
		{name: "path in the work directory", body: act + on + `path = "/actions-runner/_work/deps"`, wantErr: "path"},
		{name: "path in the home directory", body: act + on + `path = "/home/runner/.cache"`, wantErr: "home"},
		{name: "path containing the home directory", body: act + on + `path = "/home"`, wantErr: "home"},
		{name: "path under /var/run", body: act + on + `path = "/var/run/deps"`, wantErr: "path"},
		{name: "custom path", body: act + on + `path = "/srv/dep-cache"`},
		{name: "untrusted rotate 0", body: act + on + "untrusted_rotate_days = 0\n", wantErr: "untrusted_rotate_days"},
		{name: "untrusted rotate 6", body: act + on + "untrusted_rotate_days = 6\n", wantErr: "untrusted_rotate_days"},
		{name: "untrusted rotate 7", body: act + on + "untrusted_rotate_days = 7\n"},
		{name: "untrusted rotate 365", body: act + on + "untrusted_rotate_days = 365\n"},
		{name: "untrusted rotate 366", body: act + on + "untrusted_rotate_days = 366\n", wantErr: "untrusted_rotate_days"},
		{name: "scope pool", body: act + on + `scope = "pool"`},
		{name: "scope repository", body: act + on + `scope = "repository"`},
		{name: "scope organization", body: act + on + `scope = "organization"`, wantErr: "scope"},
		{name: "allow_org_shared without the cache's", body: act + on + "allow_org_shared = true\n", wantErr: "allow_org_shared"},
		{name: "allow_org_shared with the cache's", body: act + "[cache]\nallow_org_shared = true\n" + on + "allow_org_shared = true\n"},
		{name: "untrusted allow", body: act + on + `untrusted = "allow"`},
		{name: "untrusted wipe", body: act + on + `untrusted = "wipe"`, wantErr: "untrusted"},
		{name: "trusted_events without pull_request", body: act + on + `trusted_events = ["push"]`},
		{name: "trusted_events with workflow_run", body: act + on + `trusted_events = ["push", "workflow_run"]`, wantErr: "workflow_run"},
		{name: "trusted_events with issues", body: act + on + `trusted_events = ["issues"]`, wantErr: "issues"},
		{name: "trusted_events with every allowed event", body: act + on + `trusted_events = ["push", "schedule", "workflow_dispatch", "merge_group", "release", "repository_dispatch", "pull_request", "pull_request_review", "pull_request_review_comment"]`},
		{name: "trusted_events with pull_request_target", body: act + on + `trusted_events = ["push", "pull_request_target"]`, wantErr: "pull_request_target"},
		{name: "trusted_events with issue_comment", body: act + on + `trusted_events = ["issue_comment"]`, wantErr: "issue_comment"},
		{name: "trusted_events malformed", body: act + on + `trusted_events = ["Push"]`, wantErr: "trusted_events"},
		{name: "trusted_events too long", body: act + on + "trusted_events = [" + strings.Repeat(`"push",`, 33) + "]\n", wantErr: "trusted_events"},
		{name: "untrusted_actors empty", body: act + on + "untrusted_actors = []\n"},
		{name: "untrusted_actors malformed", body: act + on + `untrusted_actors = ["two words"]`, wantErr: "untrusted_actors"},
		{name: "disabled table is not checked", body: "[dep_cache]\nrotate_days = 3\ngeneration = \"\"\nuntrusted_rotate_days = 0\nscope = \"x\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadDepCache(t, tt.body)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load error = %v, want one naming %q", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), "[dep_cache]") {
				t.Fatalf("Load error %q does not name the table", err)
			}
		})
	}
}

func TestDepCacheRotationOfTier(t *testing.T) {
	d := DepCache{RotateDays: 30, UntrustedRotateDays: 7}
	if got := d.RotateDaysFor(false); got != 30 {
		t.Errorf("trusted tier rotation = %d, want 30", got)
	}
	if got := d.RotateDaysFor(true); got != 7 {
		t.Errorf("untrusted tier rotation = %d, want 7", got)
	}
}

func TestDepCacheGateMode(t *testing.T) {
	tests := []struct {
		untrusted string
		tier      bool
		want      string
	}{
		{DepCacheUntrustedFail, false, "fail"},
		{DepCacheUntrustedAllow, false, "allow"},
		{DepCacheUntrustedFail, true, "none"},
		{DepCacheUntrustedAllow, true, "none"},
	}
	for _, tt := range tests {
		d := DepCache{Untrusted: tt.untrusted}
		if got := d.GateMode(tt.tier); got != tt.want {
			t.Errorf("GateMode(untrusted=%q, untrusted tier %v) = %q, want %q", tt.untrusted, tt.tier, got, tt.want)
		}
	}
}

func TestDepCacheToolAllowed(t *testing.T) {
	d := DepCache{AllowedTools: []string{DepToolGo}}
	if !d.ToolAllowed(DepToolGo) {
		t.Error("go is listed but not allowed")
	}
	if d.ToolAllowed(DepToolPip) {
		t.Error("pip is not listed but allowed")
	}
}

func TestDepCacheSchemaMatchesTheLoader(t *testing.T) {
	schema, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(JSONSchema()))
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	// Cross-table rules ([cache].enabled, [host_gc].mode) are the loader's only.
	cases := map[string]bool{
		`{"runner_image":"x","dep_cache":{}}`:                                                        true,
		`{"runner_image":"x","dep_cache":{"enabled":true,"allowed_tools":["go"]}}`:                   true,
		`{"runner_image":"x","dep_cache":{"rotate_days":0}}`:                                         true,
		`{"runner_image":"x","dep_cache":{"rotate_days":7}}`:                                         true,
		`{"runner_image":"x","dep_cache":{"rotate_days":365}}`:                                       true,
		`{"runner_image":"x","dep_cache":{"generation":"` + strings.Repeat("g", 32) + `"}}`:          true,
		`{"runner_image":"x","dep_cache":{"path":"/srv/dep-cache"}}`:                                 true,
		`{"runner_image":"x","dep_cache":{"enabled":true},"cache":{"enabled":false}}`:                true,
		`{"runner_image":"x","dep_cache":{"enabled":true,"rotate_days":0},"host_gc":{"mode":"log"}}`: true,
		`{"runner_image":"x","dep_cache":{"rotate_days":3}}`:                                         false,
		`{"runner_image":"x","dep_cache":{"rotate_days":366}}`:                                       false,
		`{"runner_image":"x","dep_cache":{"generation":"` + strings.Repeat("g", 33) + `"}}`:          false,
		`{"runner_image":"x","dep_cache":{"generation":"a/b"}}`:                                      false,
		`{"runner_image":"x","dep_cache":{"allowed_tools":["cargo"]}}`:                               false,
		`{"runner_image":"x","dep_cache":{"allowed_tools":["pip"]}}`:                                 false,
		`{"runner_image":"x","dep_cache":{"allowed_tools":["go","go"]}}`:                             false,
		`{"runner_image":"x","dep_cache":{"tools":["go"]}}`:                                          false,
		`{"runner_image":"x","dep_cache":{"enabled":"yes"}}`:                                         false,
		`{"runner_image":"x","dep_cache":{"path":"relative"}}`:                                       false,
		`{"runner_image":"x","dep_cache":{"untrusted_rotate_days":7}}`:                               true,
		`{"runner_image":"x","dep_cache":{"untrusted_rotate_days":365}}`:                             true,
		`{"runner_image":"x","dep_cache":{"untrusted_rotate_days":0}}`:                               false,
		`{"runner_image":"x","dep_cache":{"untrusted_rotate_days":366}}`:                             false,
		`{"runner_image":"x","dep_cache":{"scope":"pool"}}`:                                          true,
		`{"runner_image":"x","dep_cache":{"scope":"repository"}}`:                                    true,
		`{"runner_image":"x","dep_cache":{"scope":"org"}}`:                                           false,
		`{"runner_image":"x","dep_cache":{"allow_org_shared":true}}`:                                 true,
		`{"runner_image":"x","dep_cache":{"untrusted":"fail"}}`:                                      true,
		`{"runner_image":"x","dep_cache":{"untrusted":"allow"}}`:                                     true,
		`{"runner_image":"x","dep_cache":{"untrusted":"keep"}}`:                                      false,
		`{"runner_image":"x","dep_cache":{"trusted_events":["push","pull_request"]}}`:                true,
		`{"runner_image":"x","dep_cache":{"trusted_events":["pull_request_target"]}}`:                false,
		`{"runner_image":"x","dep_cache":{"trusted_events":["issue_comment"]}}`:                      false,
		`{"runner_image":"x","dep_cache":{"trusted_events":["workflow_run"]}}`:                       false,
		`{"runner_image":"x","dep_cache":{"trusted_events":["release","pull_request_review"]}}`:      true,
		`{"runner_image":"x","dep_cache":{"trusted_events":["Push"]}}`:                               false,
		`{"runner_image":"x","dep_cache":{"untrusted_actors":["dependabot[bot]"]}}`:                  true,
		`{"runner_image":"x","dep_cache":{"untrusted_actors":["two words"]}}`:                        false,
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

// The loader and the schema accept exactly the same trusted_events entries: the
// allowlist, and none of the events a non-collaborator or a fork can trigger.
func TestDepCacheTrustedEventsAllowlistParity(t *testing.T) {
	schema, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(JSONSchema()))
	if err != nil {
		t.Fatal(err)
	}
	const act = "[cache]\nenabled = true\n[host_gc]\nmode = \"act\"\n[dep_cache]\nenabled = true\n"
	events := []string{
		"push", "schedule", "workflow_dispatch", "merge_group", "release", "repository_dispatch",
		"pull_request", "pull_request_review", "pull_request_review_comment",
		"pull_request_target", "issue_comment", "issues", "discussion", "discussion_comment", "watch",
		"fork", "check_run", "check_suite", "status", "deployment", "deployment_status", "workflow_run",
		"workflow_call", "label", "milestone", "page_build", "project", "public", "create", "delete",
		"gollum", "registry_package", "branch_protection_rule",
	}
	for _, e := range events {
		_, loadErr := loadDepCache(t, act+`trusted_events = ["`+e+`"]`+"\n")
		res, err := schema.Validate(gojsonschema.NewStringLoader(`{"runner_image":"x","dep_cache":{"trusted_events":["` + e + `"]}}`))
		if err != nil {
			t.Fatal(err)
		}
		want := slices.Contains(depCacheTrustableEvents(), e)
		if (loadErr == nil) != want || res.Valid() != want {
			t.Errorf("%s: loader accepts = %v, schema accepts = %v, want %v", e, loadErr == nil, res.Valid(), want)
		}
	}
}

// TestActorSchemaPatternsMatchTheLoader fails when the actor format changes in the
// loader but not in both tables of the published schema, or the other way round.
func TestActorSchemaPatternsMatchTheLoader(t *testing.T) {
	type array struct {
		Items struct {
			Pattern string `json:"pattern"`
		} `json:"items"`
	}
	type table struct {
		Properties struct {
			UntrustedActors array `json:"untrusted_actors"`
		} `json:"properties"`
	}
	var schema struct {
		Properties struct {
			DindCache table `json:"dind_cache"`
			DepCache  table `json:"dep_cache"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(JSONSchema()), &schema); err != nil {
		t.Fatalf("failed to decode the schema: %v", err)
	}
	want := dindCacheActorPattern.String()
	if got := schema.Properties.DindCache.Properties.UntrustedActors.Items.Pattern; got != want {
		t.Errorf("schema pattern of [dind_cache].untrusted_actors = %q, loader uses %q", got, want)
	}
	if got := schema.Properties.DepCache.Properties.UntrustedActors.Items.Pattern; got != want {
		t.Errorf("schema pattern of [dep_cache].untrusted_actors = %q, loader uses %q", got, want)
	}
}
