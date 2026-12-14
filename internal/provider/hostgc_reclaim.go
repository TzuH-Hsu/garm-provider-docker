package provider

import (
	"context"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

// Per-round caps and budget of the act path (ADR-007, Burst guard, time budget).
const (
	// hostGCMaxWipes and hostGCMaxWipesHard cap one round's volume wipes; under hard
	// pressure the cap rises, still within the budget.
	hostGCMaxWipes     = 4
	hostGCMaxWipesHard = 8
	// hostGCMaxImageRemovals caps one round's image removals.
	hostGCMaxImageRemovals = 2
	// hostGCImageReserve: an image removal starts only while now ≤ D − 1 minute.
	hostGCImageReserve = time.Minute
)

// Reasons a wipe was skipped, counted in the summary's wipe_skipped field.
const (
	skipReferenced  = "referenced"
	skipRevalidate  = "revalidation_failed"
	skipTombstoned  = "tombstoned"
	skipLockBusy    = "lock_busy"
	skipBudget      = "budget"
	skipCap         = "cap"
	skipFailed      = "failed"
	skipHelperExist = "helper_exists"
)

// Values of the summary's reclaim field. CreateInstance reads it for
// hard_pressure_action = "refuse" (ADR-007, Q3).
const (
	reclaimTried      = "tried"
	reclaimLogOnly    = "log_only"
	reclaimGuardBusy  = "skipped:guard_busy"
	reclaimReadFailed = "skipped:reads"
)

// hostGCVolumeWipeReserve is how long before the deadline D the last volume wipe may
// start: the wipe helper's own deadline and the round's headroom (6.5 minutes).
const hostGCVolumeWipeReserve = timing.WipeDeadline + hostGCWipeHeadroom

// reclaimPlan is what an act round may delete, as decided in its observe step, and
// what it did.
type reclaimPlan struct {
	vols   []hostgc.VolumeDecision
	images []hostgc.ImageDecision
	// imagesBlocked names why no image is removed this round, or "".
	imagesBlocked string

	// outcome is the summary's reclaim value when the round did not get to try: a
	// failed read, a protection set in doubt, or a busy guard. "" means it tried.
	outcome string

	wiped, imagesRemoved, removeRefused int
	tombstonesHeld, tombstonesReleased  int
	skipped                             map[string]int
}

func newReclaimPlan() *reclaimPlan { return &reclaimPlan{skipped: map[string]int{}} }

// pending reports whether the plan has anything to delete.
func (a *reclaimPlan) pending() bool { return a != nil && (len(a.vols) > 0 || len(a.images) > 0) }

func (a *reclaimPlan) skip(reason string, n int) {
	if n > 0 {
		a.skipped[reason] += n
	}
}

// acting reports whether this round deletes: mode "act".
func (r *hostGCRound) acting() bool {
	return r.p.cfg.HostGC.EffectiveMode() == config.HostGCModeAct
}

// imageRemovalBlock returns why no image may be removed under this protection set,
// or "". Removal needs every live record's identities to be known: a record that is
// incomplete, or an active controller without one, may stand for an image this
// round would otherwise take for retired. A stale record still counts in the union.
func imageRemovalBlock(set hostgc.ProtectionSet) string {
	switch set.Status {
	case hostgc.ProtectionOK, hostgc.ProtectionStale:
		return ""
	default:
		return "protection_" + set.Status
	}
}

// reclaim runs the deletes of an act round, under the burst guard and within the
// budget: volume wipes, then image removals. Under pressure images go first, since a
// removal needs no helper and a helper's create may itself fail on a full disk
// (ADR-007, Disk probe and pressure).
func (r *hostGCRound) reclaim(ctx context.Context) {
	if r.pressure.Under() {
		r.removeImages(ctx)
		r.wipeVolumes(ctx)
	} else {
		r.wipeVolumes(ctx)
		r.removeImages(ctx)
	}
}

// noteSkipped records why an act round did not try to reclaim, keeping the first
// reason.
func (a *reclaimPlan) noteSkipped(outcome string) {
	if a.outcome == "" {
		a.outcome = outcome
	}
}

// wipeVolumes wipes the eligible volumes in random order, one after another, up to
// the cap and while the budget allows a new wipe.
func (r *hostGCRound) wipeVolumes(ctx context.Context) {
	a := r.plan
	order := slices.Clone(a.vols)
	rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	limit := hostGCMaxWipes
	if r.pressure == hostgc.LevelHard {
		limit = hostGCMaxWipesHard
	}
	canStart := r.before(hostGCVolumeWipeReserve)
	started := 0
	for i, d := range order {
		if started >= limit {
			a.skip(skipCap, len(order)-i)
			return
		}
		if ctx.Err() != nil || !canStart() {
			a.skip(skipBudget, len(order)-i)
			return
		}
		started++
		r.wipeVolume(ctx, d)
	}
}

// removeImages removes the eligible images in random order, up to the cap and while
// the budget allows. The images are listed again first, so an image tagged or removed
// since the round's listing is left alone.
func (r *hostGCRound) removeImages(ctx context.Context) {
	a := r.plan
	if len(a.images) == 0 {
		return
	}
	fresh, err := r.listImages(ctx)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not list images again before removing any; none removed", "error", err)
		return
	}
	byID := map[string]hostgc.Image{}
	for _, img := range fresh {
		byID[img.ID] = img
	}
	order := slices.Clone(a.images)
	rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	canStart := r.before(hostGCImageReserve)
	done := 0
	for _, d := range order {
		if done >= hostGCMaxImageRemovals || ctx.Err() != nil || !canStart() {
			return
		}
		img, ok := byID[d.Image.ID]
		if !ok || hostgc.HasTag(img) {
			slog.DebugContext(ctx, "host GC round: image changed since the listing; not removing it", "image_id", d.Image.ID)
			continue
		}
		done++
		r.removeImage(ctx, d, img)
	}
}

// reportReclaim puts the act path's counts in the summary. In log mode they are 0.
func (r *hostGCRound) reportReclaim() {
	a := r.plan
	switch {
	case !r.acting():
		r.sum.Set("reclaim", reclaimLogOnly)
	case a.outcome != "":
		r.sum.Set("reclaim", a.outcome)
	default:
		r.sum.Set("reclaim", reclaimTried)
	}
	r.sum.Set("wiped", a.wiped)
	r.sum.Set("images_removed", a.imagesRemoved)
	r.sum.Set("remove_refused", a.removeRefused)
	r.sum.Set("tombstones", a.tombstonesHeld)
	r.sum.Set("tombstones_released", a.tombstonesReleased)
	if a.imagesBlocked != "" {
		r.sum.Set("images_blocked", a.imagesBlocked)
	}
	if len(a.skipped) == 0 {
		return
	}
	parts := make([]string, 0, len(a.skipped))
	for _, k := range slices.Sorted(maps.Keys(a.skipped)) {
		parts = append(parts, k+":"+strconv.Itoa(a.skipped[k]))
	}
	r.sum.Set("wipe_skipped", strings.Join(parts, ","))
}
