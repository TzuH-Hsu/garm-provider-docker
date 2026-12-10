package provider

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// externalsSeedTimeout bounds the one-time seed copy of thousands of files, which can
// take minutes on a slow filesystem. On a warm volume the seed is a quick no-op.
const externalsSeedTimeout = 10 * time.Minute

// externalsSeedOutputLimit caps what is read back from the seed helper's stdout: one
// short line carrying the last wipe's ID.
const externalsSeedOutputLimit = 4 << 10

// externalsPlan is the externals volume an allocation mounts: its resolved name, the
// labels it was ensured with, and the ID of the last host GC wipe its seed step saw.
type externalsPlan struct {
	name   string
	labels map[string]string
	wipeID string
}

// planExternals ensures and seeds the externals volume for runnerImage's content ID.
// It blocks until seeding completes, so the runner never mounts a half-populated tree.
// runnerImage must be present locally. Every entity scope shares this volume: it
// carries no repository data, and the read-only mount and provider-only seeding make
// that safe (ADR-003, Externals).
func (p *Provider) planExternals(ctx context.Context, runnerImage string) (externalsPlan, error) {
	digest, err := p.imageDigestHex(ctx, runnerImage)
	if err != nil {
		return externalsPlan{}, err
	}

	name := spec.ExternalsVolumeName(digest)
	if err := spec.ValidateDerivedName("externals cache volume", name); err != nil {
		return externalsPlan{}, err
	}

	id := spec.ExternalsVolumeIdentity{ControllerID: p.controllerID, ImageDigest: digest}
	wantLabels := id.ExternalsLabels(time.Now())
	res, err := p.topo.EnsureCacheVolume(ctx, name, wantLabels)
	if err != nil {
		return externalsPlan{}, fmt.Errorf("failed to ensure externals volume %q: %w", name, err)
	}
	// The resolved name may be an alternate, when something that is not our cache holds
	// the preferred one. Seeding the preferred name would pin that volume instead.
	name = res.Name

	// A nil error proves the atomic marker exists: the script exits 0 only after
	// writing it.
	wipeID, err := p.seedExternals(ctx, runnerImage, name, wantLabels)
	if err != nil {
		return externalsPlan{}, err
	}
	return externalsPlan{name: name, labels: wantLabels, wipeID: wipeID}, nil
}

// seedExternals runs the seed container to completion and returns the ID of the last
// host GC wipe of the volume that the seed printed under its lock, or "". A run error,
// a non-zero exit or unreadable output fails the allocation. Each run has a unique
// name, because the in-volume flock, not the container name, is the seeding mutex.
func (p *Provider) seedExternals(ctx context.Context, runnerImage, volumeName string, wantLabels map[string]string) (string, error) {
	nonce, err := newCreateNonce()
	if err != nil {
		return "", fmt.Errorf("failed to generate externals seed nonce: %w", err)
	}
	cfg, hostCfg := spec.BuildExternalsSeedContainer(spec.ExternalsSeedContainerSpec{
		Image:      runnerImage,
		VolumeName: volumeName,
		Labels:     p.helperLabels(),
	})

	// Creating the helper pins the volume. If it was removed since the ensure, the
	// daemon has recreated it empty and unlabelled, so check before copying into it. A
	// volume that fails the check is left in place, and GARM's retry routes around it
	// (ADR-003). A host GC wipe of the volume that is still running blocks the seed
	// too (ADR-007).
	afterCreate := func(vctx context.Context) error {
		v, err := p.cli.VolumeInspect(vctx, volumeName)
		if err != nil {
			return fmt.Errorf("externals seed target %q could not be re-inspected before seeding: %w", volumeName, err)
		}
		if verr := spec.ValidateAdoptedCacheVolume(volumeName, v.Labels, wantLabels); verr != nil {
			slog.WarnContext(vctx, "externals seed target is not our validated cache; leaving it in place as cruft and aborting this seed so GARM retries and reconciles around the slot",
				"resource", "cache-volume", "volume", volumeName, "error", verr)
			return fmt.Errorf("externals seed target %q is not our seeded cache (a manual-purge/create race auto-created it): %w", volumeName, verr)
		}
		return p.checkSeedTombstone(vctx, volumeName)
	}

	// The seed prints the last wipe's ID; it is read before the helper is removed.
	var out string
	afterWait := func(wctx context.Context, id string) error {
		s, rerr := p.readHelperStdout(wctx, id, externalsSeedOutputLimit)
		if rerr != nil {
			return fmt.Errorf("could not read the externals seed's output: %w", rerr)
		}
		out = s
		return nil
	}

	code, err := p.runHelperContainerThen(ctx, cfg, hostCfg, "garm-seed-"+nonce, externalsSeedTimeout, afterCreate, afterWait)
	if err != nil {
		return "", fmt.Errorf("externals seed for %q failed: %w", volumeName, err)
	}
	if code != 0 {
		return "", fmt.Errorf("externals seed for %q exited with code %d", volumeName, code)
	}
	return spec.ParseSeedWipeID(out), nil
}

// imageDigestHex returns imageRef's image ID without its "sha256:" prefix. Unlike a
// manifest digest, the content ID exists for both digest-pinned and tag references.
func (p *Provider) imageDigestHex(ctx context.Context, imageRef string) (string, error) {
	insp, _, err := p.cli.ImageInspectWithRaw(ctx, imageRef)
	if err != nil {
		return "", fmt.Errorf("failed to inspect runner image %q for its externals-cache digest: %w", imageRef, err)
	}
	id := insp.ID
	if i := strings.IndexByte(id, ':'); i >= 0 {
		id = id[i+1:]
	}
	if id == "" {
		return "", fmt.Errorf("runner image %q has no content ID to key the externals cache on", imageRef)
	}
	return id, nil
}
