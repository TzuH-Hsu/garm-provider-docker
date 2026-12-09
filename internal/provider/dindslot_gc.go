package provider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/topology"
)

// Slot GC limits (ADR-006, Size cap and GC). Each round is bounded, so a backlog is
// worked through over successive rounds.
const (
	// dindSlotGCInterval is the least time between two slot GC rounds of a controller.
	dindSlotGCInterval = 6 * time.Hour

	// dindSlotGCMaxProbes and dindSlotGCMaxWipes cap one round's probes and wipes.
	dindSlotGCMaxProbes = 8
	dindSlotGCMaxWipes  = 2

	// dindSlotLargestSurveyMax caps the idle slots probed to find the largest one when
	// the filesystem runs low on space.
	dindSlotLargestSurveyMax = 16

	// slotProbeTimeout bounds one probe exec in a claim.
	slotProbeTimeout = 30 * time.Second

	// lowFreeWipeMargin is held back from the in-flight create deadline for the create
	// work between the low-free-space wipe and the next job-scoped resource.
	lowFreeWipeMargin = 2 * time.Minute
)

// lowFreeWipeDeadline is when a create that began at began must be done with the
// low-free-space wipe. Its survey claims and wipe helper carry no instance name, so
// while they run nothing renews the allocation's youngest resource, and past the
// in-flight grace the orphan sweep would take the allocation, slot lease included,
// for an abandoned create (ADR-004, Orphan sweep).
func lowFreeWipeDeadline(began time.Time) time.Time {
	return began.Add(timing.InflightCreateGrace - lowFreeWipeMargin)
}

// lowFreeWipeCost is the longest the wipe helper can take, removal included.
func (p *Provider) lowFreeWipeCost() time.Duration {
	return time.Duration(p.cfg.DindCache.ScrubTimeoutSeconds)*time.Second + slotHelperWaitSlack + cleanupTimeout
}

// Reasons the GC wipes a slot.
const (
	slotGCReasonQuarantined = "quarantined"
	slotGCReasonIdle        = "idle"
	slotGCReasonNoMarker    = "no_marker"
)

func (p *Provider) dindSlotGCStamp() throttleStamp {
	return throttleStamp{
		name:     spec.ThrottleStampName(p.controllerID, spec.StampDindSlotGC),
		role:     spec.RoleThrottleStamp,
		interval: dindSlotGCInterval,
		what:     "DinD slot GC",
	}
}

// slotGCWipeReason decides whether the GC wipes a probed slot, and why: a quarantined
// slot, one not leased for maxIdle (0 turns the idle check off), or one holding data
// without a marker. "" keeps it.
func slotGCWipeReason(pr spec.DindSlotProbe, now time.Time, maxIdle time.Duration) string {
	switch {
	case pr.Attempts >= 2:
		return slotGCReasonQuarantined
	case pr.HasMarker && maxIdle > 0 && now.Sub(pr.LastLease) >= maxIdle:
		return slotGCReasonIdle
	case !pr.HasMarker && pr.Used:
		return slotGCReasonNoMarker
	}
	return ""
}

// runDindSlotGC wipes idle and quarantined slots of this controller, at most once per
// dindSlotGCInterval and dindSlotGCMaxWipes per round. It only touches a slot it holds
// by the slot's lease name and that nothing else references, and only under the burst
// guard. It never removes a slot volume and never fails the caller.
func (p *Provider) runDindSlotGC(ctx context.Context) {
	slots, ok := p.claimDindSlotGC(ctx)
	if !ok {
		return
	}
	guard := p.acquirePruneGuard(ctx)
	if !guard.held() {
		slog.InfoContext(ctx, "DinD slot GC: the burst guard is held elsewhere; skipping this round")
		return
	}
	defer guard.release(ctx, p)
	p.dindSlotGCRound(ctx, slots, nil)
}

// slotGCResult is what one slot GC round did, for the host GC round's summary.
type slotGCResult struct {
	ran           bool
	probed, wiped int
}

// runDindSlotGCHeld is runDindSlotGC for a host GC round that already holds the burst
// guard. canWipe, when non-nil, is asked before each wipe starts, so the round's time
// budget bounds the slot GC too (ADR-007, Burst guard, time budget).
func (p *Provider) runDindSlotGCHeld(ctx context.Context, canWipe func() bool) slotGCResult {
	slots, ok := p.claimDindSlotGC(ctx)
	if !ok {
		return slotGCResult{}
	}
	probed, wiped := p.dindSlotGCRound(ctx, slots, canWipe)
	return slotGCResult{ran: true, probed: probed, wiped: wiped}
}

// dindSlotGCDue reports, without claiming it, whether a slot GC round could run now:
// the cache is on, the dind image is present and the stamp is due.
func (p *Provider) dindSlotGCDue(ctx context.Context) bool {
	if !p.cfg.DindCache.Enabled || p.cfg.DindImage == "" {
		return false
	}
	if _, _, err := p.cli.ImageInspectWithRaw(ctx, p.cfg.DindImage); err != nil {
		return false
	}
	return p.stampDue(ctx, p.dindSlotGCStamp())
}

// claimDindSlotGC claims a slot GC round and lists the slots. ok=false means no round:
// the cache is off, the dind image is absent, the stamp is not due, or there are no
// slots.
func (p *Provider) claimDindSlotGC(ctx context.Context) ([]topology.DindSlotRef, bool) {
	if !p.cfg.DindCache.Enabled || p.cfg.DindImage == "" {
		return nil, false
	}
	if _, _, err := p.cli.ImageInspectWithRaw(ctx, p.cfg.DindImage); err != nil {
		return nil, false // the helpers run from the dind image; a later round has it
	}
	if !p.claimStamp(ctx, p.dindSlotGCStamp(), p.cfg.DindImage) {
		return nil, false
	}
	slots, err := p.topo.ListDindSlotVolumes(ctx)
	if err != nil {
		slog.WarnContext(ctx, "DinD slot GC: failed to list slots (continuing)", "error", err)
		return nil, false
	}
	return slots, len(slots) > 0
}

// shuffledSlots returns slots in a random order, so the per-round caps reach every
// slot over successive rounds whatever order the daemon lists them in.
func shuffledSlots(slots []topology.DindSlotRef) []topology.DindSlotRef {
	order := slices.Clone(slots)
	rand.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	return order
}

// dindSlotGCRound probes and wipes up to the round's caps, visiting slots in a random
// order, and returns how many it probed and wiped. The caller holds the burst guard.
// canWipe, when non-nil, must allow each wipe before it starts; once it refuses, the
// round stops.
func (p *Provider) dindSlotGCRound(ctx context.Context, slots []topology.DindSlotRef, canWipe func() bool) (probes, wipes int) {
	maxIdle := time.Duration(p.cfg.DindCache.MaxIdleDays) * 24 * time.Hour
	for _, s := range shuffledSlots(slots) {
		if probes >= dindSlotGCMaxProbes || wipes >= dindSlotGCMaxWipes {
			break
		}
		claimID, pr, ok := p.claimAndProbeSlot(ctx, s)
		if !ok {
			continue
		}
		probes++
		if reason := slotGCWipeReason(pr, time.Now(), maxIdle); reason != "" {
			if canWipe != nil && !canWipe() {
				p.releaseLease(ctx, claimID, s.Name)
				slog.InfoContext(ctx, "DinD slot GC: the round's time budget for wipes is spent; remaining slots wait for a later round")
				break
			}
			if p.gcWipeSlot(ctx, s, claimID, reason) {
				wipes++
			}
			continue // gcWipeSlot released the claim, or kept it on purpose
		}
		p.releaseLease(ctx, claimID, s.Name)
	}
	return probes, wipes
}

// claimAndProbeSlot claims an idle slot by its lease name, checks that the claim is its
// only reference and reads its bookkeeping. ok=false means the slot is leased, in use
// or unreadable, and any claim was released.
func (p *Provider) claimAndProbeSlot(ctx context.Context, s topology.DindSlotRef) (string, spec.DindSlotProbe, bool) {
	labels := p.helperLabels()
	labels[spec.LabelDindSlot] = s.Name
	claimID, won, err := p.topo.CreateSlotLease(ctx, spec.DindSlotLeaseName(s.Name), p.cfg.DindImage, labels, s.Name)
	if err != nil || !won {
		if err != nil {
			slog.WarnContext(ctx, "DinD slot GC: failed to claim a slot (continuing)", "dind_slot", s.Name, "error", err)
		}
		return "", spec.DindSlotProbe{}, false
	}
	// The name may have been freed and reused since the listing: the claim pins
	// whatever volume holds it now, so its identity is checked before any wipe.
	if err := p.revalidateClaimedSlot(ctx, s); err != nil {
		slog.WarnContext(ctx, "DinD slot GC: the claimed volume is not the listed slot; leaving it in place (continuing)", "dind_slot", s.Name, "error", err)
		p.releaseLease(ctx, claimID, s.Name)
		return "", spec.DindSlotProbe{}, false
	}
	others, err := p.topo.OtherSlotReferences(ctx, s.Name, claimID)
	if err != nil || len(others) > 0 {
		p.releaseLease(ctx, claimID, s.Name)
		return "", spec.DindSlotProbe{}, false
	}
	execCtx, cancel := context.WithTimeout(ctx, slotProbeTimeout)
	defer cancel()
	out, code, err := p.cli.ExecOutput(execCtx, claimID, spec.DindSlotProbeCmd)
	var pr spec.DindSlotProbe
	if err == nil && code == 0 {
		pr, err = spec.ParseDindSlotProbe(out)
	} else if err == nil {
		err = errors.New("probe exited non-zero")
	}
	if err != nil {
		slog.WarnContext(ctx, "DinD slot GC: failed to probe a slot (continuing)", "dind_slot", s.Name, "exit_code", code, "error", err)
		p.releaseLease(ctx, claimID, s.Name)
		return "", spec.DindSlotProbe{}, false
	}
	return claimID, pr, true
}

// revalidateClaimedSlot checks that the volume a GC claim pinned is the slot the
// listing returned: a managed slot of this controller with the same identity.
func (p *Provider) revalidateClaimedSlot(ctx context.Context, s topology.DindSlotRef) error {
	v, err := p.cli.VolumeInspect(ctx, s.Name)
	if err != nil {
		return fmt.Errorf("failed to re-inspect the slot: %w", err)
	}
	if err := spec.ValidateAdoptedCacheVolume(s.Name, v.Labels, s.Labels); err != nil {
		return err
	}
	if err := spec.ValidateCacheVolumeKind(v.Labels); err != nil {
		return err
	}
	if v.Labels[spec.LabelControllerID] != p.controllerID || v.Labels[spec.LabelSlot] != s.Labels[spec.LabelSlot] {
		return fmt.Errorf("volume %q is not this controller's slot %q", s.Name, s.Labels[spec.LabelSlot])
	}
	return nil
}

// gcWipeSlot empties a claimed slot and releases the claim, unless the helper could
// not be removed: then the claim stays, and the leaked-helper reaper removes both once
// the helper's own timeout has long passed. It reports whether the wipe succeeded.
func (p *Provider) gcWipeSlot(ctx context.Context, s topology.DindSlotRef, claimID, reason string) bool {
	labels := p.helperLabels()
	labels[spec.LabelDindSlot] = s.Name
	nonce, err := newCreateNonce()
	if err != nil {
		p.releaseLease(ctx, claimID, s.Name)
		return false
	}
	hs := p.slotHelperSpec(s.Name, s.Labels[spec.LabelStorageDriver], spec.DindSlotModeGCWipe, labels, true)
	res, err := p.runSlotHelper(ctx, hs, "garm-dind-gcwipe-"+nonce)
	if errors.Is(err, errSlotHelperNotRemoved) {
		slog.WarnContext(ctx, "DinD slot GC: a wipe helper could not be removed; keeping the slot claimed", "dind_slot", s.Name, "error", err)
		return false
	}
	ok := err == nil && res.code == spec.DindSlotExitOK
	if ok {
		// Still under the claim: an empty slot has nothing left to distrust or trust.
		p.clearSlotTrust(ctx, s.Name)
	}
	p.releaseLease(ctx, claimID, s.Name)
	if !ok {
		slog.WarnContext(ctx, "DinD slot GC: wipe failed (continuing)", "dind_slot", s.Name, "reason", reason, "exit_code", res.code, "error", err)
		return false
	}
	slog.InfoContext(ctx, "DinD slot GC: wiped a slot", "dind_slot", s.Name, "reason", reason)
	return true
}

// evictBefore reports whether slot a goes before slot b when the filesystem is low
// on space: the larger recorded usage first, then the least recently leased. The
// usage is recorded at a lease's scrub, before that job runs, so a slot whose only
// job pulled everything still records 0 and is chosen by its age.
func evictBefore(a, b spec.DindSlotProbe) bool {
	au, bu := max(a.UsageBytes, 0), max(b.UsageBytes, 0)
	if au != bu {
		return au > bu
	}
	return a.LastLease.Before(b.LastLease)
}

// wipeLargestIdleSlot wipes the idle slot of this controller, other than exclude,
// that evictBefore ranks first among those holding data, for a lease whose scrub found
// the filesystem below min_free_gib (ADR-006, Amendments). The caller holds the burst
// guard. It probes another slot only while one more probe, the final claim's probe and
// the wipe still fit before deadline, and skips the wipe when they no longer do. It
// returns the actions to log.
func (p *Provider) wipeLargestIdleSlot(ctx context.Context, exclude string, deadline time.Time) []string {
	slots, err := p.topo.ListDindSlotVolumes(ctx)
	if err != nil {
		slog.WarnContext(ctx, "DinD slot: failed to list slots for the low-free-space wipe (continuing)", "error", err)
		return []string{"low_free_idle_wipe_skipped"}
	}
	wipeCost := p.lowFreeWipeCost()
	var best *topology.DindSlotRef
	var bestProbe spec.DindSlotProbe
	surveyed := 0
	outOfTime := false
	slots = shuffledSlots(slots)
	for i := range slots {
		if slots[i].Name == exclude || surveyed >= dindSlotLargestSurveyMax {
			continue
		}
		if time.Until(deadline) < 2*slotProbeTimeout+wipeCost {
			outOfTime = true
			break
		}
		claimID, pr, ok := p.claimAndProbeSlot(ctx, slots[i])
		if !ok {
			continue
		}
		surveyed++
		p.releaseLease(ctx, claimID, slots[i].Name)
		if pr.Used && (best == nil || evictBefore(pr, bestProbe)) {
			best, bestProbe = &slots[i], pr
		}
	}
	if best == nil && !outOfTime {
		return []string{"low_free_no_idle_slot"}
	}
	if best == nil || time.Until(deadline) < slotProbeTimeout+wipeCost {
		slog.WarnContext(ctx, "DinD slot: no time left before the in-flight create deadline for the low-free-space wipe; skipping it",
			"surveyed", surveyed, "deadline", deadline.Format(time.RFC3339))
		return []string{"low_free_idle_wipe_skipped_deadline"}
	}
	claimID, _, ok := p.claimAndProbeSlot(ctx, *best)
	if !ok {
		return []string{"low_free_idle_slot_taken"}
	}
	if !p.gcWipeSlot(ctx, *best, claimID, "low_free_largest_idle") {
		return []string{"low_free_idle_wipe_failed"}
	}
	return []string{"low_free_idle_wipe"}
}
