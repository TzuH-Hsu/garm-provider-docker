package config

import "fmt"

// Retain values for [dind_cache].retain (ADR-006).
const (
	// DindCacheRetainPulled keeps only images pulled from a registry. Locally built,
	// committed or loaded images and the build cache are removed before every job.
	DindCacheRetainPulled = "pulled"

	// DindCacheRetainAll also keeps the build cache and untagged local images. A
	// tagged local image is deleted when the scrub removes its last tag; its layers
	// stay in the build cache. It is for pools whose workflows are all trusted.
	DindCacheRetainAll = "all"
)

// [dind_cache] defaults and bounds (ADR-006, Configuration).
const (
	defaultDindCacheSlotsPerPool        = 1
	defaultDindCacheMaxSizeGiB          = 20
	defaultDindCacheMinFreeGiB          = 10
	defaultDindCacheMaxIdleDays         = 14
	defaultDindCacheScrubTimeoutSeconds = 300

	maxDindCacheSlotsPerPool = 8

	// minDindCacheScrubTimeoutSeconds leaves room for one daemon start and stop on a
	// slow disk.
	minDindCacheScrubTimeoutSeconds = 30

	// MaxDindCacheScrubTimeoutSeconds keeps one scrub helper, and with it the daemon
	// it runs on a slot, shorter than the 15-minute bound at which the provider
	// treats a leaked helper as wedged and the 20-minute in-flight create deadline
	// of the orphan sweep (ADR-004), so no cleanup path can release a lease while a
	// scrub daemon may still run on the slot.
	MaxDindCacheScrubTimeoutSeconds = 600
)

// DindCache is the [dind_cache] table (ADR-006): the operator ceiling on the
// cross-job DinD image cache. Nothing persists between jobs unless Enabled is
// true and a pool opts in with extra_specs.dind_cache.
type DindCache struct {
	// Enabled is the ceiling. With false, no pool can opt in.
	Enabled bool `toml:"enabled"`

	// SlotsPerPool is how many persistent data roots one (repository, pool) key
	// has, 1-8. Set it to the pool's max runners so concurrent jobs each find one.
	SlotsPerPool int `toml:"slots_per_pool"`

	// MaxSizeGiB caps images plus build cache per slot, checked at each lease.
	MaxSizeGiB int `toml:"max_size_gib"`

	// MinFreeGiB wipes the leased slot, and the largest idle slot, when the
	// filesystem holding it has less free space than this. 0 turns the check off.
	MinFreeGiB int `toml:"min_free_gib"`

	// MaxIdleDays wipes a slot not leased for this many days. 0 turns it off.
	MaxIdleDays int `toml:"max_idle_days"`

	// Retain is "pulled" (default) or "all".
	Retain string `toml:"retain"`

	// ScrubTimeoutSeconds bounds the quarantine helper that scrubs a slot.
	ScrubTimeoutSeconds int `toml:"scrub_timeout_seconds"`

	// TrustedEvents are the GitHub Actions events whose jobs may leave state for
	// the next job, when they also run on the default branch. Only events that need
	// write access to the repository may be listed (writeAccessEvents).
	TrustedEvents []string `toml:"trusted_events"`

	// UntrustedActors are actors, typically dependency bots, whose jobs never
	// count as trusted.
	UntrustedActors []string `toml:"untrusted_actors"`

	// Untrusted is "wipe" (default): a slot is wiped before its next job unless
	// the last job attested a trusted ref. "keep" turns the check off.
	Untrusted string `toml:"untrusted"`
}

// defaultDindCache is applied before decoding, so any key an operator sets wins.
func defaultDindCache() DindCache {
	return DindCache{
		Enabled:             false,
		SlotsPerPool:        defaultDindCacheSlotsPerPool,
		MaxSizeGiB:          defaultDindCacheMaxSizeGiB,
		MinFreeGiB:          defaultDindCacheMinFreeGiB,
		MaxIdleDays:         defaultDindCacheMaxIdleDays,
		Retain:              DindCacheRetainPulled,
		ScrubTimeoutSeconds: defaultDindCacheScrubTimeoutSeconds,
		TrustedEvents:       defaultDindCacheTrustedEvents(),
		UntrustedActors:     defaultDindCacheUntrustedActors(),
		Untrusted:           DindCacheUntrustedWipe,
	}
}

// validate checks the table only when it is enabled: a disabled cache never uses
// its values, and a Config built without Load has a zero table.
func (d DindCache) validate() error {
	if !d.Enabled {
		return nil
	}
	if d.SlotsPerPool < 1 || d.SlotsPerPool > maxDindCacheSlotsPerPool {
		return fmt.Errorf("slots_per_pool must be between 1 and %d, got %d", maxDindCacheSlotsPerPool, d.SlotsPerPool)
	}
	if d.MaxSizeGiB < 1 {
		return fmt.Errorf("max_size_gib must be >= 1, got %d", d.MaxSizeGiB)
	}
	if d.MinFreeGiB < 0 {
		return fmt.Errorf("min_free_gib must be >= 0, got %d", d.MinFreeGiB)
	}
	if d.MaxIdleDays < 0 {
		return fmt.Errorf("max_idle_days must be >= 0, got %d", d.MaxIdleDays)
	}
	switch d.Retain {
	case DindCacheRetainPulled, DindCacheRetainAll:
	default:
		return fmt.Errorf("retain %q is invalid: must be %q or %q", d.Retain, DindCacheRetainPulled, DindCacheRetainAll)
	}
	if d.ScrubTimeoutSeconds < minDindCacheScrubTimeoutSeconds || d.ScrubTimeoutSeconds > MaxDindCacheScrubTimeoutSeconds {
		return fmt.Errorf("scrub_timeout_seconds must be between %d and %d, got %d",
			minDindCacheScrubTimeoutSeconds, MaxDindCacheScrubTimeoutSeconds, d.ScrubTimeoutSeconds)
	}
	return d.validateTrust()
}
