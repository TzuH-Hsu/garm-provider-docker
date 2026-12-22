package provider

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// The round's time budget, measured back from its deadline D (ADR-007, Burst guard,
// time budget), and the time kept for its result.
const (
	// hostGCWipeHeadroom is kept after the longest wipe for its cleanup and the
	// round's result; see hostGCWipeReserve.
	hostGCWipeHeadroom = time.Minute
	// hostGCDiagReserve: a diagnostic prune helper starts only while now ≤ D − 3 minutes.
	hostGCDiagReserve = 3 * time.Minute
	// hostGCResultTimeout bounds writing the result, which runs past the work context.
	hostGCResultTimeout = 20 * time.Second
)

// Guard states of the round summary.
const (
	guardHeld      = "held"
	guardBusy      = "busy"
	guardNotNeeded = "not_needed"
	guardRecovered = "recovered"
)

// hostGCRound is one round's state: what it observed, its summary, and the notices
// it saw.
type hostGCRound struct {
	p     *Provider
	req   hostGCRoundRequest
	o     hostGCObservation
	start time.Time

	sum          hostgc.Summary
	seen         []string
	housekeeping []string
	logArgs      []any
	pressure     hostgc.Level
	// plan is what an act round may delete, and what it did.
	plan *reclaimPlan
}

// hostGCWipeReserve is how long before the deadline D the last slot wipe may start:
// the configured helper timeout, the provider's wait slack on top of it, and
// hostGCWipeHeadroom, so an admitted wipe is never cut off by the round's own
// deadline (6.5 minutes at the default 300 second scrub timeout). A config built
// without Load has no timeout set and gets the longest supported one.
func (p *Provider) hostGCWipeReserve() time.Duration {
	secs := p.cfg.DindCache.ScrubTimeoutSeconds
	if secs <= 0 {
		secs = config.MaxDindCacheScrubTimeoutSeconds
	}
	return time.Duration(secs)*time.Second + slotHelperWaitSlack + hostGCWipeHeadroom
}

// notice records that a condition was seen in this round.
func (r *hostGCRound) notice(name string) { r.seen = append(r.seen, name) }

// before returns a check that allows a new step only while now ≤ D − reserve.
func (r *hostGCRound) before(reserve time.Duration) func() bool {
	limit := r.req.Deadline.Add(-reserve)
	return func() bool { return !time.Now().After(limit) }
}

// runHostGCRound runs one round of window req.Window, whose claim is already held
// (ADR-007, What the round runs): observe, log-only reports and decisions, the steps
// under the burst guard, the diagnostic prune, and the result. In log mode the only
// writes are records, the probe's own result and the moved housekeeping's.
func (p *Provider) runHostGCRound(ctx context.Context, req hostGCRoundRequest) error {
	start := time.Now()
	o, err := p.observeNow(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "host GC round: cannot start", "window", req.Window, "error", err)
		return err
	}
	o.window = req.Window
	r := &hostGCRound{p: p, req: req, o: o, start: start, pressure: hostgc.LevelNone, plan: newReclaimPlan()}
	r.sum.Set("mode", p.cfg.HostGC.EffectiveMode())
	r.sum.Set("window", o.window)
	prev, err := p.latestResultLabels(ctx)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not read the last result; its notices are not carried forward", "error", err)
	}
	// The caller of a detached round published already, so this is a no-op there; a
	// round from `host-gc run` publishes its config file's entry like a call does.
	if err := p.publishProtection(ctx, o); err != nil {
		slog.WarnContext(ctx, "host GC round: could not publish this entry's protection record (continuing)", "error", err)
	}

	r.observe(ctx)
	r.guarded(ctx)
	if p.pruneDiagVolumesWithin(ctx, o.image, r.before(hostGCDiagReserve)) {
		r.housekeeping = append(r.housekeeping, "diag_prune")
	}
	return r.finish(ctx, prev)
}

// guarded runs the steps that need the burst guard: the disk probe when due, the
// release of tombstones that protect nothing any more, an act round's deletes, and
// ADR-006's slot GC when its stamp is due. A round that does not get the guard reports
// the newest stored probe instead and deletes nothing (ADR-007, Overlapping rounds).
func (r *hostGCRound) guarded(ctx context.Context) {
	last, err := r.readLastProbe(ctx)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not read the last probe (continuing)", "error", err)
	}
	tombs, err := r.listTombstones(ctx)
	if err != nil {
		slog.WarnContext(ctx, "host GC round: could not list reclaim tombstones; none is released this round", "error", err)
	}
	needProbe := r.probeDue(last)
	needSlot := r.p.dindSlotGCDue(ctx)
	needAct := r.plan.pending() || len(tombs) > 0
	if !needProbe && !needSlot && !needAct {
		r.sum.Set("guard", guardNotNeeded)
		r.reportCachedProbe(last)
		return
	}
	// The guard's deadline is the daemon's time at its creation plus the round's hard
	// limit, so the holder has certainly exited by then.
	deadline := r.o.now.Add(time.Since(r.start)).Add(hostgc.RoundDeadline)
	g, recovered := r.p.acquireRoundGuard(ctx, r.o.image, deadline)
	if recovered {
		r.notice(hostgc.NoticeGuardRecovered)
	}
	if !g.held() {
		r.sum.Set("guard", guardBusy)
		if r.plan.pending() {
			r.plan.noteSkipped(reclaimGuardBusy)
		}
		r.plan.tombstonesHeld += len(tombs)
		r.reportCachedProbe(last)
		return
	}
	held := time.Now()
	defer func() {
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		g.release(relCtx, r.p)
		r.sum.Set("delete_ms", time.Since(held).Milliseconds())
	}()
	if recovered {
		r.sum.Set("guard", guardRecovered)
	} else {
		r.sum.Set("guard", guardHeld)
	}
	if needProbe {
		r.probe(ctx, last)
	} else {
		r.reportCachedProbe(last)
	}
	r.releaseOldTombstones(ctx, tombs)
	if r.plan.pending() {
		r.reclaim(ctx)
	}
	if needSlot {
		if res := r.p.runDindSlotGCHeld(ctx, r.before(r.p.hostGCWipeReserve())); res.ran {
			r.housekeeping = append(r.housekeeping, "slot_gc")
			r.sum.Set("slots_probed", res.probed)
			r.sum.Set("slots_wiped", res.wiped)
		}
	}
}

// finish stores the result container and writes the round's line, at WARN under soft
// pressure and ERROR under hard (ADR-007, Observability). The result is written with
// its own short context, so a round that ran into its deadline still records that.
func (r *hostGCRound) finish(ctx context.Context, prev map[string]string) error {
	if ctx.Err() != nil {
		r.notice(hostgc.NoticeDeadlineHit)
		r.sum.Set("deadline_hit", true)
	} else {
		r.sum.Set("deadline_hit", false)
	}
	if r.p.cfg.Logging.File == "" {
		r.notice(hostgc.NoticeNoLogFile)
	}
	notices := hostgc.ParseNotices(prev).CarryForward(r.o.now)
	for _, n := range r.seen {
		notices = notices.Seen(n, r.o.now)
	}
	r.reportReclaim()
	r.sum.Set("housekeeping", strings.Join(append([]string{"reaper"}, r.housekeeping...), ","))
	r.sum.Set("duration_ms", time.Since(r.start).Milliseconds())

	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), hostGCResultTimeout)
	defer cancel()
	err := r.p.writeResult(wctx, r.o, &r.sum, notices)
	if err != nil {
		slog.WarnContext(wctx, "host GC round: could not store the result", "error", err)
	}

	args := append(r.sum.LogArgs(), "notices", strings.Join(notices.Names(), ","))
	args = append(args, r.logArgs...)
	switch r.pressure {
	case hostgc.LevelHard:
		slog.ErrorContext(wctx, "host GC round", args...)
	case hostgc.LevelSoft:
		slog.WarnContext(wctx, "host GC round", args...)
	default:
		slog.InfoContext(wctx, "host GC round", args...)
	}
	return err
}
