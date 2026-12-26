// Package extraspecs validates a pool's extra_specs (Parse) and resolves them
// against the operator's ceilings, flavors and allowlist (Resolve). The trust
// model is in ADR-005 and the fields are in docs/config-reference.md.
package extraspecs

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/xeipuuv/gojsonschema"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// schemaJSON is embedded so the schema Parse validates against and the one
// GetExtraSpecsJSONSchema returns are the same bytes.
//
//go:embed schema.json
var schemaJSON string

// compiledSchema is schemaJSON compiled at init. A malformed embedded schema is a
// build mistake, so it panics instead of failing on first use.
var compiledSchema = mustCompileSchema()

func mustCompileSchema() *gojsonschema.Schema {
	s, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(schemaJSON))
	if err != nil {
		panic(fmt.Sprintf("extraspecs: embedded schema.json is not a valid JSON Schema: %v", err))
	}
	return s
}

// SchemaJSON returns the published extra_specs JSON Schema, the same bytes Parse
// validates against.
func SchemaJSON() string { return schemaJSON }

// ExtraSpecs is the accepted extra_specs surface; every field is optional. There
// is deliberately no field for an image reference, docker_host, the privileged
// flag or a Docker label: the schema's additionalProperties:false keeps them out.
type ExtraSpecs struct {
	// Flavor names a [flavors.<name>] entry, the only way a pool varies the image
	// (ADR-002).
	Flavor string `json:"flavor,omitempty"`

	DindMode string `json:"dind_mode,omitempty"`

	RunnerMemory string `json:"runner_memory,omitempty"`
	DindMemory   string `json:"dind_memory,omitempty"`

	RunnerCPUs string `json:"runner_cpus,omitempty"`
	DindCPUs   string `json:"dind_cpus,omitempty"`

	StorageDriver string `json:"storage_driver,omitempty"`

	// JobHooks overrides the config's job_hooks for this pool: what the runner
	// image's job-started hook does when a check finds damage (fail, warn, off).
	// It has no ceiling: turning a check off is not a privilege escalation.
	JobHooks string `json:"job_hooks,omitempty"`

	// RunnerLabels are appended to the runner labels. They take effect without JIT
	// only.
	RunnerLabels []string `json:"runner_labels,omitempty"`

	// ExtraEnv holds extra runner-container variables. Provider-injected values win
	// any collision when the provider merges them.
	ExtraEnv map[string]string `json:"extra_env,omitempty"`

	// DindCache opts the pool into the cross-job DinD image cache (ADR-006). It is
	// accepted only under the [dind_cache] ceiling and with an effective dind_mode of
	// privileged-sidecar. Retention stays operator-only.
	DindCache bool `json:"dind_cache,omitempty"`

	// DepCache names the tools whose dependency cache this pool enables (ADR-008). It
	// is accepted only under the [dep_cache] ceiling and for tools in its
	// allowed_tools; everything else about the cache stays operator-only.
	DepCache []string `json:"dep_cache,omitempty"`

	// CacheTier is "trusted" (the default) or "untrusted" (ADR-008, Trust tiers). It
	// keys the toolcache, the pnpm store and the dependency cache, so an
	// untrusted-tier pool's jobs never write what a trusted-tier pool's jobs read.
	CacheTier string `json:"cache_tier,omitempty"`
}

// envNameRE is the env-name charset, mirrored from the schema. Without it the key
// "JIT_CONFIG_ENABLED=false" reaches Docker as a variable named JIT_CONFIG_ENABLED,
// past the exact-name checks.
var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validEnvName(name string) bool { return envNameRE.MatchString(name) }

// reservedEnvPrefixes and reservedEnvExact are the names extra_env may never set,
// even if allowlisted; ADR-005 gives the reasons. They are matched in Go,
// case-insensitively, because RE2 cannot express that denylist in the schema.
var (
	reservedEnvPrefixes = []string{"RUNNER_", "DOCKER_", "ACTIONS_RUNNER_INPUT_", "GARM_", "LD_"}
	reservedEnvExact    = []string{
		"JIT_CONFIG_ENABLED", "GITHUB_URL", "RUN_AS_ROOT",
		"WAIT_FOR_DOCKER_SECONDS", "BASH_ENV", "ENV", "IFS", "PATH", "NODE_OPTIONS",
		"SHELLOPTS", "BASHOPTS", "PS4", "DOTNET_STARTUP_HOOKS",
		// The variables that say where Python loads code from. The rest of PYTHON*
		// stays available.
		"PYTHONPATH", "PYTHONHOME", "PYTHONSTARTUP", "PYTHONUSERBASE",
		"PYTHONPLATLIBDIR", "PYTHONPYCACHEPREFIX",
	}
)

func reservedEnvName(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	for _, p := range reservedEnvPrefixes {
		if strings.HasPrefix(upper, p) {
			return true
		}
	}
	for _, e := range reservedEnvExact {
		if upper == e {
			return true
		}
	}
	return false
}

// garmReservedKeys are extra_specs keys that GARM owns. Parse strips them before
// validation, so they are accepted and ignored (see "Keys GARM adds" in ADR-005).
var garmReservedKeys = []string{"runner_install_template"}

// stripGarmReservedKeys returns raw without the garmReservedKeys entries. A
// reserved key whose value is neither a string nor null is an error, since GARM
// encodes it as base64. Anything that is not a JSON object is returned unchanged.
func stripGarmReservedKeys(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return raw, nil
	}

	kept := make(map[string]json.RawMessage, len(fields))
	stripped := false
	for name, value := range fields {
		if !isGarmReservedKey(name) {
			kept[name] = value
			continue
		}
		var asString string
		if err := json.Unmarshal(value, &asString); err != nil {
			return nil, fmt.Errorf("extra_specs.%s is reserved for GARM and must be a JSON string (GARM encodes it as base64): %w", name, err)
		}
		stripped = true
	}
	if !stripped {
		return raw, nil
	}

	out, err := json.Marshal(kept)
	if err != nil {
		return nil, fmt.Errorf("failed to re-encode extra_specs after removing GARM-reserved keys: %w", err)
	}
	return out, nil
}

// isGarmReservedKey matches case-sensitively: a near-miss spelling stays an
// unknown key and is rejected.
func isGarmReservedKey(name string) bool {
	return slices.Contains(garmReservedKeys, name)
}

// Parse validates raw against the embedded schema, fail-closed, and decodes it. It
// also rejects malformed and hard-reserved extra_env names and multi-line values, but
// takes no config: the allowlist and ceilings are Resolve's. An empty payload is treated as {}.
func Parse(raw json.RawMessage) (ExtraSpecs, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}

	raw, err := stripGarmReservedKeys(raw)
	if err != nil {
		return ExtraSpecs{}, err
	}

	result, err := compiledSchema.Validate(gojsonschema.NewBytesLoader(raw))
	if err != nil {
		// A load error means the bytes are not valid JSON.
		return ExtraSpecs{}, fmt.Errorf("extra_specs is not valid JSON: %w", err)
	}
	if !result.Valid() {
		msgs := make([]string, 0, len(result.Errors()))
		for _, e := range result.Errors() {
			msgs = append(msgs, e.String())
		}
		return ExtraSpecs{}, fmt.Errorf("extra_specs failed schema validation: %s", strings.Join(msgs, "; "))
	}

	// A second line of defense behind additionalProperties:false: a schema edit
	// cannot let an unknown key through.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s ExtraSpecs
	if err := dec.Decode(&s); err != nil {
		return ExtraSpecs{}, fmt.Errorf("failed to decode extra_specs: %w", err)
	}

	for name, value := range s.ExtraEnv {
		// The charset check comes first so a malformed key is rejected on its shape.
		if !validEnvName(name) {
			return ExtraSpecs{}, fmt.Errorf(
				"extra_specs.extra_env key %q is not a valid environment variable name: names must match %s (no '=', whitespace, unicode, or leading digit)",
				name, envNameRE.String())
		}
		// Reserved names are rejected even if the operator allowlists them.
		if reservedEnvName(name) {
			return ExtraSpecs{}, fmt.Errorf(
				"extra_specs.extra_env may not set the hard-reserved variable %q: the provider hard-reserves %v and prefixes %v regardless of allowed_env; provider-injected environment always wins",
				name, reservedEnvExact, reservedEnvPrefixes)
		}
		// The value is not shown: it may be a secret.
		if strings.ContainsAny(value, "\r\n\x00") {
			return ExtraSpecs{}, fmt.Errorf("extra_specs.extra_env %q has a line break or a NUL byte in its value; values must be a single line", name)
		}
	}

	return s, nil
}

// Resolved holds the values CreateInstance provisions with, already checked
// against the flavors, ceilings and allowlist.
type Resolved struct {
	Flavor string

	DindMode string

	RunnerImage string

	// RunnerMemoryBytes and DindMemoryBytes are the effective limits; 0 is unlimited.
	RunnerMemoryBytes int64
	DindMemoryBytes   int64

	// RunnerNanoCPUs and DindNanoCPUs are the effective CPU limits in Docker's
	// NanoCPUs; 0 is unlimited.
	RunnerNanoCPUs int64
	DindNanoCPUs   int64

	StorageDriver string

	// JobHooks is the effective job-hook mode: the pool's value, else the
	// config's, else "fail". It is never empty.
	JobHooks string

	ExtraRunnerLabels []string

	// ExtraEnv is merged after the provider's own env, so provider values win.
	ExtraEnv map[string]string

	// DindCache reports that the pool opted into the DinD image cache. Whether an
	// allocation gets a slot also depends on the ceiling, the mode and the entity
	// scope, decided at create time (ADR-006); CheckDindCache validates the first two.
	DindCache bool

	// DepCacheTools are the tools the pool enables for its dependency cache, sorted.
	// Whether an allocation gets a volume also depends on the ceiling, the entity
	// scope, the runner image and host GC, decided at create time (ADR-008);
	// CheckDepCache validates the ceiling and the tools.
	DepCacheTools []string

	// CacheTier is the pool's cache tier; anything but the untrusted tier is the
	// trusted tier.
	CacheTier spec.CacheTier
}

// Resolve checks s against cfg and returns the values to provision with. A memory
// or CPU override above the effective ceiling is rejected, not clamped. Errors come back
// before any Docker operation, so a bad extra_specs leaves nothing allocated.
func (s ExtraSpecs) Resolve(cfg config.Config) (Resolved, error) {
	if s.Flavor != "" {
		if _, ok := cfg.Flavors[s.Flavor]; !ok {
			return Resolved{}, fmt.Errorf("extra_specs.flavor %q is not a configured flavor (define [flavors.%s] in the provider config)", s.Flavor, s.Flavor)
		}
	}

	// EffectiveDindMode is the single enforcement point for allowed_dind_modes (ADR-005).
	dindMode, err := cfg.EffectiveDindMode(s.DindMode)
	if err != nil {
		return Resolved{}, fmt.Errorf("extra_specs.dind_mode rejected: %w", err)
	}

	runnerCeiling, err := cfg.EffectiveRunnerMemoryBytes(s.Flavor)
	if err != nil {
		return Resolved{}, fmt.Errorf("failed to resolve the runner_memory ceiling: %w", err)
	}
	runnerMemoryBytes, err := boundMemory("runner_memory", s.RunnerMemory, runnerCeiling)
	if err != nil {
		return Resolved{}, err
	}

	dindCeiling, err := cfg.EffectiveDindMemoryBytes(s.Flavor)
	if err != nil {
		return Resolved{}, fmt.Errorf("failed to resolve the dind_memory ceiling: %w", err)
	}
	dindMemoryBytes, err := boundMemory("dind_memory", s.DindMemory, dindCeiling)
	if err != nil {
		return Resolved{}, err
	}

	runnerCPUCeiling, err := cfg.EffectiveRunnerNanoCPUs(s.Flavor)
	if err != nil {
		return Resolved{}, fmt.Errorf("failed to resolve the runner_cpus ceiling: %w", err)
	}
	runnerNanoCPUs, err := boundCPUs("runner_cpus", s.RunnerCPUs, runnerCPUCeiling)
	if err != nil {
		return Resolved{}, err
	}

	dindCPUCeiling, err := cfg.EffectiveDindNanoCPUs(s.Flavor)
	if err != nil {
		return Resolved{}, fmt.Errorf("failed to resolve the dind_cpus ceiling: %w", err)
	}
	dindNanoCPUs, err := boundCPUs("dind_cpus", s.DindCPUs, dindCPUCeiling)
	if err != nil {
		return Resolved{}, err
	}

	// The allowlist defaults to empty, so no extra env passes unless the operator
	// opts a name in. Names are sorted so the error is deterministic.
	if len(s.ExtraEnv) > 0 {
		names := make([]string, 0, len(s.ExtraEnv))
		for name := range s.ExtraEnv {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if !cfg.ExtraSpecs.EnvAllowed(name) {
				return Resolved{}, fmt.Errorf(
					"extra_specs.extra_env key %q is not on the operator's allowlist ([extra_specs].allowed_env); extra env is fail-closed and rejected by default unless the operator opts the name in",
					name)
			}
		}
	}

	storageDriver := cfg.StorageDriver
	if s.StorageDriver != "" {
		storageDriver = s.StorageDriver
	}

	return Resolved{
		Flavor:            s.Flavor,
		DindMode:          dindMode,
		RunnerImage:       cfg.EffectiveRunnerImage(s.Flavor),
		RunnerMemoryBytes: runnerMemoryBytes,
		DindMemoryBytes:   dindMemoryBytes,
		RunnerNanoCPUs:    runnerNanoCPUs,
		DindNanoCPUs:      dindNanoCPUs,
		StorageDriver:     storageDriver,
		JobHooks:          cfg.EffectiveJobHooks(s.JobHooks),
		ExtraRunnerLabels: s.RunnerLabels,
		ExtraEnv:          s.ExtraEnv,
		DindCache:         s.DindCache,
		DepCacheTools:     slices.Sorted(slices.Values(s.DepCache)),
		CacheTier:         resolveCacheTier(s.CacheTier),
	}, nil
}

// CheckDindCache rejects dind_cache=true unless the operator ceiling is on and the
// effective dind_mode is privileged-sidecar. ValidatePoolInfo runs it, so a pool that
// could never use a slot is reported when it is edited (ADR-006, Configuration).
// CreateInstance does not: an allocation of such a pool falls back to a per-job data
// root with a log line, so turning the ceiling off is a safe rollback that never fails
// a create.
func CheckDindCache(cfg config.Config, r Resolved) error {
	if !r.DindCache {
		return nil
	}
	if !cfg.DindCache.Enabled {
		return fmt.Errorf("extra_specs.dind_cache is true but the operator ceiling [dind_cache].enabled is false; enable it in the provider config or remove the key from the pool")
	}
	if r.DindMode != config.DindModePrivilegedSidecar {
		return fmt.Errorf("extra_specs.dind_cache requires the effective dind_mode %q, got %q", config.DindModePrivilegedSidecar, r.DindMode)
	}
	return nil
}

// resolveCacheTier maps extra_specs.cache_tier, which the schema limits to the two
// tiers, to its spec value; an unset key is the trusted tier.
func resolveCacheTier(v string) spec.CacheTier {
	if v == string(spec.CacheTierUntrusted) {
		return spec.CacheTierUntrusted
	}
	return spec.CacheTierTrusted
}

// depCacheTrustNote is what every dep_cache rejection repeats (ADR-008, Trust gate).
const depCacheTrustNote = `on a trusted-tier dep_cache pool the runner image's trust gate fails fork pull requests, pull_request_target, issue_comment, dependency bots and every event not in [dep_cache].trusted_events before their first step, unless the provider config sets [dep_cache].untrusted = "allow"; route those jobs to a pool with cache_tier = "untrusted" or without dep_cache`

// CheckDepCache rejects extra_specs.dep_cache unless the operator ceiling is on and
// every tool is in [dep_cache].allowed_tools, and on an untrusted-tier pool rejects pip
// and uv, and the cache unless [host_gc].mode = "act", since that tier always rotates
// (ADR-008, Configuration). It also rejects the cache next to an extra_env that replaces
// the runner images' job-started hook, which holds the trust gate. ValidatePoolInfo runs
// it. CreateInstance does not: an allocation of such a pool falls back to no volume with
// a log line, so turning the ceiling off is a safe rollback that never fails a create.
func CheckDepCache(cfg config.Config, r Resolved) error {
	if len(r.DepCacheTools) == 0 {
		return nil
	}
	if !cfg.DepCache.Enabled {
		return fmt.Errorf("extra_specs.dep_cache is set but the operator ceiling [dep_cache].enabled is false; enable it in the provider config or remove the key from the pool (%s)", depCacheTrustNote)
	}
	for _, tool := range r.DepCacheTools {
		if !cfg.DepCache.ToolAllowed(tool) {
			return fmt.Errorf("extra_specs.dep_cache names %q, which is not in the operator's [dep_cache].allowed_tools %v (%s)", tool, cfg.DepCache.AllowedTools, depCacheTrustNote)
		}
	}
	if hook, ok := r.ExtraEnv[spec.JobStartedHookEnv]; ok && hook != spec.JobStartedHookPath {
		return fmt.Errorf("extra_specs.dep_cache cannot be combined with extra_env %s=%q: it replaces the runner image's job-started hook, which holds the dependency cache's trust gate; remove one of the two (%s)", spec.JobStartedHookEnv, hook, depCacheTrustNote)
	}
	if !r.CacheTier.Untrusted() {
		return nil
	}
	for _, tool := range r.DepCacheTools {
		if tool == config.DepToolPip || tool == config.DepToolUV {
			return fmt.Errorf("extra_specs.dep_cache names %q on an untrusted-tier pool: a shared %s cache hands a job that can write it a path into later jobs, so it is never shared on the untrusted tier (%s)", tool, tool, depCacheTrustNote)
		}
	}
	if cfg.HostGC.EffectiveMode() != config.HostGCModeAct {
		return fmt.Errorf(`extra_specs.dep_cache on an untrusted-tier pool needs [host_gc] mode = "act" (it is %q): the untrusted tier always rotates, and a rotated-out volume is emptied only by a round that acts (%s)`, cfg.HostGC.EffectiveMode(), depCacheTrustNote)
	}
	return nil
}

// boundMemory returns the ceiling when there is no override, else the override,
// rejected if it exceeds a finite ceiling (0 means no limit). A zero override is
// rejected too: Docker treats a 0 limit as unset, which would drop the ceiling.
func boundMemory(field, override string, ceilingBytes int64) (int64, error) {
	if override == "" {
		return ceilingBytes, nil
	}
	req, err := config.ParsePositiveByteSize(override)
	if err != nil {
		return 0, fmt.Errorf("extra_specs.%s %q: %w", field, override, err)
	}
	if ceilingBytes > 0 && req > ceilingBytes {
		return 0, fmt.Errorf(
			"extra_specs.%s %q (%d bytes) exceeds the configured ceiling of %d bytes; extra_specs may only request within the operator's limit (reject-not-clamp)",
			field, override, req, ceilingBytes)
	}
	return req, nil
}

// boundCPUs is boundMemory for a CPU limit in Docker's NanoCPUs.
func boundCPUs(field, override string, ceilingNanoCPUs int64) (int64, error) {
	if override == "" {
		return ceilingNanoCPUs, nil
	}
	req, err := config.ParsePositiveCPUs(override)
	if err != nil {
		return 0, fmt.Errorf("extra_specs.%s %q: %w", field, override, err)
	}
	if ceilingNanoCPUs > 0 && req > ceilingNanoCPUs {
		return 0, fmt.Errorf(
			"extra_specs.%s %q exceeds the configured ceiling of %g CPUs; extra_specs may only request within the operator's limit (reject-not-clamp)",
			field, override, float64(ceilingNanoCPUs)/1e9)
	}
	return req, nil
}
