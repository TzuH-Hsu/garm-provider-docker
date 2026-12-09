package hostgc

import (
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// RoleReclaimTombstone is the role of a volume wipe's claim (ADR-007, Volume wipes): a
// never-started container whose name is taken while a wipe of that volume may run. It
// is not a cache helper, so the leaked-helper reaper leaves it alone.
const RoleReclaimTombstone = "reclaim-tombstone"

// LabelReclaimKind is the cache kind of the volume a tombstone claims. It decides how
// long the tombstone is kept.
const LabelReclaimKind = "garm.docker/reclaim-kind"

// Name prefixes of a wipe's claim and of its helper.
const (
	tombstonePrefix  = "garm-reclaim-"
	wipeHelperPrefix = "garm-wipe-"
)

// TombstoneName is the reclaim tombstone of volume, the resolved name a create pinned,
// which may be a "-x" alternate (ADR-003).
func TombstoneName(volume string) string {
	return tombstonePrefix + hashHex(shortHashLen, volume)
}

// WipeHelperName is the wipe helper of volume. Only one can exist, so no two wipes of
// one volume run at once, and a tombstone is kept while it exists.
func WipeHelperName(volume string) string {
	return wipeHelperPrefix + hashHex(shortHashLen, volume)
}

// TombstoneLabels returns the labels of controllerID's tombstone for a volume of kind,
// listed with createdAt: managed, the role, the volume's name and CreatedAt, and no
// instance name.
func TombstoneLabels(controllerID, volume, createdAt string, kind spec.CacheKind) map[string]string {
	labels := OwnedLabels(controllerID, RoleReclaimTombstone)
	labels[LabelTargetVolume] = volume
	labels[LabelTargetCreated] = createdAt
	labels[LabelReclaimKind] = string(kind)
	return labels
}

// IsTombstone reports whether labels are a reclaim tombstone of any controller. A
// container that only has a tombstone's name proves nothing.
func IsTombstone(labels map[string]string) bool {
	return IsOwned(labels, "", RoleReclaimTombstone)
}

// TombstoneReleasable reports whether a round may remove a tombstone of kind created
// at created, at the daemon time now. Nothing is released while the wipe helper may
// still exist. A toolcache, pnpm or deps tombstone goes as soon as the helper is gone,
// since every partial state of those volumes is valid. An externals tombstone, or one of an
// unknown kind, is kept for timing.TombstoneHold.
func TombstoneReleasable(kind spec.CacheKind, created, now time.Time, helperExists bool) bool {
	if helperExists {
		return false
	}
	switch kind {
	case spec.CacheKindToolcache, spec.CacheKindPnpm, spec.CacheKindDeps:
		return true
	default:
		return now.Sub(created) >= timing.TombstoneHold
	}
}

// ReleasesAtOnce reports whether a wipe of kind releases its tombstone as soon as its
// helper is gone, rather than holding it.
func ReleasesAtOnce(kind spec.CacheKind) bool {
	return kind == spec.CacheKindToolcache || kind == spec.CacheKindPnpm || kind == spec.CacheKindDeps
}
