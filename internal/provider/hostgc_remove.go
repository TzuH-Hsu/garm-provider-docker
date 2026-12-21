package provider

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// removeImage removes one eligible image, one ImageRemove per digest reference, never
// forced (ADR-007, Image removal, condition 6), and reports whether it called the
// daemon to remove anything. The daemon refuses the last reference while any container
// uses the image; that counts as remove_refused and a later round tries again. Only an
// image the daemon reports as deleted counts as removed, since another reference may
// keep it.
func (r *hostGCRound) removeImage(ctx context.Context, d hostgc.ImageDecision) (called bool) {
	a := r.plan
	for _, ref := range d.Refs {
		target, check := r.removalTarget(ctx, d.Image.ID, ref)
		if check == refGone {
			continue
		}
		if check == imageStays {
			return called
		}
		called = true
		resp, err := r.p.cli.ImageRemove(ctx, target, image.RemoveOptions{Force: false, PruneChildren: true})
		switch {
		case err == nil:
			if slices.ContainsFunc(resp, func(i image.DeleteResponse) bool { return i.Deleted == d.Image.ID }) {
				a.imagesRemoved++
				slog.InfoContext(ctx, "host GC round: removed a retired image", "image_id", d.Image.ID, "origin", d.Origin)
				return called
			}
			slog.InfoContext(ctx, "host GC round: removed a retired image's digest reference", "image_id", d.Image.ID, "reference", ref)
		case cerrdefs.IsNotFound(err):
			slog.DebugContext(ctx, "host GC round: a digest reference is gone, or its repository gained a tag of the image; nothing removed", "image_id", d.Image.ID, "reference", ref)
		case cerrdefs.IsConflict(err):
			a.removeRefused++
			slog.InfoContext(ctx, "host GC round: the daemon refused to remove an image a container still uses; a later round tries again",
				"image_id", d.Image.ID, "reference", ref, "error", err)
			return called
		default:
			slog.WarnContext(ctx, "host GC round: could not remove an image (continuing)", "image_id", d.Image.ID, "reference", ref, "error", err)
			return called
		}
	}
	return called
}

// refCheck is what the checks before a removal say about one digest reference.
type refCheck int

const (
	// refRemovable: the image has the reference and no tag.
	refRemovable refCheck = iota
	// refGone: the image no longer has the reference.
	refGone
	// imageStays: the image has a tag, is gone, or could not be checked.
	imageStays
)

// removalTarget checks the image right before a removal and returns the form of the
// digest reference ref to call ImageRemove with: hostgc.RemovalRef, or ref itself while
// any container mounts an image. On the containerd store only the first keeps a tag that
// lands during the call, and only for the second does the daemon check image mounts; so
// the image is inspected once more before that one. The mounts are not matched to the
// image here: the API shows the name a mount was made with, which may be another
// image's by now.
func (r *hostGCRound) removalTarget(ctx context.Context, id, ref string) (string, refCheck) {
	if c := r.checkRef(ctx, id, ref); c != refRemovable {
		return "", c
	}
	mounted, err := r.anyImageMounted(ctx)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not check for image mounts before removing an image; not removed", "image_id", id, "error", err)
		return "", imageStays
	}
	if mounted {
		return ref, r.checkRef(ctx, id, ref)
	}
	target, err := hostgc.RemovalRef(ref)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not remove an image (continuing)", "image_id", id, "error", err)
		return "", imageStays
	}
	return target, refRemovable
}

// checkRef inspects the image again and reports whether ref may be removed from it.
func (r *hostGCRound) checkRef(ctx context.Context, id, ref string) refCheck {
	img, err := r.inspectImage(ctx, id)
	switch {
	case cerrdefs.IsNotFound(err):
		return imageStays // another remover got there first
	case err != nil:
		slog.WarnContext(ctx, "host GC round: could not inspect an image again before removing it; not removed", "image_id", id, "error", err)
		return imageStays
	case img.HasTag():
		slog.InfoContext(ctx, "host GC round: a retired image gained a tag since the listing; not removing it", "image_id", id)
		return imageStays
	case !img.HasDigestRef(ref):
		return refGone
	}
	return refRemovable
}

// anyImageMounted reports whether a container in any state mounts any image.
func (r *hostGCRound) anyImageMounted(ctx context.Context) (bool, error) {
	list, err := r.p.cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		return false, fmt.Errorf("listing containers: %w", err)
	}
	isImage := func(m container.MountPoint) bool { return m.Type == mount.TypeImage }
	return slices.ContainsFunc(list, func(c container.Summary) bool { return slices.ContainsFunc(c.Mounts, isImage) }), nil
}

// inspectImage reads one image by its content ID. Unlike a list, an inspect names every
// digest reference in RepoDigests on both image stores.
func (r *hostGCRound) inspectImage(ctx context.Context, id string) (hostgc.Image, error) {
	insp, _, err := r.p.cli.ImageInspectWithRaw(ctx, id)
	if err != nil {
		return hostgc.Image{}, fmt.Errorf("inspecting image %s: %w", id, err)
	}
	return hostgc.Image{ID: insp.ID, RepoDigests: insp.RepoDigests, RepoTags: insp.RepoTags}, nil
}
