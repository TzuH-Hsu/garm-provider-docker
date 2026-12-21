package provider

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/image"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// removeImage removes one eligible image, one ImageRemove per digest reference, never
// forced (ADR-007, Image removal, condition 6), and reports whether it called the
// daemon to remove anything. The image is inspected again before every call: one that
// gained a tag is left alone, and a reference it no longer carries is skipped. The
// daemon refuses the last reference while any container uses the image; that counts as
// remove_refused and a later round tries again. Only an image the daemon reports as
// deleted counts as removed, since another reference may keep it.
func (r *hostGCRound) removeImage(ctx context.Context, d hostgc.ImageDecision) (called bool) {
	a := r.plan
	for _, ref := range d.Refs {
		img, err := r.inspectImage(ctx, d.Image.ID)
		if cerrdefs.IsNotFound(err) {
			return called // another remover got there first
		}
		if err != nil {
			slog.WarnContext(ctx, "host GC round: could not inspect an image again before removing it; not removed", "image_id", d.Image.ID, "error", err)
			return called
		}
		if img.HasTag() {
			slog.InfoContext(ctx, "host GC round: a retired image gained a tag since the listing; not removing it", "image_id", d.Image.ID)
			return called
		}
		if !img.HasDigestRef(ref) {
			continue
		}
		target, err := hostgc.RemovalRef(ref)
		if err != nil {
			slog.WarnContext(ctx, "host GC round: could not remove an image (continuing)", "image_id", d.Image.ID, "error", err)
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

// inspectImage reads one image by its content ID. Unlike a list, an inspect names every
// digest reference in RepoDigests on both image stores.
func (r *hostGCRound) inspectImage(ctx context.Context, id string) (hostgc.Image, error) {
	insp, _, err := r.p.cli.ImageInspectWithRaw(ctx, id)
	if err != nil {
		return hostgc.Image{}, fmt.Errorf("inspecting image %s: %w", id, err)
	}
	return hostgc.Image{ID: insp.ID, RepoDigests: insp.RepoDigests, RepoTags: insp.RepoTags}, nil
}
