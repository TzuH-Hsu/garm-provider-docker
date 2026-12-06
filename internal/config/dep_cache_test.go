package config

import (
	"os"
	"path/filepath"
	"reflect"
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
		Enabled:      false,
		AllowedTools: []string{DepToolGo},
		Path:         "/opt/dep-cache",
		Generation:   "1",
		RotateDays:   30,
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
		{name: "path containing toolcache_path", body: act + on + `path = "/opt"`, wantErr: "toolcache_path"},
		{name: "path inside pnpm_store_path", body: act + on + `path = "/opt/pnpm-store/deps"`, wantErr: "pnpm_store_path"},
		{name: "path in the work directory", body: act + on + `path = "/actions-runner/_work/deps"`, wantErr: "path"},
		{name: "path in the home directory", body: act + on + `path = "/home/runner/.cache"`, wantErr: "home"},
		{name: "path containing the home directory", body: act + on + `path = "/home"`, wantErr: "home"},
		{name: "path under /var/run", body: act + on + `path = "/var/run/deps"`, wantErr: "path"},
		{name: "custom path", body: act + on + `path = "/srv/dep-cache"`},
		{name: "disabled table is not checked", body: "[dep_cache]\nrotate_days = 3\ngeneration = \"\"\n"},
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
