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

// [dep_cache] defaults and bounds (ADR-008, Configuration).
const (
	defaultDepCachePath       = "/opt/dep-cache"
	defaultDepCacheGeneration = "1"
	defaultDepCacheRotateDays = 30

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

	// RotateDays is the rotation period: 7 to 365, or 0 for no rotation.
	RotateDays int `toml:"rotate_days"`
}

// defaultDepCache is applied before decoding, so any key an operator sets wins.
func defaultDepCache() DepCache {
	return DepCache{
		Enabled:      false,
		AllowedTools: []string{DepToolGo},
		Path:         defaultDepCachePath,
		Generation:   defaultDepCacheGeneration,
		RotateDays:   defaultDepCacheRotateDays,
	}
}

// ToolAllowed reports whether a pool may enable tool.
func (d DepCache) ToolAllowed(tool string) bool {
	return slices.Contains(d.AllowedTools, tool)
}

// RotationOn reports whether volumes rotate every RotateDays.
func (d DepCache) RotationOn() bool { return d.RotateDays != 0 }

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
	return d.validatePath(c.Cache)
}

func (d DepCache) validateGeneration() error {
	if len(d.Generation) > maxDepCacheGenerationLen || !cacheSegmentPattern.MatchString(d.Generation) {
		return fmt.Errorf("generation %q is invalid: it is embedded in a Docker volume name and must be at most %d characters matching %s",
			d.Generation, maxDepCacheGenerationLen, cacheSegmentPattern.String())
	}
	return nil
}

// validateRotation requires 0 or 7-365 days, and act mode while rotation is on:
// without wipes every period would strand a full volume.
func (d DepCache) validateRotation(h HostGC) error {
	if d.RotateDays != 0 && (d.RotateDays < minDepCacheRotateDays || d.RotateDays > maxDepCacheRotateDays) {
		return fmt.Errorf("rotate_days = %d is out of range: must be %d to %d, or 0 to turn rotation off",
			d.RotateDays, minDepCacheRotateDays, maxDepCacheRotateDays)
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
