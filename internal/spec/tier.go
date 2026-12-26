package spec

import "fmt"

// CacheTier is a pool's cache trust tier, extra_specs.cache_tier (ADR-008, Trust
// tiers). It keys the toolcache, the pnpm store and the dependency cache, so what an
// untrusted-tier pool's jobs write never reaches a trusted-tier pool's jobs.
type CacheTier string

const (
	// CacheTierTrusted is the default. Its toolcache and pnpm volumes keep the names
	// and labels they had before tiers existed, so nothing is migrated.
	CacheTierTrusted CacheTier = "trusted"

	// CacheTierUntrusted gets volumes of its own: their names end in
	// cacheTierUntrustedSuffix and they carry LabelCacheTier=untrusted.
	CacheTierUntrusted CacheTier = "untrusted"
)

// LabelCacheTier is a cache volume's tier. A toolcache or pnpm volume without it is a
// trusted-tier volume; a deps volume always carries it.
const LabelCacheTier = "garm.docker/cache-tier"

// cacheTierUntrustedSuffix ends the name of every untrusted-tier cache volume.
const cacheTierUntrustedSuffix = "-u"

// Untrusted reports whether t is the untrusted tier. Every other value, the empty
// one included, is the trusted tier.
func (t CacheTier) Untrusted() bool { return t == CacheTierUntrusted }

// String returns the tier's label value: "trusted" for anything but the untrusted
// tier.
func (t CacheTier) String() string {
	if t.Untrusted() {
		return string(CacheTierUntrusted)
	}
	return string(CacheTierTrusted)
}

// TieredVolumeName returns name for the trusted tier and name with the untrusted
// suffix for the untrusted tier.
func TieredVolumeName(name string, tier CacheTier) string {
	if tier.Untrusted() {
		return name + cacheTierUntrustedSuffix
	}
	return name
}

// volumeTier is the tier a volume's labels declare: an absent label is the trusted
// tier, which every volume created before tiers existed belongs to.
func volumeTier(labels map[string]string) string {
	if v, ok := labels[LabelCacheTier]; ok {
		return v
	}
	return string(CacheTierTrusted)
}

// validateCacheTier returns an error unless a volume (got) is on the tier want
// expects. Docker's label filters cannot say "no such label", so a trusted-tier
// create, whose toolcache and pnpm labels carry no tier, would otherwise adopt an
// untrusted-tier volume of the same identity (ADR-008, Trust tiers).
func validateCacheTier(name string, got, want map[string]string) error {
	if g, w := volumeTier(got), volumeTier(want); g != w {
		return fmt.Errorf("cache volume %q already exists but is on cache tier %q, not %q; refusing to cross cache tiers", name, g, w)
	}
	return nil
}
