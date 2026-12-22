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
	inline, err := p.observeHostGC(obsCtx)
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
func (p *Provider) observeHostGC(ctx context.Context) (inline bool, err error) {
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

// claimHostGCRound claims the window's round: creating the round stamp is the claim, a
// peer gets 409. The winner then removes older stamps of its controller by ID.
func (p *Provider) claimHostGCRound(ctx context.Context, o hostGCObservation) (bool, error) {
	name := hostgc.RoundStampName(p.controllerID, o.window)
	won, err := p.createOwned(ctx, name, o.image, hostgc.OwnedLabels(p.controllerID, hostgc.RoleRoundStamp))
	if err != nil || !won {
		return false, err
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
