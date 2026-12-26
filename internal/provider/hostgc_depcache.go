package provider

import (
	"context"
	"log/slog"
	"slices"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// isDepsWithoutRotation reports whether labels are a deps volume with rotate_days = 0.
func isDepsWithoutRotation(labels map[string]string) bool {
	return spec.CacheKind(labels[spec.LabelCacheKind]) == spec.CacheKindDeps && labels[spec.LabelDepRotate] == "0"
}

// warnDepBacklog logs one WARN line when the round finds superseded deps volumes that
// it has not emptied (ADR-008, Rotation and reclaim): with rotation on, keys holding
// more than one such volume past grace, or one at least two periods old; without
// rotation, the count of eligible deps volumes left unemptied, which is expected when
// mode is not act. The line names the protection status that holds the wipes back.
// It is skipped when the volume or record read failed, since a shell could then not
// be told from a full volume.
func (r *hostGCRound) warnDepBacklog(ctx context.Context, l hostGCListings, set hostgc.ProtectionSet, noRotation int) {
	if slices.Contains(l.failed, "cache_volumes") || slices.Contains(l.failed, "records") {
		return
	}
	planned := make(map[string]bool, len(r.plan.vols))
	for _, d := range r.plan.vols {
		planned[d.Volume.Name] = true
	}
	events := hostgc.LatestVolumeEvents(l.records)
	b := hostgc.EvaluateDepBacklog(r.ownCacheVolumes(l), events, r.o.now, r.p.cfg.HostGC.VolumeGrace(), planned)
	if b.Keys == 0 && noRotation == 0 {
		return
	}
	args := []any{"protection", set.Status, "mode", r.p.cfg.HostGC.EffectiveMode()}
	if b.Keys > 0 {
		args = append(args, "affected_keys", b.Keys, "superseded_unemptied", b.Total,
			"worst_volume", b.WorstVolume, "oldest_epoch", b.WorstEpoch)
	}
	if noRotation > 0 {
		args = append(args, "superseded_unemptied_no_rotation", noRotation)
	}
	slog.WarnContext(ctx, "host GC round: superseded dependency cache volumes are not being emptied; each rotation period adds another full volume per repository and OS release until wipes run", args...)
}
