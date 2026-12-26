package spec

import (
	"testing"
	"time"
)

func TestTieredVolumeName(t *testing.T) {
	tests := []struct {
		tier CacheTier
		want string
	}{
		{"", "garm-cache-toolcache-rk-os-1"},
		{CacheTierTrusted, "garm-cache-toolcache-rk-os-1"},
		{CacheTierUntrusted, "garm-cache-toolcache-rk-os-1-u"},
	}
	for _, tt := range tests {
		if got := TieredVolumeName(ToolcacheVolumeName("rk", "os", "1"), tt.tier); got != tt.want {
			t.Errorf("TieredVolumeName(tier %q) = %q, want %q", tt.tier, got, tt.want)
		}
	}
}

// The trusted tier's toolcache and pnpm labels are unchanged, so existing volumes
// stay selected; the untrusted tier's carry the tier.
func TestToolcacheAndPnpmLabelsByTier(t *testing.T) {
	at := time.Unix(0, 0)
	for _, tier := range []CacheTier{"", CacheTierTrusted} {
		id := CacheVolumeIdentity{ControllerID: "c", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "os", Tier: tier}
		for _, l := range []map[string]string{id.ToolcacheLabels("1", at), id.PnpmLabels("9", at)} {
			if _, ok := l[LabelCacheTier]; ok {
				t.Errorf("tier %q: a trusted-tier volume carries %s: %v", tier, LabelCacheTier, l)
			}
		}
	}
	id := CacheVolumeIdentity{ControllerID: "c", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "os", Tier: CacheTierUntrusted}
	for _, l := range []map[string]string{id.ToolcacheLabels("1", at), id.PnpmLabels("9", at)} {
		if l[LabelCacheTier] != "untrusted" {
			t.Errorf("an untrusted-tier volume's %s = %q, want untrusted", LabelCacheTier, l[LabelCacheTier])
		}
	}
	if _, ok := id.DiagLabels(at)[LabelCacheTier]; ok {
		t.Error("diag logs are not tiered")
	}
}

// A create never crosses tiers, whichever volume exists first (ADR-008, Trust tiers).
func TestAdoptionNeverCrossesTiers(t *testing.T) {
	at := time.Unix(0, 0)
	trusted := CacheVolumeIdentity{ControllerID: "c", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "os"}
	untrusted := trusted
	untrusted.Tier = CacheTierUntrusted
	explicitTrusted := trusted.ToolcacheLabels("1", at)
	explicitTrusted[LabelCacheTier] = "trusted"
	odd := trusted.ToolcacheLabels("1", at)
	odd[LabelCacheTier] = "public"
	tests := []struct {
		name    string
		got     map[string]string
		want    map[string]string
		adopted bool
	}{
		{"trusted on trusted", trusted.ToolcacheLabels("1", at), trusted.ToolcacheLabels("1", at), true},
		{"untrusted on untrusted", untrusted.ToolcacheLabels("1", at), untrusted.ToolcacheLabels("1", at), true},
		{"trusted create, untrusted volume", untrusted.ToolcacheLabels("1", at), trusted.ToolcacheLabels("1", at), false},
		{"untrusted create, trusted volume", trusted.ToolcacheLabels("1", at), untrusted.ToolcacheLabels("1", at), false},
		{"trusted pnpm create, untrusted volume", untrusted.PnpmLabels("9", at), trusted.PnpmLabels("9", at), false},
		{"an explicit trusted label is the trusted tier", explicitTrusted, trusted.ToolcacheLabels("1", at), true},
		{"an unknown tier is never adopted", odd, trusted.ToolcacheLabels("1", at), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateAdoptedCacheVolume("v", tt.got, tt.want)
			if (err == nil) != tt.adopted {
				t.Fatalf("ValidateAdoptedCacheVolume = %v, want adopted %v", err, tt.adopted)
			}
		})
	}
}

// An untrusted create's label filter asks for the tier, so the daemon returns only
// untrusted-tier volumes; a trusted create's cannot exclude them, and relies on the
// adoption check above.
func TestCacheIdentityFilterCarriesTheUntrustedTier(t *testing.T) {
	id := CacheVolumeIdentity{ControllerID: "c", RepoKey: "rk", RepoURLDigest: "dg", OSKey: "os", Tier: CacheTierUntrusted}
	f := CacheIdentityFilter(id.ToolcacheLabels("1", time.Unix(0, 0)))
	if !f.ExactMatch("label", LabelCacheTier+"=untrusted") {
		t.Fatalf("filter %v does not ask for the untrusted tier", f.Get("label"))
	}
}
