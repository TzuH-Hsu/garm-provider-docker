package extraspecs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
)

// testConfig is a hand-built config with an allowed_dind_modes ceiling, a storage
// driver, memory ceilings, and one flavor that overrides the runner image and the
// runner-memory ceiling. Resolve does not need Validate(), so it works as a fixture.
func testConfig() config.Config {
	return config.Config{
		RunnerImage:      "ghcr.io/example/runner@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		DindMode:         config.DindModeNone,
		AllowedDindModes: []string{config.DindModeNone, config.DindModePrivilegedSidecar},
		StorageDriver:    "overlay2",
		Resources:        config.Resources{RunnerMemory: "8GiB", DindMemory: "4GiB"},
		Flavors: map[string]config.Flavor{
			"big": {
				RunnerImage:  "ghcr.io/example/runner-big@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				RunnerMemory: "16GiB",
			},
		},
	}
}

// --- Parse: schema accept/reject matrix -------------------------------------

func TestParseAcceptsEmptyAndNil(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("{}"), json.RawMessage("  ")} {
		got, err := Parse(raw)
		if err != nil {
			t.Fatalf("Parse(%q) unexpected error: %v", string(raw), err)
		}
		if got.Flavor != "" || got.DindMode != "" || got.RunnerMemory != "" || got.DindMemory != "" ||
			got.StorageDriver != "" || got.RunnerLabels != nil || got.ExtraEnv != nil {
			t.Errorf("Parse(%q) = %+v, want zero ExtraSpecs", string(raw), got)
		}
	}
}

func TestParseAcceptsValidPayload(t *testing.T) {
	raw := json.RawMessage(`{
		"flavor": "big",
		"dind_mode": "privileged-sidecar",
		"runner_memory": "4GiB",
		"dind_memory": "2GiB",
		"storage_driver": "vfs",
		"runner_labels": ["self-hosted", "gpu"],
		"extra_env": {"MY_FLAG": "on", "TZ": "UTC"}
	}`)
	got, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse valid payload: %v", err)
	}
	if got.Flavor != "big" || got.DindMode != "privileged-sidecar" || got.RunnerMemory != "4GiB" ||
		got.DindMemory != "2GiB" || got.StorageDriver != "vfs" {
		t.Errorf("Parse scalar fields wrong: %+v", got)
	}
	if len(got.RunnerLabels) != 2 || got.RunnerLabels[0] != "self-hosted" {
		t.Errorf("Parse runner_labels wrong: %v", got.RunnerLabels)
	}
	if got.ExtraEnv["MY_FLAG"] != "on" || got.ExtraEnv["TZ"] != "UTC" {
		t.Errorf("Parse extra_env wrong: %v", got.ExtraEnv)
	}
}

func TestParseRejects(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"unknown property (raw image ref, structurally absent)", `{"image": "evil/image:latest"}`},
		{"unknown property docker_host", `{"docker_host": "tcp://evil:2375"}`},
		{"unknown property privileged", `{"privileged": true}`},
		{"registry_mirrors is config-only", `{"registry_mirrors": ["http://evil.example:5000"]}`},
		{"insecure_registries is config-only", `{"insecure_registries": ["evil.example:5000"]}`},
		{"dind_mode not in enum", `{"dind_mode": "rootless"}`},
		{"storage_driver not in enum", `{"storage_driver": "btrfs"}`},
		{"runner_memory bad shape", `{"runner_memory": "lots"}`},
		{"dind_memory bad shape", `{"dind_memory": "4 gigglebytes"}`},
		{"flavor wrong type", `{"flavor": 7}`},
		{"runner_labels wrong item type", `{"runner_labels": [1, 2]}`},
		{"extra_env value wrong type", `{"extra_env": {"K": 5}}`},
		{"malformed json", `{"flavor": "big"`},
		{"not an object", `["a","b"]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(json.RawMessage(tc.raw)); err == nil {
				t.Errorf("Parse(%s) = nil error, want a fail-closed rejection", tc.raw)
			}
		})
	}
}

// --- Parse: reserved-env denylist -------------------------------------------

func TestParseRejectsReservedEnvNames(t *testing.T) {
	reserved := []string{
		"RUNNER_EPHEMERAL",
		"RUNNER_TOOL_CACHE",
		"DOCKER_HOST",
		"docker_host", // case-insensitive: a lowercase spelling must not slip past
		"Docker_Sock_Gid",
		"JIT_CONFIG_ENABLED",
		"GITHUB_URL",
		"ACTIONS_RUNNER_INPUT_JITCONFIG",
	}
	for _, name := range reserved {
		t.Run(name, func(t *testing.T) {
			raw := json.RawMessage(`{"extra_env": {"` + name + `": "x"}}`)
			_, err := Parse(raw)
			if err == nil {
				t.Fatalf("Parse extra_env %q = nil error, want reject", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q should name the rejected variable %q", err.Error(), name)
			}
		})
	}
}

func TestParseAcceptsAllowlistedEnv(t *testing.T) {
	raw := json.RawMessage(`{"extra_env": {"MY_CI_FLAG": "true", "TZ": "UTC", "NODE_ENV": "test"}}`)
	got, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse allowlisted extra_env: %v", err)
	}
	if len(got.ExtraEnv) != 3 {
		t.Errorf("want 3 extra_env entries, got %v", got.ExtraEnv)
	}
}

// --- Resolve: flavor --------------------------------------------------------

func TestResolveFlavorSelectsImageAndMemory(t *testing.T) {
	cfg := testConfig()
	specs, err := Parse(json.RawMessage(`{"flavor": "big"}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.RunnerImage != cfg.Flavors["big"].RunnerImage {
		t.Errorf("RunnerImage = %q, want the flavor's image %q", res.RunnerImage, cfg.Flavors["big"].RunnerImage)
	}
	// flavor "big" raises the runner ceiling to 16GiB; with no runner_memory
	// override the effective limit is that ceiling.
	if want := int64(16) * 1024 * 1024 * 1024; res.RunnerMemoryBytes != want {
		t.Errorf("RunnerMemoryBytes = %d, want the flavor ceiling %d", res.RunnerMemoryBytes, want)
	}
}

func TestResolveRejectsUnknownFlavor(t *testing.T) {
	cfg := testConfig()
	specs, err := Parse(json.RawMessage(`{"flavor": "nope"}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := specs.Resolve(cfg); err == nil {
		t.Fatal("Resolve with an unknown flavor = nil error, want reject")
	}
}

func TestResolveDefaultImageWhenNoFlavor(t *testing.T) {
	cfg := testConfig()
	specs, _ := Parse(json.RawMessage(`{}`))
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.RunnerImage != cfg.RunnerImage {
		t.Errorf("RunnerImage = %q, want top-level %q", res.RunnerImage, cfg.RunnerImage)
	}
}

// --- Resolve: dind_mode ceiling ---------------------------------------------

func TestResolveDindModeWithinCeiling(t *testing.T) {
	cfg := testConfig() // allows none + privileged-sidecar
	specs, _ := Parse(json.RawMessage(`{"dind_mode": "privileged-sidecar"}`))
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve within ceiling: %v", err)
	}
	if res.DindMode != config.DindModePrivilegedSidecar {
		t.Errorf("DindMode = %q, want %q", res.DindMode, config.DindModePrivilegedSidecar)
	}
}

func TestResolveDindModeOutsideCeilingRejected(t *testing.T) {
	cfg := testConfig() // does NOT allow sysbox-runc
	specs, _ := Parse(json.RawMessage(`{"dind_mode": "sysbox-runc"}`))
	_, err := specs.Resolve(cfg)
	if err == nil {
		t.Fatal("Resolve dind_mode outside ceiling = nil error, want reject")
	}
	if !strings.Contains(err.Error(), "sysbox-runc") {
		t.Errorf("error %q should name the rejected mode", err.Error())
	}
}

func TestResolveDindModeEmptyFallsThroughToConfigDefault(t *testing.T) {
	cfg := testConfig() // default dind_mode none
	specs, _ := Parse(json.RawMessage(`{}`))
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.DindMode != config.DindModeNone {
		t.Errorf("DindMode = %q, want config default %q", res.DindMode, config.DindModeNone)
	}
}

// --- Resolve: memory ceiling (reject-not-clamp) -----------------------------

func TestResolveMemoryWithinAndAtCeiling(t *testing.T) {
	cfg := testConfig() // runner ceiling 8GiB, dind ceiling 4GiB
	specs, _ := Parse(json.RawMessage(`{"runner_memory": "8GiB", "dind_memory": "1GiB"}`))
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve at/within ceiling: %v", err)
	}
	if want := int64(8) * 1024 * 1024 * 1024; res.RunnerMemoryBytes != want {
		t.Errorf("RunnerMemoryBytes = %d, want %d (equal to ceiling is allowed)", res.RunnerMemoryBytes, want)
	}
	if want := int64(1) * 1024 * 1024 * 1024; res.DindMemoryBytes != want {
		t.Errorf("DindMemoryBytes = %d, want %d", res.DindMemoryBytes, want)
	}
}

func TestResolveRunnerMemoryOverCeilingRejected(t *testing.T) {
	cfg := testConfig() // runner ceiling 8GiB
	specs, _ := Parse(json.RawMessage(`{"runner_memory": "16GiB"}`))
	_, err := specs.Resolve(cfg)
	if err == nil {
		t.Fatal("Resolve runner_memory over ceiling = nil error, want reject (reject-not-clamp)")
	}
	if !strings.Contains(err.Error(), "runner_memory") || !strings.Contains(err.Error(), "ceiling") {
		t.Errorf("error %q should explain the ceiling rejection", err.Error())
	}
}

func TestResolveDindMemoryOverCeilingRejected(t *testing.T) {
	cfg := testConfig() // dind ceiling 4GiB
	specs, _ := Parse(json.RawMessage(`{"dind_memory": "8GiB"}`))
	if _, err := specs.Resolve(cfg); err == nil {
		t.Fatal("Resolve dind_memory over ceiling = nil error, want reject")
	}
}

func TestResolveMemoryOverRaisedFlavorCeilingRejected(t *testing.T) {
	cfg := testConfig() // flavor "big" raises runner ceiling to 16GiB
	// 16GiB is within the flavor ceiling (accepted), 17GiB exceeds it (rejected).
	okSpecs, _ := Parse(json.RawMessage(`{"flavor": "big", "runner_memory": "16GiB"}`))
	if _, err := okSpecs.Resolve(cfg); err != nil {
		t.Errorf("16GiB within the flavor ceiling should be accepted, got: %v", err)
	}
	badSpecs, _ := Parse(json.RawMessage(`{"flavor": "big", "runner_memory": "17GiB"}`))
	if _, err := badSpecs.Resolve(cfg); err == nil {
		t.Error("17GiB over the flavor ceiling should be rejected")
	}
}

func TestResolveMemoryUnlimitedCeilingAcceptsAnyOverride(t *testing.T) {
	cfg := testConfig()
	cfg.Resources = config.Resources{} // no configured limit => unlimited ceiling (0)
	specs, _ := Parse(json.RawMessage(`{"runner_memory": "64GiB"}`))
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve against an unlimited ceiling should accept any override: %v", err)
	}
	if want := int64(64) * 1024 * 1024 * 1024; res.RunnerMemoryBytes != want {
		t.Errorf("RunnerMemoryBytes = %d, want %d", res.RunnerMemoryBytes, want)
	}
}

// --- Resolve: storage_driver + passthrough ----------------------------------

func TestResolveStorageDriverOverrideAndDefault(t *testing.T) {
	cfg := testConfig() // config default overlay2
	overSpecs, _ := Parse(json.RawMessage(`{"storage_driver": "vfs"}`))
	res, err := overSpecs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.StorageDriver != "vfs" {
		t.Errorf("StorageDriver = %q, want the override vfs", res.StorageDriver)
	}
	defSpecs, _ := Parse(json.RawMessage(`{}`))
	res2, _ := defSpecs.Resolve(cfg)
	if res2.StorageDriver != "overlay2" {
		t.Errorf("StorageDriver = %q, want config default overlay2", res2.StorageDriver)
	}
}

func TestResolvePassesThroughLabelsAndEnv(t *testing.T) {
	cfg := testConfig()
	// extra_env is fail-closed: FOO must be on the operator's allowlist to pass
	// through. runner_labels carry no such gate.
	cfg.ExtraSpecs = config.ExtraSpecsPolicy{AllowedEnv: []string{"FOO"}}
	specs, _ := Parse(json.RawMessage(`{"runner_labels": ["gpu"], "extra_env": {"FOO": "bar"}}`))
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(res.ExtraRunnerLabels) != 1 || res.ExtraRunnerLabels[0] != "gpu" {
		t.Errorf("ExtraRunnerLabels = %v, want [gpu]", res.ExtraRunnerLabels)
	}
	if res.ExtraEnv["FOO"] != "bar" {
		t.Errorf("ExtraEnv = %v, want FOO=bar", res.ExtraEnv)
	}
}

// --- Memory overrides must be positive (0 in any representation is rejected) --

func TestResolveRejectsNonPositiveMemoryOverride(t *testing.T) {
	// Every zero representation, and a negative, must be rejected for both
	// runner_memory and dind_memory: Docker treats a 0 limit as unset, so a pool
	// could otherwise remove the operator's finite ceiling.
	for _, bad := range []string{"0", "00", "0GiB", "0 B", "-1GiB"} {
		t.Run("runner_memory="+bad, func(t *testing.T) {
			cfg := testConfig() // runner ceiling 8GiB
			specs, err := Parse(json.RawMessage(`{"runner_memory": "` + bad + `"}`))
			if err != nil {
				// The schema pattern already rejects these at Parse, which is also
				// a valid fail-closed outcome.
				return
			}
			if _, err := specs.Resolve(cfg); err == nil {
				t.Errorf("Resolve runner_memory %q = nil error, want reject (non-positive memory must not remove the operator ceiling)", bad)
			}
		})
		t.Run("dind_memory="+bad, func(t *testing.T) {
			cfg := testConfig() // dind ceiling 4GiB
			specs, err := Parse(json.RawMessage(`{"dind_memory": "` + bad + `"}`))
			if err != nil {
				return
			}
			if _, err := specs.Resolve(cfg); err == nil {
				t.Errorf("Resolve dind_memory %q = nil error, want reject", bad)
			}
		})
	}
}

func TestResolveAcceptsPositiveMemoryWithinCeiling(t *testing.T) {
	cfg := testConfig() // runner ceiling 8GiB
	specs, err := Parse(json.RawMessage(`{"runner_memory": "4GiB"}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve of a positive within-ceiling override: %v", err)
	}
	if want := int64(4) * 1024 * 1024 * 1024; res.RunnerMemoryBytes != want {
		t.Errorf("RunnerMemoryBytes = %d, want %d", res.RunnerMemoryBytes, want)
	}
}

// --- Env-name charset (keys with '=', whitespace, unicode, leading digit) ---

func TestParseRejectsMalformedEnvNames(t *testing.T) {
	// Each key fails the charset, so Parse rejects it before the reserved check.
	// Otherwise "JIT_CONFIG_ENABLED=false" would reach Docker as
	// "JIT_CONFIG_ENABLED=false=<value>" and set the reserved variable.
	for _, badKey := range []string{"JIT_CONFIG_ENABLED=false", "A B", "1ABC", "clé", "DISABLE_RUNNER_UPDATE=false", "FOO=BAR"} {
		t.Run(badKey, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"extra_env": map[string]string{badKey: "x"}})
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if _, err := Parse(raw); err == nil {
				t.Errorf("Parse extra_env key %q = nil error, want charset rejection", badKey)
			}
		})
	}
}

// --- Operator allowlist and hard-reserved set -------------------------------

func TestResolveRejectsNonAllowlistedEnvByDefault(t *testing.T) {
	cfg := testConfig() // no [extra_specs].allowed_env => empty => fail-closed
	specs, err := Parse(json.RawMessage(`{"extra_env": {"MY_BENIGN_VAR": "x"}}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if _, err := specs.Resolve(cfg); err == nil {
		t.Fatal("Resolve of a non-allowlisted extra_env by default = nil error, want fail-closed reject")
	}
}

func TestResolveAcceptsAllowlistedEnv(t *testing.T) {
	cfg := testConfig()
	cfg.ExtraSpecs = config.ExtraSpecsPolicy{AllowedEnv: []string{"MY_BENIGN_VAR"}}
	specs, err := Parse(json.RawMessage(`{"extra_env": {"MY_BENIGN_VAR": "hello"}}`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	res, err := specs.Resolve(cfg)
	if err != nil {
		t.Fatalf("Resolve of an operator-allowlisted var: %v", err)
	}
	if res.ExtraEnv["MY_BENIGN_VAR"] != "hello" {
		t.Errorf("ExtraEnv = %v, want MY_BENIGN_VAR=hello", res.ExtraEnv)
	}
}

func TestParseRejectsHardReservedEvenIfAllowlisted(t *testing.T) {
	// Parse runs the reserved check without config, so allowlisting a reserved
	// name cannot make it settable: Parse rejects it before Resolve runs.
	for _, name := range []string{"RUN_AS_ROOT", "GARM_CRED_WAIT_SECONDS", "WAIT_FOR_DOCKER_SECONDS", "PATH", "LD_PRELOAD", "BASH_ENV", "IFS", "NODE_OPTIONS", "RUNNER_EPHEMERAL", "DOCKER_HOST",
		"SHELLOPTS", "BASHOPTS", "PS4", "DOTNET_STARTUP_HOOKS", "PYTHONPATH", "PYTHONHOME", "PYTHONSTARTUP", "PYTHONUSERBASE",
		"PYTHONPLATLIBDIR", "PYTHONPYCACHEPREFIX", "pythonpath"} {
		t.Run(name, func(t *testing.T) {
			raw := json.RawMessage(`{"extra_env": {"` + name + `": "x"}}`)
			if _, err := Parse(raw); err == nil {
				t.Fatalf("Parse hard-reserved %q = nil error, want reject regardless of allowlist", name)
			}
		})
	}
}

// Only the PYTHON* variables that say where Python loads code from are reserved.
func TestParseAcceptsHarmlessInterpreterVariables(t *testing.T) {
	for _, name := range []string{"PYTHONUNBUFFERED", "PYTHONDONTWRITEBYTECODE", "PYTHONHASHSEED", "PYTHONWARNINGS", "DOTNET_CLI_TELEMETRY_OPTOUT"} {
		if _, err := Parse(json.RawMessage(`{"extra_env": {"` + name + `": "1"}}`)); err != nil {
			t.Errorf("Parse extra_env %s: %v", name, err)
		}
	}
}

// GARM_* is reserved for extra_env without exceptions. GARM_JOB_HOOKS, the
// runner image's job-hook mode, is set by the provider from the typed job_hooks
// setting, so a pool cannot reach it through extra_env, even if the operator
// allowlists the name.
func TestParseRejectsGarmJobHooksInExtraEnv(t *testing.T) {
	for _, name := range []string{
		"GARM_JOB_HOOKS", "garm_job_hooks", "Garm_Job_Hooks", "GARM_JOB_HOOKS_TIMEOUT",
		"GARM_DIAG_DIR", "GARM_CRED_WAIT_SECONDS", "GARM_EXTERNALS_SEEDED_MARKER",
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"extra_env": map[string]string{name: "warn"}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = Parse(raw)
			if err == nil {
				t.Fatalf("Parse extra_env %q = nil error, want reject", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q should name the rejected variable %q", err, name)
			}
		})
	}
}

// --- job_hooks (typed pool setting) --------------------------------------------

func TestParseJobHooks(t *testing.T) {
	for _, mode := range []string{"fail", "warn", "off"} {
		s, err := Parse(json.RawMessage(`{"job_hooks": "` + mode + `"}`))
		if err != nil {
			t.Fatalf("Parse job_hooks=%s: %v", mode, err)
		}
		if s.JobHooks != mode {
			t.Errorf("JobHooks = %q, want %q", s.JobHooks, mode)
		}
	}
}

func TestParseRejectsInvalidJobHooks(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown value": `{"job_hooks": "sometimes"}`,
		"wrong case":    `{"job_hooks": "WARN"}`,
		"empty":         `{"job_hooks": ""}`,
		"boolean":       `{"job_hooks": false}`,
		"number":        `{"job_hooks": 0}`,
		"null":          `{"job_hooks": null}`,
		"array":         `{"job_hooks": ["off"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(json.RawMessage(raw)); err == nil {
				t.Errorf("Parse(%s) = nil error, want a schema rejection", raw)
			}
		})
	}
}

func TestSchemaDescribesJobHooksEnum(t *testing.T) {
	var m struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(SchemaJSON()), &m); err != nil {
		t.Fatal(err)
	}
	got := m.Properties["job_hooks"].Enum
	if strings.Join(got, ",") != "fail,warn,off" {
		t.Errorf("job_hooks enum = %v, want [fail warn off]", got)
	}
}

// Resolution order is the pool's value, then the config default, then "fail".
// There is no ceiling: turning a check off is not a privilege escalation.
func TestResolveJobHooksPrecedence(t *testing.T) {
	tests := []struct {
		name, config, pool, want string
	}{
		{"nothing set", "", "", "fail"},
		{"config default", "warn", "", "warn"},
		{"pool beats config", "warn", "off", "off"},
		{"pool restores fail", "off", "fail", "fail"},
		{"pool without config", "", "warn", "warn"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.JobHooks = tc.config
			raw := json.RawMessage(`{}`)
			if tc.pool != "" {
				raw = json.RawMessage(`{"job_hooks": "` + tc.pool + `"}`)
			}
			specs, err := Parse(raw)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			res, err := specs.Resolve(cfg)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if res.JobHooks != tc.want {
				t.Errorf("Resolved.JobHooks = %q, want %q", res.JobHooks, tc.want)
			}
		})
	}
}

// --- published schema is valid, parseable JSON ------------------------------

func TestSchemaJSONIsValidParseableSchema(t *testing.T) {
	var m map[string]any
	if err := json.Unmarshal([]byte(SchemaJSON()), &m); err != nil {
		t.Fatalf("SchemaJSON() is not valid JSON: %v", err)
	}
	if m["$schema"] != "http://json-schema.org/draft-07/schema#" {
		t.Errorf("published schema is not draft-07: $schema=%v", m["$schema"])
	}
	props, ok := m["properties"].(map[string]any)
	if !ok {
		t.Fatal("published schema has no properties object")
	}
	for _, want := range []string{"flavor", "dind_mode", "runner_memory", "dind_memory", "runner_cpus", "dind_cpus", "storage_driver", "runner_labels", "extra_env"} {
		if _, ok := props[want]; !ok {
			t.Errorf("published schema is missing property %q", want)
		}
	}
	if m["additionalProperties"] != false {
		t.Errorf("published schema must set additionalProperties:false, got %v", m["additionalProperties"])
	}
}

// --- GARM-reserved keys (ADR-005) -------------------------------------------

// garmWrapper is a base64 JSON string, the encoding GARM uses for the
// []byte runner_install_template it injects.
const garmWrapper = "IyEvYmluL2Jhc2gKZWNobyB3cmFwcGVyCg=="

// TestParseAcceptsAndIgnoresGarmInjectedRunnerInstallTemplate: GARM v0.2.x
// injects runner_install_template into every CreateInstance extra_specs. It is
// accepted and has no effect.
func TestParseAcceptsAndIgnoresGarmInjectedRunnerInstallTemplate(t *testing.T) {
	cases := map[string]string{
		"injected-only":       `{"runner_install_template":"` + garmWrapper + `"}`,
		"with-admin-settings": `{"dind_mode":"none","runner_install_template":"` + garmWrapper + `","flavor":"big"}`,
		"null-value":          `{"runner_install_template":null}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := Parse(json.RawMessage(raw))
			if err != nil {
				t.Fatalf("Parse(%s) = %v, want success", raw, err)
			}
			if _, err := got.Resolve(testConfig()); err != nil {
				t.Fatalf("Resolve after Parse(%s) = %v, want success", raw, err)
			}
		})
	}

	withAdmin, err := Parse(json.RawMessage(cases["with-admin-settings"]))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if withAdmin.DindMode != "none" || withAdmin.Flavor != "big" {
		t.Errorf("admin settings beside the reserved key were lost: %+v", withAdmin)
	}
}

// TestParseStillRejectsUnknownKeysBesideReservedKey: the reserved-key
// allowance is an exact-name allowlist, not a loosening of
// additionalProperties:false.
func TestParseStillRejectsUnknownKeysBesideReservedKey(t *testing.T) {
	cases := map[string]string{
		"unknown-admin-key":    `{"runner_install_template":"` + garmWrapper + `","privileged":true}`,
		"raw-image":            `{"runner_install_template":"` + garmWrapper + `","image":"evil/image:latest"}`,
		"case-variant":         `{"Runner_Install_Template":"` + garmWrapper + `"}`,
		"garm-extra-context":   `{"extra_context":{"k":"v"}}`,
		"garm-pre-install":     `{"pre_install_scripts":{"00-x.sh":"ZWNobw=="}}`,
		"garm-boot-debug":      `{"enable_boot_debug":true}`,
		"non-object-null":      `null`,
		"non-object-array":     `["runner_install_template"]`,
		"reserved-wrong-type":  `{"runner_install_template":{"nested":true}}`,
		"reserved-wrong-type2": `{"runner_install_template":42}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(json.RawMessage(raw)); err == nil {
				t.Fatalf("Parse(%s) = nil, want rejection", raw)
			}
		})
	}
}

// TestStripGarmReservedKeysDoesNotRewriteUntouchedPayloads: a payload without
// a reserved key reaches the schema byte-for-byte unchanged.
func TestStripGarmReservedKeysDoesNotRewriteUntouchedPayloads(t *testing.T) {
	raw := json.RawMessage(`{ "dind_mode" : "none" }`)
	got, err := stripGarmReservedKeys(raw)
	if err != nil {
		t.Fatalf("stripGarmReservedKeys: %v", err)
	}
	if string(got) != string(raw) {
		t.Errorf("payload rewritten: got %s, want %s", got, raw)
	}

	stripped, err := stripGarmReservedKeys(json.RawMessage(`{"runner_install_template":"` + garmWrapper + `","dind_mode":"none"}`))
	if err != nil {
		t.Fatalf("stripGarmReservedKeys: %v", err)
	}
	if strings.Contains(string(stripped), "runner_install_template") {
		t.Errorf("reserved key not stripped: %s", stripped)
	}
}

// A value with a line break could add a line, and so another variable, to a file
// that keeps one variable per line, such as the runner's .env.
func TestParseRejectsLineBreaksInExtraEnvValues(t *testing.T) {
	for _, value := range []string{"a\nB=c", "a\r\nB=c", "a\rb", "a\n", "a\x00b"} {
		raw, err := json.Marshal(map[string]any{"extra_env": map[string]string{"MY_FLAG": value}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = Parse(raw)
		if err == nil || !strings.Contains(err.Error(), `"MY_FLAG"`) {
			t.Errorf("Parse extra_env value %q: error %v, want a rejection that names the key", value, err)
			continue
		}
		if strings.Contains(err.Error(), "B=c") {
			t.Errorf("the error shows the value: %v", err)
		}
	}
	for _, value := range []string{"", "plain", "a b\tc", `{"json":"x"}`, "é"} {
		raw, err := json.Marshal(map[string]any{"extra_env": map[string]string{"MY_FLAG": value}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(raw); err != nil {
			t.Errorf("Parse extra_env value %q: %v", value, err)
		}
	}
}
