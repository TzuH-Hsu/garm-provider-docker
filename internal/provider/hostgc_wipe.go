package provider

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// wipeResult is how one wipe ended. moved is false only when nothing in the volume
// can have changed: a failed check before the helper started, or the script's exit 3.
type wipeResult struct {
	wiped bool
	moved bool
	skip  string
}

// wipeVolume empties one eligible volume under a tombstone claim (ADR-007, Volume
// wipes): create the tombstone, create the helper (which pins the volume), revalidate
// the volume and its users, run the helper, then release or hold the tombstone. On
// success it records the volume as reclaimed.
func (r *hostGCRound) wipeVolume(ctx context.Context, d hostgc.VolumeDecision) {
	a := r.plan
	v := d.Volume
	kind := spec.CacheKind(v.Labels[spec.LabelCacheKind])
	if !hostgc.Reclaimable(v.Labels, r.p.controllerID) {
		a.skip(skipRevalidate, 1)
		return
	}
	tombID, won, err := r.createTombstone(ctx, v, kind)
	switch {
	case err != nil:
		slog.WarnContext(ctx, "host GC round: could not claim a volume for its wipe (continuing)", "volume", v.Name, "error", err)
		a.skip(skipFailed, 1)
		return
	case !won:
		a.skip(skipTombstoned, 1)
		return
	}
	res := r.runWipe(ctx, v, kind, tombID)
	r.settleTombstone(ctx, v.Name, kind, tombID, res)
	if res.skip != "" {
		a.skip(res.skip, 1)
	}
	if !res.wiped {
		return
	}
	a.wiped++
	slog.InfoContext(ctx, "host GC round: wiped a superseded cache volume; its empty shell stays", "volume", v.Name, "kind", kind)
	rec := hostgc.Record{Kind: hostgc.KindVolumeReclaimed, ControllerID: r.p.controllerID, TargetVolume: v.Name, TargetCreated: v.CreatedAt}
	if err := r.p.writeRecord(ctx, rec, r.o.window); err != nil {
		slog.WarnContext(ctx, "host GC round: could not record a wiped volume; the next round wipes its shell again (continuing)", "volume", v.Name, "error", err)
	}
}

// createTombstone creates the wipe's claim. won is false when its name is taken:
// another wipe of the volume holds it.
func (r *hostGCRound) createTombstone(ctx context.Context, v hostgc.CacheVolume, kind spec.CacheKind) (string, bool, error) {
	labels := hostgc.TombstoneLabels(r.p.controllerID, v.Name, v.CreatedAt, kind)
	cfg, hostCfg := spec.BuildStampContainer(r.o.image, labels)
	created, err := r.p.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, hostgc.TombstoneName(v.Name))
	if err != nil {
		if cerrdefs.IsConflict(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return created.ID, true, nil
}

// runWipe creates the wipe helper, checks that the volume is the listed one and that
// nothing but the helper references it, then runs the helper to completion. The
// helper is removed before it returns.
func (r *hostGCRound) runWipe(ctx context.Context, v hostgc.CacheVolume, kind spec.CacheKind, tombID string) wipeResult {
	labels := r.p.helperLabels()
	labels[hostgc.LabelTargetVolume] = v.Name
	cfg, hostCfg, err := spec.BuildVolumeWipeContainer(spec.VolumeWipeContainerSpec{
		Image: r.o.image, VolumeName: v.Name, Kind: kind, TombstoneID: tombID,
		Labels: labels, Timeout: timing.WipeHelperTimeout,
	})
	if err != nil {
		slog.WarnContext(ctx, "host GC round: cannot build the wipe helper", "volume", v.Name, "error", err)
		return wipeResult{skip: skipFailed}
	}
	name := hostgc.WipeHelperName(v.Name)
	created, err := r.p.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, name)
	if err != nil {
		if cerrdefs.IsConflict(err) {
			// A helper of an earlier wipe may still run, so the tombstone is held.
			return wipeResult{moved: true, skip: skipHelperExist}
		}
		r.removeLeakedWipeHelper(ctx, name)
		slog.WarnContext(ctx, "host GC round: could not create the wipe helper (continuing)", "volume", v.Name, "error", err)
		return wipeResult{skip: skipFailed}
	}
	defer r.removeWipeHelper(ctx, created.ID, name)
	if skip := r.checkWipeTarget(ctx, v, created.ID); skip != "" {
		return wipeResult{skip: skip}
	}
	return r.startAndWaitWipe(ctx, v.Name, created.ID)
}

// checkWipeTarget revalidates a pinned volume: the same labels and CreatedAt as the
// round listed, and no container but the helper referencing it. It returns the skip
// reason, or "".
func (r *hostGCRound) checkWipeTarget(ctx context.Context, v hostgc.CacheVolume, helperID string) string {
	got, err := r.p.cli.VolumeInspect(ctx, v.Name)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not re-inspect a volume before its wipe; not wiping it", "volume", v.Name, "error", err)
		return skipRevalidate
	}
	if got.CreatedAt != v.CreatedAt || !maps.Equal(got.Labels, v.Labels) {
		slog.WarnContext(ctx, "host GC round: a volume changed since the listing; not wiping it", "volume", v.Name)
		return skipRevalidate
	}
	f := filters.NewArgs(filters.Arg("volume", v.Name))
	users, err := r.p.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not list a volume's users before its wipe; not wiping it", "volume", v.Name, "error", err)
		return skipFailed
	}
	for _, c := range users {
		if c.ID != helperID {
			slog.DebugContext(ctx, "host GC round: a container uses a superseded volume; not wiping it this round", "volume", v.Name, "container_id", c.ID)
			return skipReferenced
		}
	}
	return ""
}

// startAndWaitWipe starts the helper and waits up to timing.WipeDeadline. Exit 0 is a
// wipe, exit 3 an abort before anything moved; anything else may have moved entries.
func (r *hostGCRound) startAndWaitWipe(ctx context.Context, volume, id string) wipeResult {
	runCtx, cancel := context.WithTimeout(ctx, timing.WipeDeadline)
	defer cancel()
	if err := r.p.cli.ContainerStart(runCtx, id, container.StartOptions{}); err != nil {
		slog.WarnContext(ctx, "host GC round: could not start the wipe helper", "volume", volume, "error", err)
		return wipeResult{moved: true, skip: skipFailed}
	}
	statusCh, errCh := r.p.cli.ContainerWait(runCtx, id, container.WaitConditionNotRunning)
	select {
	case resp := <-statusCh:
		switch {
		case resp.Error == nil && resp.StatusCode == 0:
			return wipeResult{wiped: true, moved: true}
		case resp.Error == nil && resp.StatusCode == spec.WipeExitAborted:
			return wipeResult{skip: skipLockBusy}
		default:
			slog.WarnContext(ctx, "host GC round: the wipe helper failed; the volume keeps whole entries and a trash directory the next wipe removes",
				"volume", volume, "exit_code", resp.StatusCode)
			return wipeResult{moved: true, skip: skipFailed}
		}
	case err := <-errCh:
		slog.WarnContext(ctx, "host GC round: could not wait for the wipe helper", "volume", volume, "error", err)
	case <-runCtx.Done():
		slog.WarnContext(ctx, "host GC round: the wipe helper ran past its deadline", "volume", volume)
	}
	return wipeResult{moved: true, skip: skipFailed}
}

// removeWipeHelper force-removes the helper by ID under a detached context.
func (r *hostGCRound) removeWipeHelper(ctx context.Context, id, name string) {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := r.p.cli.ContainerRemove(rmCtx, id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		slog.WarnContext(rmCtx, "host GC round: could not remove the wipe helper; the leaked-helper reaper removes it later", "container_name", name, "error", err)
	}
}

// removeLeakedWipeHelper removes a helper an ambiguous create may have left, by ID
// and only when it is this controller's cache helper. It never started.
func (r *hostGCRound) removeLeakedWipeHelper(ctx context.Context, name string) {
	c, err := r.p.cli.ContainerInspect(ctx, name)
	if err != nil || c.ContainerJSONBase == nil || c.Config == nil {
		return
	}
	l := c.Config.Labels
	if l[spec.LabelManaged] == "true" && l[spec.LabelRole] == spec.RoleCacheHelper && l[spec.LabelControllerID] == r.p.controllerID {
		r.removeWipeHelper(ctx, c.ID, name)
	}
}

// settleTombstone releases the wipe's tombstone, or holds it (ADR-007, The tombstone
// lives only as long as it protects something): released at once when nothing moved;
// for a toolcache or pnpm volume once the helper is gone; an externals volume's is
// held for timing.TombstoneHold and released by a later round.
func (r *hostGCRound) settleTombstone(ctx context.Context, volume string, kind spec.CacheKind, tombID string, res wipeResult) {
	a := r.plan
	release := !res.moved
	if res.moved && hostgc.ReleasesAtOnce(kind) {
		release = !r.wipeHelperExists(ctx, volume)
	}
	if release && r.releaseTombstone(ctx, tombID, volume) {
		a.tombstonesReleased++
		return
	}
	a.tombstonesHeld++
}

// wipeHelperExists reports whether volume's wipe helper may still exist. Any answer
// but NotFound counts as yes, so a tombstone is never released early.
func (r *hostGCRound) wipeHelperExists(ctx context.Context, volume string) bool {
	_, err := r.p.cli.ContainerInspect(ctx, hostgc.WipeHelperName(volume))
	return err == nil || !cerrdefs.IsNotFound(err)
}

// releaseTombstone removes a tombstone by ID, after checking that the container is
// still a tombstone for volume. It reports whether the tombstone is gone.
func (r *hostGCRound) releaseTombstone(ctx context.Context, id, volume string) bool {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	c, err := r.p.cli.ContainerInspect(rmCtx, id)
	if cerrdefs.IsNotFound(err) {
		return true
	}
	if err != nil || c.Config == nil || !hostgc.IsTombstone(c.Config.Labels) || c.Config.Labels[hostgc.LabelTargetVolume] != volume {
		slog.WarnContext(rmCtx, "host GC round: not releasing a tombstone that could not be confirmed", "container_id", id, "volume", volume, "error", err)
		return false
	}
	if err := r.p.cli.ContainerRemove(rmCtx, id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		slog.WarnContext(rmCtx, "host GC round: could not release a tombstone; a later round retries", "container_id", id, "volume", volume, "error", err)
		return false
	}
	return true
}

// releaseOldTombstones releases this controller's tombstones left by earlier rounds
// once they protect nothing: a toolcache or pnpm tombstone once no wipe helper of its
// volume exists, an externals one after timing.TombstoneHold. It runs under the burst
// guard, so no wipe on this host runs meanwhile.
func (r *hostGCRound) releaseOldTombstones(ctx context.Context, list []container.Summary) {
	a := r.plan
	now := r.o.now.Add(time.Since(r.start))
	for _, c := range list {
		volume := c.Labels[hostgc.LabelTargetVolume]
		kind := spec.CacheKind(c.Labels[hostgc.LabelReclaimKind])
		if volume != "" && hostgc.TombstoneReleasable(kind, time.Unix(c.Created, 0), now, r.wipeHelperExists(ctx, volume)) &&
			r.releaseTombstone(ctx, c.ID, volume) {
			a.tombstonesReleased++
			continue
		}
		a.tombstonesHeld++
	}
}

// listTombstones lists this controller's tombstones.
func (r *hostGCRound) listTombstones(ctx context.Context) ([]container.Summary, error) {
	list, err := r.p.listOwned(ctx, hostgc.RoleReclaimTombstone, r.p.controllerID)
	if err != nil {
		return nil, fmt.Errorf("listing reclaim tombstones: %w", err)
	}
	return list, nil
}
