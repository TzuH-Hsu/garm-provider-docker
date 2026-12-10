package provider

import (
	"context"
	"log/slog"
	"maps"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// pruneGuardStaleAge is the age at which any provider reaps the burst guard as left
// behind by a dead owner. A holder keeps it for at most a scrub, a wipe and one
// low-free-space wipe of an idle slot, each bounded by scrub_timeout_seconds (at most
// 10 minutes) plus the provider's wait slack. A guard with a guard-deadline label (a
// host GC round's) is reaped once that deadline has passed instead.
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
// another process holds it, and the caller defers its deletes. A guard left by a dead
// holder is reaped by ID first. The dind image must be present.
func (p *Provider) acquirePruneGuard(ctx context.Context) *pruneGuard {
	g, _ := p.acquirePruneGuardFrom(ctx, p.cfg.DindImage, nil)
	return g
}

// acquireRoundGuard claims the guard for a host GC round, from the runner image and
// labelled with deadline, the daemon time after which the round has certainly exited
// (ADR-007, Burst guard). recovered reports that a guard left by a dead holder was
// reaped first.
func (p *Provider) acquireRoundGuard(ctx context.Context, image string, deadline time.Time) (g *pruneGuard, recovered bool) {
	return p.acquirePruneGuardFrom(ctx, image, map[string]string{hostgc.LabelGuardDeadline: hostgc.FormatTime(deadline)})
}

func (p *Provider) acquirePruneGuardFrom(ctx context.Context, image string, extra map[string]string) (*pruneGuard, bool) {
	if id, ok := p.createPruneGuard(ctx, image, extra); ok {
		return &pruneGuard{id: id}, false
	}
	if !p.reapStalePruneGuard(ctx) {
		return nil, false
	}
	if id, ok := p.createPruneGuard(ctx, image, extra); ok {
		return &pruneGuard{id: id}, true
	}
	return nil, true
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

// createPruneGuard creates the guard from image with extra labels. ok=false on a 409
// or any other error.
func (p *Provider) createPruneGuard(ctx context.Context, image string, extra map[string]string) (string, bool) {
	labels := p.ownedHelperLabels(spec.RoleDindSlotPrune)
	maps.Copy(labels, extra)
	cfg, hostCfg := spec.BuildStampContainer(image, labels)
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
// controller, left by a dead holder, and reports whether it did. A container of that
// name that is not a guard is left alone.
func (p *Provider) reapStalePruneGuard(ctx context.Context) bool {
	existing, err := p.cli.ContainerInspect(ctx, spec.DindSlotPruneClaimName)
	if err != nil || existing.ContainerJSONBase == nil || existing.Config == nil {
		return false
	}
	labels := existing.Config.Labels
	if labels[spec.LabelManaged] != "true" || labels[spec.LabelRole] != spec.RoleDindSlotPrune {
		return false
	}
	if _, hasInst := labels[spec.LabelInstanceName]; hasInst {
		return false
	}
	stale, detail := p.pruneGuardStale(ctx, labels)
	if !stale {
		return false
	}
	// With its anonymous volume, which the dind image's VOLUME gave it.
	if err := p.cli.ContainerRemove(ctx, existing.ID, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return false
	}
	slog.InfoContext(ctx, "DinD slot: reaped a stale burst guard left by a dead holder",
		append([]any{"container_name", spec.DindSlotPruneClaimName}, detail...)...)
	return true
}

// pruneGuardStale decides whether a guard's holder has certainly exited. A guard with
// a guard-deadline label is stale once the daemon's time has passed it; the daemon's
// clock is used, never this process's, and a failed read keeps the guard. A guard
// without the label, or with one that does not parse, keeps pruneGuardStaleAge by its
// created-at label.
func (p *Provider) pruneGuardStale(ctx context.Context, labels map[string]string) (bool, []any) {
	if deadline, ok := hostgc.ParseTime(labels[hostgc.LabelGuardDeadline]); ok {
		raw := labels[hostgc.LabelGuardDeadline]
		now, err := p.daemonNow(ctx)
		if err != nil || !now.After(deadline) {
			return false, nil
		}
		return true, []any{"guard_deadline", raw, "daemon_time", hostgc.FormatTime(now)}
	}
	age, known := helperAge(time.Now(), labels[spec.LabelCreatedAt])
	if known && age < pruneGuardStaleAge {
		return false, nil
	}
	return true, []any{"age", age.String(), "age_known", known}
}
