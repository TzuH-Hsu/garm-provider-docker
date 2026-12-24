package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
)

const (
	// hostGCObserveTimeout bounds a call's host GC observation (ADR-007, Where acting
	// happens). Past it the call abandons the rest and carries on with its own work.
	hostGCObserveTimeout = 5 * time.Second

	// hostGCNotStartedEvery is how often a caller that cannot start a round records
	// that on a result container.
	hostGCNotStartedEvery = 24 * time.Hour

	// hostGCNoSpaceListWindows is how many windows a ListInstances warning about a full
	// disk covers: one in each hour has it.
	hostGCNoSpaceListWindows = int64(time.Hour / hostgc.Interval)

	// callCreate is the name CreateInstance gives itself in housekeep.
	callCreate = "CreateInstance"
)

// WithConfigPath records the absolute path of the provider config file. Host GC keys
// a provider entry's protection record by it, and a detached round loads the config
// from it; without it, a call keeps the housekeeping inline as before host GC.
func WithConfigPath(path string) Option {
	return func(p *Provider) { p.configPath = path }
}

// startHostGCRound starts a detached round; a seam for tests.
var startHostGCRound = startDetachedHostGCRound

func startDetachedHostGCRound(req hostGCRoundRequest) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encoding the host GC round request: %w", err)
	}
	return startDetachedProcess(HostGCRoundArg, payload, "host GC round")
}

// hostGCRounds reports whether this provider starts detached host GC rounds. With
// mode "off", or without a config path to hand a round, the housekeeping stays inline
// exactly as before host GC.
func (p *Provider) hostGCRounds() bool {
	return p.cfg.HostGC.EffectiveMode() != config.HostGCModeOff && p.configPath != ""
}

// housekeep is the housekeeping of CreateInstance and ListInstances. Without host GC
// rounds it is the throttled cache GC inline, as before. With them, the call only
// observes, within hostGCObserveTimeout: it publishes its protection record and image
// records when due and starts the window's round if no process has; the moved
// housekeeping runs in that round (ADR-007, Where acting happens). Nothing here fails
// the call.
func (p *Provider) housekeep(ctx context.Context, caller string) {
	if !p.hostGCRounds() {
		p.runCacheGCThrottled(ctx)
		return
	}
	obsCtx, cancel := context.WithTimeout(ctx, hostGCObserveTimeout)
	inline, err := p.observeHostGC(obsCtx, caller)
	cancel()
	if err != nil {
		slog.DebugContext(ctx, caller+": host GC observation stopped early (continuing)", "error", err)
	}
	if inline {
		p.runCacheGCThrottled(ctx)
	}
}

// observeHostGC runs a call's observation and reports whether the call must run the
// housekeeping inline instead of in a round: on a host whose PID 1 does not reap
// orphans, when the runner image is absent (as the cache GC's own throttle does), or
// when the round could not be started.
func (p *Provider) observeHostGC(ctx context.Context, caller string) (inline bool, err error) {
	reaped, pid1 := orphanReaperCheck()
	o, err := p.observeNow(ctx)
	if errors.Is(err, errNoRunnerImage) {
		// This entry starts no round, but a sibling entry's round must still see what
		// it uses.
		return true, errors.Join(err, p.publishFromAnyImage(ctx, o))
	}
	if err != nil {
		return !reaped, err
	}
	if err := p.publishProtection(ctx, o); err != nil {
		slog.DebugContext(ctx, "host GC: could not publish this entry's protection record (continuing)", "error", err)
	}
	if !reaped {
		p.noteRoundNotStarted(ctx, o, hostgc.NoticeNoReaper,
			"PID 1 of this PID namespace ("+pid1+") does not reap orphans, so a detached round would stay a zombie. Run GARM's container with an init process (docker run --init, or init: true in Compose)")
		return true, nil
	}
	won, err := p.claimHostGCRound(ctx, o)
	if errors.Is(err, errNoSpace) && warnsOfNoSpace(caller, o.window) {
		slog.WarnContext(ctx, caller+": "+hostGCNoSpace+". "+hostGCNoSpaceAdvice, "error", err)
		return false, nil
	}
	if err != nil || !won {
		return false, err
	}
	if err := startHostGCRound(p.hostGCRoundRequest(o)); err != nil {
		p.noteRoundNotStarted(ctx, o, hostgc.NoticeStartFailed, err.Error())
		return true, nil
	}
	slog.DebugContext(ctx, "host GC: started this window's round", "window", o.window)
	return false, nil
}

// What a full disk means for host GC, and what the operator can do about it.
const (
	hostGCNoSpace = "host GC cannot run: Docker has no space left to create the container that claims a round, " +
		"so no round ran and nothing is reclaimed until there is space again"
	hostGCNoSpaceAdvice = "Free some by hand: see \"The disk is full and host GC cannot run\" in docs/troubleshooting.md"
)

// warnsOfNoSpace reports whether caller warns in window that a full disk stops the
// claim. Nothing can be stored in Docker then to say that an earlier call did, so the
// bound is the calls' own: every create, which fails on that disk too, and the lists of
// one window in each hour, by the daemon's clock.
func warnsOfNoSpace(caller string, window int64) bool {
	return caller == callCreate || window%hostGCNoSpaceListWindows == 0
}

// claimHostGCRound claims the window's round: creating the round stamp is the claim, a
// peer gets 409. The winner then removes older stamps of its controller by ID. On a disk
// with no space left the error is errNoSpace: the claim is what keeps two processes from
// running a round at once, so without it there is none.
func (p *Provider) claimHostGCRound(ctx context.Context, o hostGCObservation) (bool, error) {
	name := hostgc.RoundStampName(p.controllerID, o.window)
	won, err := p.createOwned(ctx, name, o.image, hostgc.OwnedLabels(p.controllerID, hostgc.RoleRoundStamp))
	if err != nil {
		return false, withNoSpace("claiming the round", err)
	}
	if !won {
		return false, nil
	}
	stamps, err := p.listOwned(ctx, hostgc.RoleRoundStamp, p.controllerID)
	if err == nil {
		err = p.replaceOlder(ctx, stamps, name)
	}
	if err != nil {
		slog.DebugContext(ctx, "host GC: could not remove older round stamps (continuing)", "error", err)
	}
	return true, nil
}

// hostGCRoundRequest is the request handed to a round started in window o.
func (p *Provider) hostGCRoundRequest(o hostGCObservation) hostGCRoundRequest {
	req := hostGCRoundRequest{
		ConfigPath:   p.configPath,
		ControllerID: p.controllerID,
		Window:       o.window,
		Deadline:     time.Now().Add(hostgc.RoundDeadline),
		ProxyEnv:     currentProxyEnv(),
	}
	if file := p.cfg.Logging.File; file != "" {
		req.LogFile = file
		req.LogLevel = logging.ResolveLevel(p.cfg.Logging.Level).String()
	}
	return req
}

// noteRoundNotStarted records, at most once per hostGCNotStartedEvery, that this host
// gets no round, on a result container and at WARN (ADR-007, Observability).
func (p *Provider) noteRoundNotStarted(ctx context.Context, o hostGCObservation, notice, detail string) {
	labels, err := p.latestResultLabels(ctx)
	if err != nil {
		slog.DebugContext(ctx, "host GC: could not read the last result (continuing)", "error", err)
		return
	}
	prev := hostgc.ParseNotices(labels).CarryForward(o.now)
	if n, ok := prev[notice]; ok && o.now.Sub(n.Last) < hostGCNotStartedEvery {
		return
	}
	notices := prev.Seen(notice, o.now)
	if p.cfg.Logging.File == "" {
		notices = notices.Seen(hostgc.NoticeNoLogFile, o.now)
	}
	var sum hostgc.Summary
	sum.Set("mode", p.cfg.HostGC.EffectiveMode())
	sum.Set("window", o.window)
	sum.Set("round", resultRoundNotStarted)
	sum.Set("reason", notice)
	if err := p.writeResult(ctx, o, &sum, notices); err != nil {
		slog.DebugContext(ctx, "host GC: could not record that no round started (continuing)", "error", err)
	}
	slog.WarnContext(ctx, "host GC: no round can start on this host; the housekeeping runs inline instead, with no disk probe",
		"reason", notice, "detail", detail)
}
