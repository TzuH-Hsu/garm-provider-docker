package provider

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/cloudbase/garm-provider-common/params"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Values of the dep_cache field on the create log line (ADR-008, Observability).
const (
	depCacheMounted    = "mounted"
	depCacheOff        = "off"
	depCacheIneligible = "ineligible"
)

// Reasons an allocation that asked for a dependency cache gets no volume. Each is
// known only at create time, so the create falls back to no volume and does not fail
// (ADR-008, Configuration).
const (
	depReasonCeiling           = "ceiling"
	depReasonScope             = "scope"
	depReasonImageLabel        = "image_label"
	depReasonHostGCUnavailable = "host_gc_unavailable"
)

// depCacheWorkflowPointer is the create log line's pointer to the workflow
// requirements, which the provider cannot check (ADR-008, Workflow inputs).
const depCacheWorkflowPointer = "workflows on this pool must set cache: false on actions/setup-go; check with gh cache list for setup-go- keys containing -undefined- (docs/how-it-works.md, Dependency cache)"

// depCachePlan is one allocation's dependency cache decision. Its zero value mounts
// nothing and sets no variable.
type depCachePlan struct {
	volume string
	path   string
	env    []string
	labels map[string]string
}

// depCacheRequest is what planDepCache needs from CreateInstance.
type depCacheRequest struct {
	bootstrap   params.BootstrapInstance
	runnerImage string
	tools       []string
	nonce       string
}

// planDepCache resolves the allocation's dependency cache (ADR-008). A pool that asks
// for no tool gets nothing. An ineligible allocation gets nothing and an INFO line with
// the reason. An eligible one gets the volume of its repository, OS release,
// generation, rotation and epoch, created if missing. An error means the eligibility
// or the volume could not be established, and fails the allocation like planCaches.
func (p *Provider) planDepCache(ctx context.Context, req depCacheRequest) (depCachePlan, error) {
	dc := p.cfg.DepCache
	if len(req.tools) == 0 {
		if dc.Enabled {
			slog.DebugContext(ctx, "CreateInstance: dependency cache resolved",
				"instance", req.bootstrap.Name, "dep_cache", depCacheOff)
		}
		return depCachePlan{}, nil
	}
	if reason := p.depCacheStaticReason(req); reason != "" {
		p.logDepCacheIneligible(ctx, req, reason)
		return depCachePlan{}, nil
	}

	labels, imageID, err := p.runnerImageLabels(ctx, req.runnerImage)
	if err != nil {
		return depCachePlan{}, err
	}
	if !spec.RunnerDepCacheCapable(labels) {
		p.logDepCacheIneligible(ctx, req, depReasonImageLabel)
		return depCachePlan{}, nil
	}
	if dc.RotationOn() && !p.depCacheRoundsCanRun() {
		p.logDepCacheIneligible(ctx, req, depReasonHostGCUnavailable)
		return depCachePlan{}, nil
	}
	osKey, err := spec.RunnerOSKey(labels, imageID)
	if err != nil {
		return depCachePlan{}, fmt.Errorf("runner image %q: %w", req.runnerImage, err)
	}

	digest := spec.RepoURLDigest(req.bootstrap.RepoURL)
	epoch, err := p.depCacheEpoch(ctx, req.nonce, digest, dc.RotateDays)
	if err != nil {
		return depCachePlan{}, err
	}
	return p.ensureDepCacheVolume(ctx, req, spec.CacheVolumeIdentity{
		ControllerID:  p.controllerID,
		RepoKey:       spec.RepoKey(req.bootstrap.RepoURL),
		RepoURLDigest: digest,
		OSKey:         osKey,
	}, epoch)
}

// depCacheStaticReason returns why the allocation is ineligible from the config and
// its URL alone, or "". The ceiling comes first: a pool whose dep_cache passed
// ValidatePoolInfo can still meet a config that has since turned it off.
func (p *Provider) depCacheStaticReason(req depCacheRequest) string {
	dc := p.cfg.DepCache
	if !p.cfg.Cache.Enabled || !dc.Enabled {
		return depReasonCeiling
	}
	for _, t := range req.tools {
		if !dc.ToolAllowed(t) {
			return depReasonCeiling
		}
	}
	scope := spec.DetectCacheEntityScope(req.bootstrap.RepoURL)
	if !spec.CacheScopeAllowed(scope, p.cfg.Cache.AllowOrgShared) {
		return depReasonScope
	}
	return ""
}

// depCacheRoundsCanRun reports whether host GC rounds can wipe a superseded deps
// volume from this process: mode act, a config path to start rounds with, and a PID 1
// that reaps the detached round (ADR-007, no_reaper). Without all three, rotation
// would strand a full volume every period, so a create with rotation on gets none.
func (p *Provider) depCacheRoundsCanRun() bool {
	if p.cfg.HostGC.EffectiveMode() != config.HostGCModeAct || !p.hostGCRounds() {
		return false
	}
	reaped, _ := orphanReaperCheck()
	return reaped
}

// depCacheEpoch is the rotation epoch of the allocation: from its claim network's
// creation time, which the daemon set, so the provider host's clock does not count.
// Rotation off is epoch 0 and reads nothing.
func (p *Provider) depCacheEpoch(ctx context.Context, nonce, digest string, rotateDays int) (int64, error) {
	if rotateDays == 0 {
		return 0, nil
	}
	created, err := p.claimNetworkCreated(ctx, nonce)
	if err != nil {
		return 0, fmt.Errorf("dependency cache epoch: %w", err)
	}
	epoch, err := spec.DepEpoch(created, digest, rotateDays)
	if err != nil {
		return 0, fmt.Errorf("dependency cache epoch: %w", err)
	}
	return epoch, nil
}

// ensureDepCacheVolume creates or reuses the volume and returns the mount and the
// environment.
func (p *Provider) ensureDepCacheVolume(ctx context.Context, req depCacheRequest, id spec.CacheVolumeIdentity, epoch int64) (depCachePlan, error) {
	dc := p.cfg.DepCache
	name := spec.DepsVolumeName(id.RepoKey, id.OSKey, dc.Generation, dc.RotateDays, epoch)
	if err := spec.ValidateDerivedName("deps cache volume", name); err != nil {
		return depCachePlan{}, err
	}
	labels := id.DepsLabels(dc.Generation, dc.RotateDays, epoch, time.Now())
	res, err := p.topo.EnsureCacheVolume(ctx, name, labels)
	if err != nil {
		return depCachePlan{}, fmt.Errorf("failed to ensure dependency cache volume for %q: %w", req.bootstrap.Name, err)
	}
	slog.InfoContext(ctx, "CreateInstance: dependency cache resolved",
		"instance", req.bootstrap.Name, "dep_cache", depCacheMounted,
		"tools", strings.Join(req.tools, " "), "rotate_days", dc.RotateDays, "epoch", epoch,
		"hit", res.Hit, "workflow_requirements", depCacheWorkflowPointer)
	slog.DebugContext(ctx, "CreateInstance: dependency cache volume",
		"instance", req.bootstrap.Name, "volume", res.Name)
	return depCachePlan{
		volume: res.Name,
		path:   dc.Path,
		env:    spec.DepCacheEnv(dc.Path, req.tools),
		labels: labels,
	}, nil
}

// logDepCacheIneligible logs the INFO line of an allocation that asked for a
// dependency cache and gets none.
func (p *Provider) logDepCacheIneligible(ctx context.Context, req depCacheRequest, reason string) {
	slog.InfoContext(ctx, "CreateInstance: dependency cache resolved; no volume, the tools use their job-local defaults",
		"instance", req.bootstrap.Name, "dep_cache", depCacheIneligible, "reason", reason,
		"tools", strings.Join(req.tools, " "), "rotate_days", p.cfg.DepCache.RotateDays)
}

// runnerImageLabels returns the labels and content ID of the locally present runner
// image.
func (p *Provider) runnerImageLabels(ctx context.Context, runnerImage string) (map[string]string, string, error) {
	insp, _, err := p.cli.ImageInspectWithRaw(ctx, runnerImage)
	if err != nil {
		return nil, "", fmt.Errorf("failed to inspect runner image %q for its dependency cache label: %w", runnerImage, err)
	}
	if insp.Config == nil {
		return nil, insp.ID, nil
	}
	return insp.Config.Labels, insp.ID, nil
}
