package provider

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// hostGCListings is what a round read in step 1. failed names every read that did not
// succeed; a round with any acts on nothing and writes no event record (ADR-007,
// Records: act only on what was read).
type hostGCListings struct {
	active      []string
	cacheVols   []*volume.Volume
	protections []hostgc.ListedProtection
	records     []hostgc.Record
	images      []hostgc.Image
	failed      []string
}

// observe runs steps 1 and 2: the listings, the leaked-helper reaper, the log-only
// reports, the protection merge, and the volume and image decisions with their record
// writes.
func (r *hostGCRound) observe(ctx context.Context) {
	r.p.reapLeakedHelpers(ctx)
	stale, cruft := r.p.logCacheReports(ctx)
	r.sum.Set("stale_caches", stale)
	r.sum.Set("cruft", cruft)

	l := r.list(ctx)
	if len(l.failed) == 0 {
		r.sum.Set("reads", "ok")
	} else {
		r.sum.Set("reads", strings.Join(l.failed, ","))
	}
	r.reportInactive(ctx, l)
	set := r.mergeProtection(ctx, l)
	if len(l.failed) > 0 {
		r.plan.noteSkipped(reclaimReadFailed)
	} else if block := imageRemovalBlock(set); block != "" {
		r.plan.noteSkipped("skipped:" + block)
	}
	noRotation := r.decideVolumes(ctx, l, set)
	r.warnDepBacklog(ctx, l, set, noRotation)
	r.decideImages(ctx, l, set)
	r.sum.Set("records", len(l.records))
	if len(l.records) > 0 {
		r.logArgs = append(r.logArgs, "records_drop_command",
			fmt.Sprintf("docker volume prune -a --filter label=%s=%s --filter label=%s=%s",
				spec.LabelResource, hostgc.ResourceRecord, spec.LabelControllerID, r.p.controllerID))
	}
}

// list runs the round's reads. Each failure is logged and named in failed.
func (r *hostGCRound) list(ctx context.Context) hostGCListings {
	var l hostGCListings
	read := func(what string, fn func() error) {
		if err := fn(); err != nil {
			l.failed = append(l.failed, what)
			slog.WarnContext(ctx, "host GC round: a read failed; the round acts on nothing it decides this time", "read", what, "error", err)
		}
	}
	read("containers", func() (err error) { l.active, err = r.activeControllers(ctx); return })
	read("cache_volumes", func() (err error) { l.cacheVols, err = r.listCacheVolumes(ctx); return })
	read("protection", func() (err error) { l.protections, err = r.listProtections(ctx); return })
	read("records", func() (err error) { l.records, err = r.p.listRecords(ctx); return })
	read("images", func() (err error) { l.images, err = r.listImages(ctx); return })
	return l
}

// activeControllers returns the controllers with a managed container created in the
// last hostgc.LiveAge, by the daemon's Created (ADR-007, Protection records).
func (r *hostGCRound) activeControllers(ctx context.Context) ([]string, error) {
	f := filters.NewArgs(filters.Arg("label", spec.LabelManaged+"=true"))
	list, err := r.p.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("listing managed containers: %w", err)
	}
	active := map[string]bool{}
	for _, c := range list {
		id := c.Labels[spec.LabelControllerID]
		if id != "" && r.o.now.Sub(time.Unix(c.Created, 0)) < hostgc.LiveAge {
			active[id] = true
		}
	}
	return slices.Sorted(maps.Keys(active)), nil
}

// listCacheVolumes lists the managed cache volumes of every controller.
func (r *hostGCRound) listCacheVolumes(ctx context.Context) ([]*volume.Volume, error) {
	f := filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelCache+"=true"),
	)
	resp, err := r.p.cli.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("listing cache volumes: %w", err)
	}
	return slices.DeleteFunc(resp.Volumes, func(v *volume.Volume) bool { return v == nil }), nil
}

// listProtections lists every controller's protection records. One whose payload does
// not parse is kept with Err set, and counts as incomplete.
func (r *hostGCRound) listProtections(ctx context.Context) ([]hostgc.ListedProtection, error) {
	list, err := r.p.listOwned(ctx, hostgc.RoleProtection, "")
	if err != nil {
		return nil, err
	}
	out := make([]hostgc.ListedProtection, 0, len(list))
	for _, c := range list {
		prot, perr := hostgc.ParseProtection(c.Labels)
		out = append(out, hostgc.ListedProtection{
			ID: c.ID, ControllerID: c.Labels[spec.LabelControllerID], ConfigKey: c.Labels[hostgc.LabelConfigKey],
			Created: time.Unix(c.Created, 0), Protection: prot, Err: perr,
		})
	}
	return out, nil
}

// listImages lists the local images.
func (r *hostGCRound) listImages(ctx context.Context) ([]hostgc.Image, error) {
	list, err := r.p.cli.ImageList(ctx, image.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing images: %w", err)
	}
	out := make([]hostgc.Image, 0, len(list))
	for _, img := range list {
		out = append(out, hostgc.Image{ID: img.ID, RepoDigests: img.RepoDigests, RepoTags: img.RepoTags, Created: time.Unix(img.Created, 0)})
	}
	return out, nil
}

// reportInactive logs the cache volumes of controllers that are not active, with the
// command that removes them. It removes nothing.
func (r *hostGCRound) reportInactive(ctx context.Context, l hostGCListings) {
	if slices.Contains(l.failed, "containers") {
		return
	}
	byCtrl := map[string]int{}
	total := 0
	for _, v := range l.cacheVols {
		id := v.Labels[spec.LabelControllerID]
		if id == "" || id == r.p.controllerID || slices.Contains(l.active, id) {
			continue
		}
		byCtrl[id]++
		total++
	}
	r.sum.Set("inactive_controller", total)
	if total == 0 {
		return
	}
	r.notice(hostgc.NoticeInactiveCtrl)
	parts := make([]string, 0, len(byCtrl))
	for _, id := range slices.Sorted(maps.Keys(byCtrl)) {
		parts = append(parts, fmt.Sprintf("%s (%d)", id, byCtrl[id]))
	}
	slog.InfoContext(ctx, "host GC round: cache volumes of controllers with no managed container in the last 24 hours; NOT deleted",
		"count", total, "controllers", strings.Join(parts, ", "),
		"purge_command", fmt.Sprintf("docker volume prune -a --filter label=%s=true --filter label=%s=<controller-id>", spec.LabelCache, spec.LabelControllerID))
}

// mergeProtection merges the protection records and removes the orphans: records no
// longer live, of any controller, by ID (ADR-007, Protection records).
func (r *hostGCRound) mergeProtection(ctx context.Context, l hostGCListings) hostgc.ProtectionSet {
	set := hostgc.MergeProtection(l.protections, l.active, r.o.now)
	if slices.Contains(l.failed, "protection") || slices.Contains(l.failed, "containers") {
		set.Status = "unknown"
	}
	r.sum.Set("active_controllers", len(l.active))
	r.sum.Set("provider_entries", set.Entries)
	r.sum.Set("protection", set.Status)
	for _, rec := range l.protections {
		if lineages := rec.Protection.UnknownOS(); rec.Live(r.o.now) && len(lineages) > 0 {
			slog.InfoContext(ctx, "host GC round: a provider entry has runner images of unknown OS; the toolcache, pnpm and dependency cache volumes of every OS that its config selects stay until the images are pulled once or leave its config",
				"controller", rec.ControllerID, "config_key", rec.ConfigKey, "images", lineages)
		}
	}

	orphans := hostgc.OrphanProtections(l.protections, r.o.now)
	ids := make([]container.Summary, 0, len(orphans))
	for _, o := range orphans {
		ids = append(ids, container.Summary{ID: o.ID, Names: []string{o.ID}})
	}
	removed, err := r.p.removeByID(ctx, ids)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not remove an orphaned protection record (continuing)", "error", err)
	}
	r.sum.Set("orphans_removed", removed)
	return set
}

// ownCacheVolumes returns this controller's toolcache, pnpm, externals and deps
// volumes.
func (r *hostGCRound) ownCacheVolumes(l hostGCListings) []hostgc.CacheVolume {
	var out []hostgc.CacheVolume
	for _, v := range l.cacheVols {
		if hostgc.Reclaimable(v.Labels, r.p.controllerID) {
			out = append(out, hostgc.CacheVolume{Name: v.Name, Labels: v.Labels, CreatedAt: v.CreatedAt})
		}
	}
	return out
}

// decideVolumes computes the volume decisions and writes their transition records,
// only when every read succeeded and the protection set is safe. Log mode wipes
// nothing and only counts the eligible volumes; act mode queues them for the guarded
// step (ADR-007, Volume wipes). It returns how many eligible deps volumes without
// rotation stay unemptied this round, for warnDepBacklog.
func (r *hostGCRound) decideVolumes(ctx context.Context, l hostGCListings, set hostgc.ProtectionSet) int {
	if len(l.failed) > 0 || set.Status != hostgc.ProtectionOK {
		r.sum.Set("volumes", "log_only")
		slog.InfoContext(ctx, "host GC round: volumes are log-only this round; no volume record is written",
			"protection", set.Status, "failed_reads", strings.Join(l.failed, ","))
		return 0
	}
	events := hostgc.LatestVolumeEvents(l.records)
	ds := hostgc.EvaluateVolumes(r.ownCacheVolumes(l), set, events, r.o.now, r.p.cfg.HostGC.VolumeGrace())
	counts := map[hostgc.VolumeState]int{}
	written, noRotation := 0, 0
	for _, d := range ds {
		counts[d.State]++
		if d.State == hostgc.VolumeEligible && r.acting() {
			r.plan.vols = append(r.plan.vols, d)
		} else if d.State == hostgc.VolumeEligible && isDepsWithoutRotation(d.Volume.Labels) {
			noRotation++
		}
		if d.State != hostgc.VolumeProtected {
			slog.DebugContext(ctx, "host GC round: volume", "volume", d.Volume.Name, "state", d.State, "since", d.Since, "write", d.Write)
		}
		if d.Write == "" {
			continue
		}
		rec := hostgc.Record{Kind: d.Write, ControllerID: r.p.controllerID, TargetVolume: d.Volume.Name, TargetCreated: d.Volume.CreatedAt}
		if err := r.p.writeRecord(ctx, rec, r.o.window); err != nil {
			slog.WarnContext(ctx, "host GC round: could not write a volume record (continuing)", "error", err)
			continue
		}
		written++
	}
	r.sum.Set("volumes", "decided")
	r.sum.Set("superseded", counts[hostgc.VolumeInGrace]+counts[hostgc.VolumeEligible])
	r.sum.Set("in_grace", counts[hostgc.VolumeInGrace])
	r.sum.Set("eligible", counts[hostgc.VolumeEligible])
	r.sum.Set("shells", counts[hostgc.VolumeShell])
	r.sum.Set("volume_records_written", written)
	return noRotation
}

// decideImages computes the image decisions (ADR-007, Image removal). Log mode removes
// nothing; act mode queues the eligible images for the guarded step, unless the
// protection set leaves an image's identity in doubt. A first sighting of an evidenced image is recorded only when every read
// succeeded and the protection set is safe.
func (r *hostGCRound) decideImages(ctx context.Context, l hostGCListings, set hostgc.ProtectionSet) {
	if len(l.failed) > 0 {
		r.sum.Set("images", "log_only")
		return
	}
	h := r.p.cfg.HostGC
	rep := hostgc.EvaluateImages(hostgc.ImageInput{
		Images: l.images, Records: l.records, EvidenceIDs: r.evidenceIDs(l),
		Protected: set.ImageIDs, AllowUnpinned: set.AllowUnpinned[r.p.controllerID],
		Now: r.o.now, Grace: h.ImageGrace(), EvidencedGrace: h.EvidencedImageGrace(), Keep: h.KeepPreviousImages,
	})
	block := imageRemovalBlock(set)
	if rep.Blocked {
		block = "allow_unpinned"
	}
	var untouched []string
	for _, d := range rep.Decisions {
		if d.Eligible && block == "" && r.acting() {
			r.plan.images = append(r.plan.images, d)
		}
		slog.DebugContext(ctx, "host GC round: image", "image_id", d.Image.ID, "origin", d.Origin,
			"refs", strings.Join(d.Refs, ","), "protected", d.Protected, "retired", d.Retired, "kept", d.Kept, "eligible", d.Eligible)
		if d.Origin == hostgc.OriginUnknown && !d.Protected {
			untouched = append(untouched, strings.Join(d.Image.DigestRefs(), ","))
		}
		if d.WriteSeen && set.Status == hostgc.ProtectionOK {
			rec := hostgc.Record{Kind: hostgc.KindImageEvidencedSeen, ControllerID: r.p.controllerID, ImageID: d.Image.ID}
			if err := r.p.writeRecord(ctx, rec, r.o.window); err != nil {
				slog.WarnContext(ctx, "host GC round: could not write an image record (continuing)", "error", err)
			}
		}
	}
	r.sum.Set("images", "decided")
	r.sum.Set("images_recorded", rep.Recorded)
	r.sum.Set("images_evidenced", rep.Evidenced)
	r.sum.Set("images_retired", rep.Retired)
	r.sum.Set("images_kept", rep.Kept)
	r.sum.Set("images_eligible", rep.Eligible)
	r.sum.Set("images_untouched", rep.Untouched)
	if rep.Blocked || (block != "" && rep.Eligible > 0) {
		r.plan.imagesBlocked = block
	}
	if len(untouched) > 0 {
		r.notice(hostgc.NoticeUntouchedImages)
		slog.DebugContext(ctx, "host GC round: untagged digest-pulled images of unknown origin; never removed automatically",
			"images", strings.Join(untouched, " "), "remove_command", "docker image rm <reference>")
	}
}

// evidenceIDs returns the content IDs this controller's externals volumes carry,
// emptied shells included (ADR-007, Image removal).
func (r *hostGCRound) evidenceIDs(l hostGCListings) map[string]bool {
	out := map[string]bool{}
	for _, v := range l.cacheVols {
		if v.Labels[spec.LabelControllerID] != r.p.controllerID || spec.CacheKind(v.Labels[spec.LabelCacheKind]) != spec.CacheKindExternals {
			continue
		}
		if d := v.Labels[spec.LabelImageDigest]; d != "" {
			out["sha256:"+d] = true
		}
	}
	return out
}
