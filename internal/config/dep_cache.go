package config

import (
	"fmt"
	"slices"
)

// Tool names of [dep_cache].allowed_tools and extra_specs.dep_cache (ADR-008).
const (
	DepToolGo  = "go"
	DepToolPip = "pip"
	DepToolUV  = "uv"
	DepToolNpm = "npm"
)

// depCacheTools are every tool name ADR-008 specifies. depCacheToolsAvailable are the
// ones this release implements; the others are rejected until their own change.
var (
	depCacheTools          = []string{DepToolGo, DepToolPip, DepToolUV, DepToolNpm}
	depCacheToolsAvailable = []string{DepToolGo}
)

// [dep_cache].scope values (ADR-008, Cache kind and keys).
const (
	// DepCacheScopeRepository keys a volume by repository, OS release and tier. The
	// default.
	DepCacheScopeRepository = "repository"
	// DepCacheScopePool also keys it by pool.
	DepCacheScopePool = "pool"
)

// [dep_cache].untrusted values (ADR-008, Trust gate).
const (
	// DepCacheUntrustedFail stops an untrusted job on a trusted-tier pool before its
	// first step. The default.
	DepCacheUntrustedFail = "fail"
	// DepCacheUntrustedAllow turns the gate off for the provider entry.
	DepCacheUntrustedAllow = "allow"
)

// Gate modes on the create log line: the trusted tier's untrusted value, or none on
// the untrusted tier, which is never gated.
const depCacheGateNone = "none"

// [dep_cache] defaults and bounds (ADR-008, Configuration).
const (
	defaultDepCachePath                = "/opt/dep-cache"
	defaultDepCacheGeneration          = "1"
	defaultDepCacheRotateDays          = 30
	defaultDepCacheUntrustedRotateDays = 7

	minDepCacheRotateDays = 7
	maxDepCacheRotateDays = 365

	// maxDepCacheGenerationLen keeps the longest deps volume name under the 255-byte
	// limit of the local volume driver's directory names.
	maxDepCacheGenerationLen = 32
)

// runnerHomeDir is the runner user's home directory in the runner images. The
// dependency cache must not shadow it: it holds the job-local tool state ADR-008
// keeps out of the shared volume.
const runnerHomeDir = "/home/runner"

// DepCache is the [dep_cache] table (ADR-008): the operator ceiling on the
// per-repository language dependency cache. Nothing is mounted unless Enabled is
// true and a pool opts in with extra_specs.dep_cache.
type DepCache struct {
	// Enabled is the ceiling. It needs [cache].enabled, and with rotation on it needs
	// [host_gc].mode = "act", so a rotated-out volume is always wiped.
	Enabled bool `toml:"enabled"`

	// AllowedTools are the tools a pool may enable. Only "go" is available in this
	// release.
	AllowedTools []string `toml:"allowed_tools"`

	// Path is the in-runner mount point, under the same rules as toolcache_path, and
	// never at, inside or around toolcache_path, pnpm_store_path or the runner's home.
	Path string `toml:"path"`

	// Generation is a salt in the volume names. Raising it starts every repository on
	// a new, empty volume and supersedes the old ones.
	Generation string `toml:"generation"`

	// RotateDays is the trusted tier's rotation period: 7 to 365, or 0 for no
	// rotation.
	RotateDays int `toml:"rotate_days"`

	// UntrustedRotateDays is the untrusted tier's rotation period: 7 to 365, never
	// off, because it is the only bound on what an untrusted job leaves for the next.
	UntrustedRotateDays int `toml:"untrusted_rotate_days"`

	// Scope is "repository" (default) or "pool", which also keys a volume by pool.
	Scope string `toml:"scope"`

	// AllowOrgShared gives organization and enterprise pools a dependency cache. It
	// needs [cache].allow_org_shared as well, so sharing the toolcache across an
	// organization does not also share every member's dependency and build caches.
	AllowOrgShared bool `toml:"allow_org_shared"`

	// Untrusted is "fail" (default): on a trusted-tier pool the job-started trust gate
	// stops an untrusted job before its first step. "allow" turns the gate off.
	Untrusted string `toml:"untrusted"`

	// TrustedEvents and UntrustedActors are the gate's rule, with the semantics of
	// [dind_cache]'s lists of the same names but without the default-branch condition.
	TrustedEvents   []string `toml:"trusted_events"`
	UntrustedActors []string `toml:"untrusted_actors"`
}

// DefaultDepCache returns the [dep_cache] defaults Load applies, for callers that build
// a Config by hand.
func DefaultDepCache() DepCache { return defaultDepCache() }

// defaultDepCache is applied before decoding, so any key an operator sets wins.
func defaultDepCache() DepCache {
	return DepCache{
		Enabled:             false,
		AllowedTools:        []string{DepToolGo},
		Path:                defaultDepCachePath,
		Generation:          defaultDepCacheGeneration,
		RotateDays:          defaultDepCacheRotateDays,
		UntrustedRotateDays: defaultDepCacheUntrustedRotateDays,
		Scope:               DepCacheScopeRepository,
		AllowOrgShared:      false,
		Untrusted:           DepCacheUntrustedFail,
		TrustedEvents:       defaultDepCacheTrustedEvents(),
		UntrustedActors:     defaultDindCacheUntrustedActors(),
	}
}

// defaultDepCacheTrustedEvents are [dind_cache]'s trusted events plus pull_request:
// this cache is shared by every ref of the repository, so a same-repository pull
// request is as trusted as a push; the gate fails a fork's.
func defaultDepCacheTrustedEvents() []string {
	return append(defaultDindCacheTrustedEvents(), "pull_request")
}

// depCacheTrustableEvents are the only events trusted_events may list: a trigger
// that needs write access to the repository (push, schedule, workflow_dispatch,
// merge_group, release, repository_dispatch), or a pull request event whose payload
// carries the pull request the trust gate's fork test checks (pull_request,
// pull_request_review, pull_request_review_comment). Everything else is refused,
// because a non-collaborator can trigger it (issues, issue_comment, discussion,
// discussion_comment, watch, fork, check_run, check_suite, status,
// deployment_status, and others), it runs with the base repository's rights for a
// pull request that may come from a fork (pull_request_target), or a fork pull
// request's workflow can trigger it and it runs with the base repository's rights
// (workflow_run). The runner image's gate applies the same list, so an image never
// trusts an event outside it.
var depCacheTrustableEvents = []string{
	"push", "schedule", "workflow_dispatch", "merge_group", "release", "repository_dispatch",
	"pull_request", "pull_request_review", "pull_request_review_comment",
}

// ToolAllowed reports whether a pool may enable tool.
func (d DepCache) ToolAllowed(tool string) bool {
	return slices.Contains(d.AllowedTools, tool)
}

// RotationOn reports whether the trusted tier's volumes rotate every RotateDays. The
// untrusted tier's always rotate.
func (d DepCache) RotationOn() bool { return d.RotateDays != 0 }

// RotateDaysFor returns the effective rotation of the trusted or the untrusted tier.
func (d DepCache) RotateDaysFor(untrustedTier bool) int {
	if untrustedTier {
		return d.UntrustedRotateDays
	}
	return d.RotateDays
}

// PoolScoped reports whether volumes are keyed by pool as well.
func (d DepCache) PoolScoped() bool { return d.Scope == DepCacheScopePool }

// GateMode returns the trust gate's mode for a tier: "none" on the untrusted tier,
// which is never gated, else the untrusted setting ("fail" or "allow").
func (d DepCache) GateMode(untrustedTier bool) string {
	if untrustedTier {
		return depCacheGateNone
	}
	return d.Untrusted
}

// validateDepCache checks [dep_cache] against itself and the tables it depends on. A
// disabled table is not checked, as a disabled cache never uses its values.
func (c Config) validateDepCache() error {
	d := c.DepCache
	if !d.Enabled {
		return nil
	}
	if !c.Cache.Enabled {
		return fmt.Errorf("enabled = true needs [cache].enabled = true: the dependency cache uses the repository caches' eligibility and revalidation, and a provider entry with caches off must keep nothing of a repository between jobs")
	}
	if err := d.validateGeneration(); err != nil {
		return err
	}
	if err := d.validateRotation(c.HostGC); err != nil {
		return err
	}
	if err := d.validateTools(); err != nil {
		return err
	}
	if err := d.validateScope(c.Cache); err != nil {
		return err
	}
	if err := d.validateGate(); err != nil {
		return err
	}
	return d.validatePath(c.Cache)
}

// validateScope checks scope and allow_org_shared, which could never take effect
// without [cache].allow_org_shared.
func (d DepCache) validateScope(cache Cache) error {
	switch d.Scope {
	case DepCacheScopeRepository, DepCacheScopePool:
	default:
		return fmt.Errorf("scope %q is invalid: must be %q or %q", d.Scope, DepCacheScopeRepository, DepCacheScopePool)
	}
	if d.AllowOrgShared && !cache.AllowOrgShared {
		return fmt.Errorf("allow_org_shared = true needs [cache].allow_org_shared = true: organization and enterprise pools get no repository cache without it, so this could never take effect")
	}
	return nil
}

// validateGate checks the trust gate's mode and lists. The lists follow
// [dind_cache]'s rules for its lists of the same names, and trusted_events may list
// only depCacheTrustableEvents.
func (d DepCache) validateGate() error {
	switch d.Untrusted {
	case DepCacheUntrustedFail, DepCacheUntrustedAllow:
	default:
		return fmt.Errorf("untrusted %q is invalid: must be %q or %q", d.Untrusted, DepCacheUntrustedFail, DepCacheUntrustedAllow)
	}
	if err := validateTrustList("trusted_events", d.TrustedEvents, dindCacheEventPattern); err != nil {
		return err
	}
	for _, e := range d.TrustedEvents {
		if !slices.Contains(depCacheTrustableEvents, e) {
			return fmt.Errorf("trusted_events must not list %q: only %v may be listed, the events whose trigger needs write access to the repository or whose payload carries the pull request the trust gate checks; any other can start a job a non-collaborator controls",
				e, depCacheTrustableEvents)
		}
	}
	return validateTrustList("untrusted_actors", d.UntrustedActors, dindCacheActorPattern)
}

func (d DepCache) validateGeneration() error {
	if len(d.Generation) > maxDepCacheGenerationLen || !cacheSegmentPattern.MatchString(d.Generation) {
		return fmt.Errorf("generation %q is invalid: it is embedded in a Docker volume name and must be at most %d characters matching %s",
			d.Generation, maxDepCacheGenerationLen, cacheSegmentPattern.String())
	}
	return nil
}

// validateRotation requires 0 or 7-365 days on the trusted tier and 7-365 on the
// untrusted tier, and act mode while the trusted tier rotates: without wipes every
// period would strand a full volume. An untrusted-tier pool needs act mode as well,
// which ValidatePoolInfo checks, since that tier always rotates.
func (d DepCache) validateRotation(h HostGC) error {
	if d.RotateDays != 0 && (d.RotateDays < minDepCacheRotateDays || d.RotateDays > maxDepCacheRotateDays) {
		return fmt.Errorf("rotate_days = %d is out of range: must be %d to %d, or 0 to turn rotation off",
			d.RotateDays, minDepCacheRotateDays, maxDepCacheRotateDays)
	}
	if d.UntrustedRotateDays < minDepCacheRotateDays || d.UntrustedRotateDays > maxDepCacheRotateDays {
		return fmt.Errorf("untrusted_rotate_days = %d is out of range: must be %d to %d; the untrusted tier always rotates, because its period is the only bound on what an untrusted job leaves for the next ones",
			d.UntrustedRotateDays, minDepCacheRotateDays, maxDepCacheRotateDays)
	}
	if d.RotationOn() && h.EffectiveMode() != HostGCModeAct {
		return fmt.Errorf(`rotate_days = %d needs [host_gc] mode = "act" (it is %q): a rotated-out volume is emptied only by a round that acts; set rotate_days = 0 to run without rotation`,
			d.RotateDays, h.EffectiveMode())
	}
	return nil
}

func (d DepCache) validateTools() error {
	seen := map[string]bool{}
	for _, tool := range d.AllowedTools {
		if !slices.Contains(depCacheTools, tool) {
			return fmt.Errorf("allowed_tools entry %q is invalid: must be one of %v", tool, depCacheTools)
		}
		if seen[tool] {
			return fmt.Errorf("allowed_tools lists %q twice", tool)
		}
		seen[tool] = true
		if !slices.Contains(depCacheToolsAvailable, tool) {
			return fmt.Errorf("allowed_tools entry %q is not available in this release: only %v are implemented (ADR-008, phase 1)", tool, depCacheToolsAvailable)
		}
	}
	return nil
}

// validatePath applies toolcache_path's rules, then keeps the mount clear of the other
// cache mounts and of the runner's home directory, in either direction.
func (d DepCache) validatePath(cache Cache) error {
	if err := validateCacheMountPath("path", d.Path); err != nil {
		return err
	}
	others := []struct{ name, path string }{
		{"toolcache_path", cache.ToolcachePath},
		{"pnpm_store_path", cache.PnpmStorePath},
		{"the runner's home directory", runnerHomeDir},
	}
	canon := canonicalizeVarRun(d.Path)
	for _, o := range others {
		if o.path == "" {
			continue
		}
		other := canonicalizeVarRun(o.path)
		if pathIsAtOrUnder(canon, other) || pathIsAtOrUnder(other, canon) {
			return fmt.Errorf("path %q must not be at, inside or around %s (%q)", d.Path, o.name, o.path)
		}
	}
	return nil
}
