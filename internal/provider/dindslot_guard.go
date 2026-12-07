package provider

import (
	"context"
	"log/slog"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// pruneGuardStaleAge is the age at which any provider reaps the burst guard as left
// behind by a dead owner. A holder keeps it for at most a scrub, a wipe and one
// low-free-space wipe of an idle slot, each bounded by scrub_timeout_seconds (at most
// 10 minutes) plus the provider's wait slack.
const pruneGuardStaleAge = 45 * time.Minute

// pruneGuard is the host-wide burst guard (ADR-006, Size cap and GC): a never-started
// container named spec.DindSlotPruneClaimName. Holding it is the only permission to
// run a large delete in a slot, so at most one runs on the host at a time.
type pruneGuard struct {
	id string
}

// held reports whether this process holds the guard.
func (g *pruneGuard) held() bool { return g != nil && g.id != "" }

// acquirePruneGuard tries once to claim the guard and never waits: a nil result means
// another process holds it, and the caller defers its deletes. A guard older than
// pruneGuardStaleAge is reaped by ID first. The dind image must be present.
func (p *Provider) acquirePruneGuard(ctx context.Context) *pruneGuard {
	if id, ok := p.createPruneGuard(ctx); ok {
		return &pruneGuard{id: id}
	}
	if !p.reapStalePruneGuard(ctx) {
		return nil
	}
	if id, ok := p.createPruneGuard(ctx); ok {
		return &pruneGuard{id: id}
	}
	return nil
}

// release removes the guard by ID, so a slow holder can never remove a successor's.
func (g *pruneGuard) release(ctx context.Context, p *Provider) {
	if !g.held() {
		return
	}
	if err := p.topo.RemoveSlotContainer(ctx, g.id); err != nil {
		slog.WarnContext(ctx, "DinD slot: failed to release the burst guard; it is reaped once stale",
			"container_name", spec.DindSlotPruneClaimName, "error", err)
	}
	g.id = ""
}

// createPruneGuard creates the guard. ok=false on a 409 or any other error.
func (p *Provider) createPruneGuard(ctx context.Context) (string, bool) {
	cfg, hostCfg := spec.BuildStampContainer(p.cfg.DindImage, p.ownedHelperLabels(spec.RoleDindSlotPrune))
	created, err := p.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, spec.DindSlotPruneClaimName)
	if err != nil {
		if !cerrdefs.IsConflict(err) {
			slog.WarnContext(ctx, "DinD slot: failed to create the burst guard; deferring deletes",
				"container_name", spec.DindSlotPruneClaimName, "error", err)
		}
		return "", false
	}
	return created.ID, true
}

// reapStalePruneGuard removes the existing guard when it is a guard, of any
// controller, older than pruneGuardStaleAge, and reports whether it did. A container
// of that name that is not a guard is left alone.
func (p *Provider) reapStalePruneGuard(ctx context.Context) bool {
	existing, err := p.cli.ContainerInspect(ctx, spec.DindSlotPruneClaimName)
	if err != nil || existing.ContainerJSONBase == nil || existing.Config == nil {
		return false
	}
	labels := existing.Config.Labels
	if labels[spec.LabelManaged] != "true" || labels[spec.LabelRole] != spec.RoleDindSlotPrune {
		return false
	}
	age, known := helperAge(time.Now(), labels[spec.LabelCreatedAt])
	if known && age < pruneGuardStaleAge {
		return false
	}
	// With its anonymous volume, which the dind image's VOLUME gave it.
	if err := p.cli.ContainerRemove(ctx, existing.ID, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return false
	}
	slog.InfoContext(ctx, "DinD slot: reaped a stale burst guard left by a dead holder",
		"container_name", spec.DindSlotPruneClaimName, "age", age.String(), "age_known", known)
	return true
}
