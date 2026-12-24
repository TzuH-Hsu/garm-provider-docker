package provider

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/network"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// The allocation side of host GC's volume wipes (ADR-007, Volume wipes). Both sides
// create first and check second: a wipe creates its tombstone, then its helper, then
// looks for other users of the volume; an allocation pins the volume with its own
// create, then looks for the tombstone. Whichever comes second sees the other. These
// checks run in every mode, since another controller on the host may act on a volume
// this one mounts.

// reclaimTombstone returns the reclaim tombstone of volume, the resolved name the
// caller pinned, or nil when there is none. A container that only has the tombstone's
// name is logged and ignored, as a name alone proves nothing. Any inspect error other
// than NotFound is returned, and the caller fails closed.
func (p *Provider) reclaimTombstone(ctx context.Context, volume string) (*container.InspectResponse, error) {
	name := hostgc.TombstoneName(volume)
	c, err := p.cli.ContainerInspect(ctx, name)
	if err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("could not check cache volume %q for a reclaim tombstone (%s): %w", volume, name, err)
	}
	var labels map[string]string
	if c.Config != nil {
		labels = c.Config.Labels
	}
	if !hostgc.IsTombstone(labels) {
		slog.WarnContext(ctx, "a container holds a reclaim tombstone's name but is not one; ignoring it",
			"resource", "container", "container_name", name, "container_id", c.ID, "volume", volume)
		return nil, nil
	}
	return &c, nil
}

// tombstoneError is the error of an allocation that fails closed on a tombstone. It
// names the volume and the tombstone's age, and GARM logs it.
func tombstoneError(volume string, t *container.InspectResponse, why string) error {
	created := ""
	age := "unknown"
	if t.ContainerJSONBase != nil {
		created = t.Created
		if ts, ok := hostgc.ParseTime(t.Created); ok {
			age = time.Since(ts).Round(time.Second).String()
		}
	}
	return fmt.Errorf("cache volume %q is being reclaimed by host GC (tombstone %s created %s, about %s ago): %s; failing this create closed so GARM retries with a fresh lookup",
		volume, hostgc.TombstoneName(volume), created, age, why)
}

// checkMountedTombstone is the check for a volume a runner, or a diagnostic prune
// helper, has pinned. A tombstone fails it closed, except on an externals volume
// whose seed step, in this allocation, printed that tombstone's ID: the seed ran
// entirely after that wipe, so the volume it saw is the reseeded one. An expired
// tombstone (tombstoneExpired) no longer blocks and is removed.
func (p *Provider) checkMountedTombstone(ctx context.Context, volume string, kind spec.CacheKind, seedWipeID string) error {
	t, err := p.reclaimTombstone(ctx, volume)
	if err != nil || t == nil {
		return err
	}
	if kind == spec.CacheKindExternals && seedWipeID != "" && seedWipeID == t.ID {
		return nil
	}
	expired, err := p.tombstoneExpired(ctx, volume, t)
	if err != nil {
		return err
	}
	if expired {
		p.dropExpiredTombstone(ctx, volume, t)
		return nil
	}
	return tombstoneError(volume, t, "a wipe of it is in progress or recent")
}

// tombstoneExpired reports whether tombstone t of volume protects nothing any more:
// it is at least timing.TombstoneHold old by the daemon's clock, the longest any wipe
// holds one, and no wipe helper of volume exists. Rounds release tombstones sooner;
// this bound keeps one that no round releases (rounds stopped, or mode = "off") from
// failing creates of its volume forever. Holding for the full hold whatever the kind
// never removes the tombstone of a wipe still in progress, as a round's deadline is
// far shorter. A read error is returned, and the caller fails closed.
func (p *Provider) tombstoneExpired(ctx context.Context, volume string, t *container.InspectResponse) (bool, error) {
	var created time.Time
	ok := false
	if t.ContainerJSONBase != nil {
		created, ok = hostgc.ParseTime(t.Created)
	}
	if !ok {
		return false, nil
	}
	now, err := p.daemonNow(ctx)
	if err != nil {
		return false, fmt.Errorf("could not age the reclaim tombstone of cache volume %q: %w", volume, err)
	}
	if now.Sub(created) < timing.TombstoneHold {
		return false, nil
	}
	helper := hostgc.WipeHelperName(volume)
	if _, err := p.cli.ContainerInspect(ctx, helper); err != nil {
		if cerrdefs.IsNotFound(err) {
			return true, nil
		}
		return false, fmt.Errorf("could not check cache volume %q for a running wipe (%s): %w", volume, helper, err)
	}
	return false, nil
}

// dropExpiredTombstone logs an expired tombstone this allocation passes and removes
// it, best effort and by ID, so later creates of its volume skip the check. A failed
// removal is only logged: the tombstone stays expired.
func (p *Provider) dropExpiredTombstone(ctx context.Context, volume string, t *container.InspectResponse) {
	slog.WarnContext(ctx, "expired reclaim tombstone ignored; no round released it",
		"resource", "container", "container_name", hostgc.TombstoneName(volume), "container_id", t.ID,
		"volume", volume, "created", t.Created, "hold", timing.TombstoneHold)
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := p.cli.ContainerRemove(rmCtx, t.ID, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		slog.WarnContext(ctx, "could not remove an expired reclaim tombstone; it no longer blocks creates",
			"container_id", t.ID, "volume", volume, "error", err)
	}
}

// checkSeedTombstone is the check of the externals seed helper, which runs before the
// seed script. A tombstone blocks the seed only while its wipe helper exists: the seed
// and the wipe take the same flock, and the runner's check decides the rest.
func (p *Provider) checkSeedTombstone(ctx context.Context, volume string) error {
	t, err := p.reclaimTombstone(ctx, volume)
	if err != nil || t == nil {
		return err
	}
	helper := hostgc.WipeHelperName(volume)
	if _, err := p.cli.ContainerInspect(ctx, helper); err != nil {
		if cerrdefs.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("could not check cache volume %q for a running wipe (%s): %w", volume, helper, err)
	}
	return tombstoneError(volume, t, "its wipe helper "+helper+" still exists")
}

// checkCreateWindow enforces the window every wipe hold is derived from: the post-pin
// check, which runs after the runner's create pinned its caches and after their
// tombstone checks, must complete within timing.InflightCreateGrace of the attempt's
// claim network, the first resource of the allocation and older than any of its cache
// lookups. It compares the daemon's current time, read after those checks, with the
// network's Created, so a delay anywhere up to here (a slow create response, a stalled
// revalidation) counts, not only one before the runner's Created. A slower create, or
// a time that cannot be read, fails closed, and GARM retries with a fresh lookup
// (ADR-007, One constant sets the windows).
//
// This bound is what keeps tombstoneExpired safe. A wipe ends within
// timing.WipeDeadline of its helper's start, which follows its tombstone's creation by
// a few daemon calls. An allocation whose lookups began before the wipe ended passes
// this check only if its tombstone checks ran within InflightCreateGrace of that, so
// within grace + wipe deadline (plus those calls) of the tombstone's creation. That is
// inside timing.TombstoneHold (grace + wipe deadline + 5 minutes), so the tombstone
// was not yet expired and blocked it, unless the seed proved the volume reseeded. Only
// an allocation that looked the volume up after the wipe ended, and so saw its result,
// can meet an expired tombstone.
func (p *Provider) checkCreateWindow(ctx context.Context, nonce string) error {
	netCreated, err := p.claimNetworkCreated(ctx, nonce)
	if err != nil {
		return err
	}
	now, err := p.daemonNow(ctx)
	if err != nil {
		return fmt.Errorf("could not read the daemon's time for the post-pin window check: %w", err)
	}
	if took := now.Sub(netCreated); took > timing.InflightCreateGrace {
		return fmt.Errorf("this create took %s from its claim network to its created runner, more than the in-flight create deadline of %s, so its allocation or a cache it looked up may have been reclaimed meanwhile; failing closed so GARM retries (check the pool's runner_bootstrap_timeout, which must be at most %s, and slow image pulls)",
			took.Round(time.Second), timing.InflightCreateGrace, timing.InflightCreateGrace)
	}
	return nil
}

// claimNetworkCreated returns the daemon's Created of this attempt's claim network,
// found by its nonce.
func (p *Provider) claimNetworkCreated(ctx context.Context, nonce string) (time.Time, error) {
	f := filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelControllerID+"="+p.controllerID),
		filters.Arg("label", spec.LabelResource+"="+spec.ResourceJobNetwork),
		filters.Arg("label", spec.LabelCreateNonce+"="+nonce),
	)
	nets, err := p.cli.NetworkList(ctx, network.ListOptions{Filters: f})
	if err != nil {
		return time.Time{}, fmt.Errorf("could not read the claim network's creation time for the post-pin window check: %w", err)
	}
	if len(nets) != 1 || nets[0].Created.IsZero() {
		return time.Time{}, fmt.Errorf("found %d claim networks with this attempt's nonce for the post-pin window check, want 1 with a creation time; with 0, a delete or an orphan sweep removed the allocation while it was being created", len(nets))
	}
	return nets[0].Created, nil
}
