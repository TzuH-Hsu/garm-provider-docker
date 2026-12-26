package hostgc

import (
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// CacheVolume is one of this controller's toolcache, pnpm, externals or deps volumes, as a
// round listed it. CreatedAt is the daemon's value, kept verbatim to key its events.
type CacheVolume struct {
	Name      string
	Labels    map[string]string
	CreatedAt string
}

// VolumeState is where a volume stands in the reclaim cycle.
type VolumeState string

const (
	// VolumeProtected: some live entry still selects it.
	VolumeProtected VolumeState = "protected"
	// VolumeInGrace: superseded, within volume_grace_minutes of its first record.
	VolumeInGrace VolumeState = "in_grace"
	// VolumeEligible: superseded past the grace. In log mode nothing happens to it.
	VolumeEligible VolumeState = "eligible"
	// VolumeShell: reclaimed and still superseded, so it is not wiped again.
	VolumeShell VolumeState = "shell"
)

// VolumeDecision is the round's verdict on one volume, and the event to write.
type VolumeDecision struct {
	Volume CacheVolume
	State  VolumeState
	// Write is the transition event to record, or "".
	Write RecordKind
	// Since is when the current supersession was first recorded (zero when the round
	// writes that record now, or the volume is protected).
	Since time.Time
}

// reclaimableKinds are the cache kinds a round may reclaim. Diagnostic-log volumes
// keep ADR-003's retention, and DinD slots ADR-006's slot GC.
var reclaimableKinds = map[spec.CacheKind]bool{
	spec.CacheKindToolcache: true,
	spec.CacheKindPnpm:      true,
	spec.CacheKindExternals: true,
	spec.CacheKindDeps:      true,
}

// Reclaimable reports whether labels are a toolcache, pnpm, externals or deps volume of
// controllerID, the only volumes a round considers.
func Reclaimable(labels map[string]string, controllerID string) bool {
	if labels[spec.LabelManaged] != "true" || labels[spec.LabelCache] != "true" {
		return false
	}
	if labels[spec.LabelControllerID] != controllerID {
		return false
	}
	return reclaimableKinds[spec.CacheKind(labels[spec.LabelCacheKind])]
}

// EvaluateVolumes decides every volume against a safe protection set, at the daemon
// time now. A volume becomes eligible only after its latest event is
// volume-superseded and at least grace old; a volume protected again restarts that.
// The caller must not call it with a set whose Status is not ProtectionOK.
func EvaluateVolumes(vols []CacheVolume, set ProtectionSet, events map[string]Record, now time.Time, grace time.Duration) []VolumeDecision {
	out := make([]VolumeDecision, 0, len(vols))
	for _, v := range vols {
		latest, has := events[volumeKey(v.Name, v.CreatedAt)]
		d := VolumeDecision{Volume: v}
		if set.ProtectsVolume(v.Labels, now) {
			d.State = VolumeProtected
			if has && latest.Kind != KindVolumeProtected {
				d.Write = KindVolumeProtected
			}
			out = append(out, d)
			continue
		}
		switch {
		case has && latest.Kind == KindVolumeReclaimed:
			d.State = VolumeShell
		case has && latest.Kind == KindVolumeSuperseded:
			d.Since = latest.Created
			d.State = VolumeInGrace
			if now.Sub(latest.Created) >= grace {
				d.State = VolumeEligible
			}
		default:
			// No history, or protected before: the grace starts with this record.
			d.State = VolumeInGrace
			d.Write = KindVolumeSuperseded
		}
		out = append(out, d)
	}
	return out
}
