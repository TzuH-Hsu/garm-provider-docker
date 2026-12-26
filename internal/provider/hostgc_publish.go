package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// currentProtection returns this provider entry's protection record and its
// configured images by lineage (ADR-007, Protection records). An image that is not
// present locally contributes no identity. prev, this entry's last record, gives its OS
// key only when the reference is unchanged and pinned, so that it names the same image;
// otherwise the OS stays unknown. Any other inspect failure marks the record incomplete.
func (p *Provider) currentProtection(ctx context.Context, prev hostgc.Protection) (hostgc.Protection, map[string]hostgc.ProtectedImage) {
	prot := hostgc.Protection{
		Generation:          p.cfg.Cache.Generation,
		PnpmMajor:           p.cfg.Cache.PnpmMajor,
		AllowUnpinnedRunner: p.cfg.AllowUnpinnedRunnerImage,
		AllowUnpinnedDind:   p.cfg.AllowUnpinnedDindImage,
	}
	// One tuple per tier, per provider entry rather than per pool: the entry's current
	// deps volumes stay protected while its ceiling is on, whichever pools still opt in
	// (ADR-008, Rotation and reclaim).
	if dc := p.cfg.DepCache; dc.Enabled {
		prot.DepCache = []hostgc.DepCacheTuple{
			{Generation: dc.Generation, Tier: string(spec.CacheTierTrusted), RotateDays: dc.RotateDaysFor(false)},
			{Generation: dc.Generation, Tier: string(spec.CacheTierUntrusted), RotateDays: dc.RotateDaysFor(true)},
		}
	}
	byLineage := map[string]hostgc.ProtectedImage{}
	add := func(lineage, ref string, runner bool) {
		img, complete := p.inspectProtectedImage(ctx, lineage, ref, runner)
		if img.ImageID == "" && !p.cfg.AllowUnpinnedRunnerImage {
			img.OSKey = prev.OSKey(lineage, ref)
		}
		prot.Incomplete = prot.Incomplete || !complete
		prot.Images = append(prot.Images, img)
		byLineage[lineage] = img
	}
	add(hostgc.LineageRunnerImage, p.cfg.RunnerImage, true)
	for _, name := range slices.Sorted(maps.Keys(p.cfg.Flavors)) {
		if ref := p.cfg.Flavors[name].RunnerImage; ref != "" {
			add(hostgc.FlavorLineage(name), ref, true)
		}
	}
	if p.cfg.DindImage != "" {
		add(hostgc.LineageDindImage, p.cfg.DindImage, false)
	}
	return prot, byLineage
}

// inspectProtectedImage reads one configured image. complete is false when the
// inspect failed for a reason other than NotFound, or a runner image has no usable
// OS key.
func (p *Provider) inspectProtectedImage(ctx context.Context, lineage, ref string, runner bool) (hostgc.ProtectedImage, bool) {
	img := hostgc.ProtectedImage{Lineage: lineage, Ref: ref}
	insp, _, err := p.cli.ImageInspectWithRaw(ctx, ref)
	if err != nil {
		return img, cerrdefs.IsNotFound(err)
	}
	img.ImageID = insp.ID
	if !runner {
		return img, true
	}
	var labels map[string]string
	if insp.Config != nil {
		labels = insp.Config.Labels
	}
	key, err := spec.RunnerOSKey(labels, insp.ID)
	if err != nil {
		return img, false
	}
	img.OSKey = key
	return img, true
}

// publishProtection publishes this entry's protection record when the newest one is
// older than the round interval or its fingerprint differs, and then the entry's image
// records (ADR-007, Protection records; Records).
func (p *Provider) publishProtection(ctx context.Context, o hostGCObservation) error {
	key := hostgc.ConfigKey(p.configPath)
	list, err := p.listOwned(ctx, hostgc.RoleProtection, p.controllerID, hostgc.LabelConfigKey+"="+key)
	if err != nil {
		return err
	}
	newest := newestSummary(list)
	var prev hostgc.Protection
	if newest != nil {
		if prev, err = hostgc.ParseProtection(newest.Labels); err != nil {
			slog.DebugContext(ctx, "host GC: could not read this entry's last protection record (continuing)", "error", err)
		}
	}
	prot, current := p.currentProtection(ctx, prev)
	if newest != nil && newest.Labels[hostgc.LabelFingerprint] == prot.Fingerprint() && o.now.Sub(time.Unix(newest.Created, 0)) < hostgc.Interval {
		return nil
	}
	if err := p.createProtection(ctx, o, list, prot.Labels(p.controllerID, key)); err != nil {
		return err
	}
	return p.writeImageRecords(ctx, o, key, current)
}

// publishFromAnyImage publishes this entry's record from the first of its configured
// images that is present, for an entry whose top-level runner image is not: its pools
// may select only flavors. With none present it publishes nothing, since a container
// needs an image; the create that pulls one publishes then.
func (p *Provider) publishFromAnyImage(ctx context.Context, o hostGCObservation) error {
	refs := []string{p.cfg.RunnerImage}
	for _, name := range slices.Sorted(maps.Keys(p.cfg.Flavors)) {
		refs = append(refs, p.cfg.Flavors[name].RunnerImage)
	}
	refs = append(refs, p.cfg.DindImage)
	var errs []error
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		_, _, err := p.cli.ImageInspectWithRaw(ctx, ref)
		if err == nil {
			o.image = ref
			return p.publishProtection(ctx, o)
		}
		if !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("inspecting %s: %w", ref, err))
		}
	}
	return errors.Join(errs...)
}

// publishAfterPull publishes this entry's record again once a create has pulled an
// image, which until then contributed no identity. It never fails the create.
func (p *Provider) publishAfterPull(ctx context.Context) {
	if !p.hostGCRounds() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, hostGCObserveTimeout)
	defer cancel()
	now, err := p.daemonNow(ctx)
	if err == nil {
		err = p.publishFromAnyImage(ctx, hostGCObservation{now: now, window: hostgc.Window(now)})
	}
	if err != nil {
		slog.DebugContext(ctx, "host GC: could not publish this entry's protection record after a pull (continuing)", "error", err)
	}
}

// createProtection creates this window's record, then removes the entry's older ones
// by ID. When this window's record exists with another fingerprint (the config changed
// within the window), it is removed first; until the new one exists, a round sees the
// entry unpublished and stays log-only for volumes, the safe side.
func (p *Provider) createProtection(ctx context.Context, o hostGCObservation, list []container.Summary, labels map[string]string) error {
	key := labels[hostgc.LabelConfigKey]
	name := hostgc.ProtectionName(p.controllerID, key, o.window)
	won, err := p.createOwned(ctx, name, o.image, labels)
	if err != nil {
		return err
	}
	if !won {
		i := slices.IndexFunc(list, func(c container.Summary) bool { return summaryName(c) == name })
		if i < 0 || list[i].Labels[hostgc.LabelFingerprint] == labels[hostgc.LabelFingerprint] {
			return nil // a peer published the same record
		}
		if _, err := p.removeByID(ctx, list[i:i+1]); err != nil {
			return err
		}
		if won, err = p.createOwned(ctx, name, o.image, labels); err != nil || !won {
			return err
		}
	}
	return p.replaceOlder(ctx, list, name)
}

// writeImageRecords writes the image-current and lineage-removed records that bring
// configKey's history up to date with current. It writes nothing when the records
// cannot be read.
func (p *Provider) writeImageRecords(ctx context.Context, o hostGCObservation, configKey string, current map[string]hostgc.ProtectedImage) error {
	records, err := p.listRecords(ctx, hostgc.LabelConfigKey+"="+configKey)
	if err != nil {
		return err
	}
	for _, r := range hostgc.LineageChanges(p.controllerID, configKey, current, records) {
		if err := p.writeRecord(ctx, r, o.window); err != nil {
			return err
		}
	}
	return nil
}

// listRecords lists this controller's record volumes, narrowed by extra label filters.
// Any record that does not parse fails the read: the round acts only on what it read
// in full (ADR-007, Records).
func (p *Provider) listRecords(ctx context.Context, extra ...string) ([]hostgc.Record, error) {
	f := filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelResource+"="+hostgc.ResourceRecord),
		filters.Arg("label", spec.LabelControllerID+"="+p.controllerID),
	)
	for _, e := range extra {
		f.Add("label", e)
	}
	resp, err := p.cli.VolumeList(ctx, volume.ListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("listing record volumes: %w", err)
	}
	out := make([]hostgc.Record, 0, len(resp.Volumes))
	for _, v := range resp.Volumes {
		if v == nil || v.Labels[spec.LabelControllerID] != p.controllerID {
			continue
		}
		r, err := hostgc.ParseRecord(v.Name, v.Labels, v.CreatedAt)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// writeRecord creates one record volume. A create of an existing name returns the
// existing volume, so the first writer of a transition in a window wins.
func (p *Provider) writeRecord(ctx context.Context, r hostgc.Record, window int64) error {
	id, err := newCreateNonce()
	if err != nil {
		return fmt.Errorf("naming a record: %w", err)
	}
	name := r.VolumeName(window)
	if _, err := p.cli.VolumeCreate(ctx, volume.CreateOptions{Name: name, Labels: r.Labels(id)}); err != nil {
		return fmt.Errorf("writing record %s (%s): %w", name, r.Kind, err)
	}
	return nil
}
