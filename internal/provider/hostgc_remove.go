package provider

import (
	"context"
	"log/slog"
	"slices"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/image"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// removeImage removes one eligible image, one ImageRemove per digest reference, never
// forced (ADR-007, Image removal, condition 6). A reference the image no longer
// carries is skipped. The daemon refuses the last reference while any container uses
// the image; that counts as remove_refused and a later round tries again.
func (r *hostGCRound) removeImage(ctx context.Context, d hostgc.ImageDecision, img hostgc.Image) {
	a := r.plan
	removed := 0
	for _, ref := range d.Refs {
		if !slices.Contains(img.RepoDigests, ref) {
			continue
		}
		_, err := r.p.cli.ImageRemove(ctx, ref, image.RemoveOptions{Force: false, PruneChildren: true})
		switch {
		case err == nil:
			removed++
		case cerrdefs.IsNotFound(err):
			// Another remover got there first.
		case cerrdefs.IsConflict(err):
			a.removeRefused++
			slog.InfoContext(ctx, "host GC round: the daemon refused to remove an image a container still uses; a later round tries again",
				"image_id", d.Image.ID, "reference", ref, "error", err)
			return
		default:
			slog.WarnContext(ctx, "host GC round: could not remove an image (continuing)", "image_id", d.Image.ID, "reference", ref, "error", err)
			return
		}
	}
	if removed == 0 {
		return
	}
	a.imagesRemoved++
	slog.InfoContext(ctx, "host GC round: removed a retired image", "image_id", d.Image.ID, "origin", d.Origin)
}
