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

// Reasons an allocation runs on a per-job data root instead of a slot (ADR-006, When
// a slot is not used). They appear as fallback_reason in the create log line.
const (
	slotReasonNotOptedIn    = "not_opted_in"
	slotReasonCeilingOff    = "ceiling_off"
	slotReasonDindMode      = "dind_mode_not_eligible"
	slotReasonEntityScope   = "entity_scope_not_repository"
	slotReasonNoPoolID      = "no_pool_id"
	slotReasonVolume        = "slot_volume_unavailable"
	slotReasonLeaseError    = "lease_error"
	slotReasonAllLeased     = "all_slots_leased"
	slotReasonIdentity      = "slot_identity_mismatch"
	slotReasonReferenced    = "slot_referenced_elsewhere"
	slotReasonRefCheck      = "reference_check_failed"
	slotReasonQuarantined   = "all_free_slots_quarantined"
	slotReasonDeferred      = "wipe_deferred_burst_guard"
	slotReasonScrubFailed   = "scrub_and_wipe_failed"
	slotReasonHelperNotGone = "slot_helper_not_removed"
)

// bytesPerGiB converts the [dind_cache] sizes.
const bytesPerGiB = int64(1) << 30

// clearAttemptsTimeout bounds the exec that marks a slot clean after a create.
const clearAttemptsTimeout = 10 * time.Second

// slotRequest is what the slot path needs from CreateInstance.
type slotRequest struct {
	bootstrap     params.BootstrapInstance
	identity      spec.AllocationIdentity
	nonce         string
	dindMode      string
	storageDriver string
	optedIn       bool
	// began is when CreateInstance started, before its first job-scoped resource.
	began time.Time
}

// dindDataRoot is the outcome of the slot decision: which volume the sidecar mounts at
// /var/lib/docker, and what to log about it.
type dindDataRoot struct {
	// state is spec.DindStateSlot or spec.DindStateEphemeral.
	state string
	// reason is the fallback reason when state is ephemeral.
	reason string
	// volume backs the sidecar's data root.
	volume string

	// Slot only.
	index   int
	leaseID string
	scrub   time.Duration
	summary *spec.DindSlotSummary
	// actions are provider-side steps, added to the helper's own.
	actions []string
	// trust is the trust request for the runner, when the trust check is on.
	trust *slotTrust
}

func (r dindDataRoot) isSlot() bool { return r.state == spec.DindStateSlot }

// slotLease is a slot this allocation holds by its lease container.
type slotLease struct {
	volume  string
	index   int
	leaseID string
	// labels are the identity labels the slot was ensured with.
	labels map[string]string
	// marker is the slot's untrusted marker found at lease: the scrub wipes the slot.
	marker slotMarker
	// trusted is true when the lease found and consumed the slot's trusted record.
	trusted bool
}

// untrusted reports whether the scrub must wipe the slot: a marker was found, or the
// trust check is on and no trusted record proves the last job attested trust.
func (l *slotLease) untrusted(trustEnforced bool) bool {
	return l.marker.present || (trustEnforced && !l.trusted)
}

// prepareDindDataRoot decides the sidecar's data root: a leased and scrubbed slot when
// the allocation is eligible and one is free, else a fresh per-job dind-state volume
// (ADR-006). Only creating that per-job volume can fail the create; every slot problem
// falls back. It logs one line per DinD create. The dind image must be present.
func (p *Provider) prepareDindDataRoot(ctx context.Context, req slotRequest) (dindDataRoot, error) {
	root := p.planDindSlot(ctx, req)
	if !root.isSlot() {
		if err := p.topo.CreateDindStateVolume(ctx, req.identity, req.nonce); err != nil {
			return dindDataRoot{}, err
		}
		root.volume = spec.DindStateVolumeName(req.identity.InstanceName, req.nonce)
	}
	logDindDataRoot(ctx, req, root)
	return root, nil
}

// slotIneligibleReason returns why req cannot use a slot, or "" when it can. A pool
// whose opt-in ValidatePoolInfo would reject falls back here instead of failing, so
// turning the ceiling off is a safe rollback.
func (p *Provider) slotIneligibleReason(ctx context.Context, req slotRequest) string {
	if !req.optedIn {
		return slotReasonNotOptedIn
	}
	var reason string
	switch {
	case !p.cfg.DindCache.Enabled:
		reason = slotReasonCeilingOff
	case req.dindMode != config.DindModePrivilegedSidecar:
		reason = slotReasonDindMode
	case spec.DetectCacheEntityScope(req.bootstrap.RepoURL) != spec.CacheScopeRepo:
		reason = slotReasonEntityScope
	case req.bootstrap.PoolID == "":
		reason = slotReasonNoPoolID
	default:
		return ""
	}
	slog.InfoContext(ctx, "CreateInstance: pool opted into the DinD image cache but this allocation is not eligible; using a per-job data root",
		"instance", req.identity.InstanceName, "fallback_reason", reason, "dind_mode", req.dindMode)
	return reason
}

// planDindSlot leases and scrubs a slot, or returns an ephemeral decision with a
// reason. A quarantined slot is skipped for the next index.
func (p *Provider) planDindSlot(ctx context.Context, req slotRequest) dindDataRoot {
	if reason := p.slotIneligibleReason(ctx, req); reason != "" {
		return ephemeralRoot(reason)
	}
	for start := 0; start < p.cfg.DindCache.SlotsPerPool; {
		lease, leaseReason := p.leaseSlot(ctx, req, start)
		if lease == nil {
			if leaseReason == slotReasonAllLeased && start > 0 {
				leaseReason = slotReasonQuarantined
			}
			return ephemeralRoot(leaseReason)
		}
		root, next := p.scrubLeasedSlot(ctx, req, lease)
		if !next {
			if root.isSlot() {
				root = p.applySlotTrust(ctx, req, lease, root)
			}
			return root
		}
		start = lease.index + 1
	}
	return ephemeralRoot(slotReasonQuarantined)
}

func ephemeralRoot(reason string) dindDataRoot {
	return dindDataRoot{state: spec.DindStateEphemeral, reason: reason}
}

// slotIdentity returns the identity of index n of req's key.
func (p *Provider) slotIdentity(req slotRequest, n int) spec.DindSlotIdentity {
	return spec.DindSlotIdentity{
		ControllerID:  p.controllerID,
		RepoKey:       spec.RepoKey(req.bootstrap.RepoURL),
		RepoURLDigest: spec.RepoURLDigest(req.bootstrap.RepoURL),
		PoolKey:       spec.DindPoolKey(req.bootstrap.PoolID, req.storageDriver, req.dindMode),
		StorageDriver: req.storageDriver,
		DindMode:      req.dindMode,
		Index:         n,
	}
}

// leaseSlot ensures the slot volumes of req's key from index start on and leases the
// first one whose lease name is free (ADR-006, Lease). It returns nil and a fallback
// reason when no slot can be used.
func (p *Provider) leaseSlot(ctx context.Context, req slotRequest, start int) (*slotLease, string) {
	now := time.Now()
	for n := start; n < p.cfg.DindCache.SlotsPerPool; n++ {
		id := p.slotIdentity(req, n)
		preferred := spec.DindSlotVolumeName(id.RepoKey, id.PoolKey, n)
		if err := spec.ValidateDerivedName("DinD slot volume", preferred); err != nil {
			slog.WarnContext(ctx, "CreateInstance: DinD slot name is invalid; using a per-job data root", "instance", req.identity.InstanceName, "error", err)
			return nil, slotReasonVolume
		}
		labels := id.Labels(now)
		res, err := p.topo.EnsureCacheVolume(ctx, preferred, labels)
		if err != nil {
			slog.WarnContext(ctx, "CreateInstance: could not ensure a DinD slot volume; using a per-job data root",
				"instance", req.identity.InstanceName, "dind_slot", preferred, "error", err)
			return nil, slotReasonVolume
		}
		leaseLabels := req.identity.ContainerLabels(spec.RoleDindSlotLease, now)
		leaseLabels[spec.LabelCreateNonce] = req.nonce
		leaseLabels[spec.LabelDindSlot] = res.Name
		leaseID, won, err := p.topo.CreateSlotLease(ctx, spec.DindSlotLeaseName(res.Name), p.cfg.DindImage, leaseLabels, res.Name)
		if err != nil {
			slog.WarnContext(ctx, "CreateInstance: could not lease a DinD slot; using a per-job data root",
				"instance", req.identity.InstanceName, "dind_slot", res.Name, "error", err)
			return nil, slotReasonLeaseError
		}
		if !won {
			continue
		}
		lease := &slotLease{volume: res.Name, index: n, leaseID: leaseID, labels: labels}
		if reason := p.validateLeasedSlot(ctx, req, lease); reason != "" {
			p.releaseLease(ctx, lease.leaseID, lease.volume)
			return nil, reason
		}
		lease.marker = p.leasedSlotMarker(ctx, req, lease.volume)
		trusted, reason := p.consumeTrustedRecord(ctx, req, lease.volume)
		if reason != "" {
			p.releaseLease(ctx, lease.leaseID, lease.volume)
			return nil, reason
		}
		lease.trusted = trusted
		return lease, ""
	}
	slog.InfoContext(ctx, "CreateInstance: every DinD slot of this key is leased; using a per-job data root",
		"instance", req.identity.InstanceName, "repo_key", spec.RepoKey(req.bootstrap.RepoURL),
		"pool_key", spec.DindPoolKey(req.bootstrap.PoolID, req.storageDriver, req.dindMode),
		"slots_per_pool", p.cfg.DindCache.SlotsPerPool)
	return nil, slotReasonAllLeased
}

// validateLeasedSlot revalidates the pinned slot's identity and checks that the lease
// is its only reference. It returns a fallback reason, or "".
func (p *Provider) validateLeasedSlot(ctx context.Context, req slotRequest, lease *slotLease) string {
	v, err := p.cli.VolumeInspect(ctx, lease.volume)
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: leased DinD slot could not be re-inspected; using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", err)
		return slotReasonIdentity
	}
	verr := spec.ValidateAdoptedCacheVolume(lease.volume, v.Labels, lease.labels)
	if verr == nil {
		verr = spec.ValidateCacheVolumeKind(v.Labels)
	}
	if verr != nil {
		slog.WarnContext(ctx, "CreateInstance: leased DinD slot is not our validated slot; leaving it in place and using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", verr)
		return slotReasonIdentity
	}
	others, err := p.topo.OtherSlotReferences(ctx, lease.volume, lease.leaseID)
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: DinD slot reference check failed; using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", err)
		return slotReasonRefCheck
	}
	if len(others) > 0 {
		slog.WarnContext(ctx, "CreateInstance: a DinD slot is referenced by a container other than its lease (the one-daemon-per-data-root invariant was broken out of band); releasing the lease and using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", lease.volume, "referenced_by", strings.Join(others, ","))
		return slotReasonReferenced
	}
	return ""
}

// leasedSlotMarker looks up a leased slot's untrusted marker. A failed lookup counts
// as a marker, so the slot is wiped rather than trusted.
func (p *Provider) leasedSlotMarker(ctx context.Context, req slotRequest, volume string) slotMarker {
	m, err := p.findSlotMarker(ctx, volume)
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: could not look up the DinD slot's untrusted marker; wiping the slot",
			"instance", req.identity.InstanceName, "dind_slot", volume, "error", err)
		return slotMarker{present: true}
	}
	return m
}

// releaseLease removes a lease. Callers release only when no daemon can run on the
// slot: before any helper started, or after its removal was confirmed.
func (p *Provider) releaseLease(ctx context.Context, leaseID, volume string) {
	if err := p.topo.RemoveSlotContainer(ctx, leaseID); err != nil {
		slog.WarnContext(ctx, "CreateInstance: failed to release a DinD slot lease; the allocation's teardown releases it",
			"dind_slot", volume, "error", err)
	}
}

// clearSlotAttempts marks the slot clean once the create succeeded, so the next lease
// does not wipe it. A failure only costs one wipe at the next lease.
func (p *Provider) clearSlotAttempts(ctx context.Context, sidecarID string, root dindDataRoot, instanceName string) {
	if !root.isSlot() {
		return
	}
	execCtx, cancel := context.WithTimeout(ctx, clearAttemptsTimeout)
	defer cancel()
	_, code, err := p.cli.ExecOutput(execCtx, sidecarID, spec.DindSlotClearAttemptsCmd)
	if err == nil && code != 0 {
		err = fmt.Errorf("exit code %d", code)
	}
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: could not mark the DinD slot clean; the next lease wipes it once",
			"instance", instanceName, "dind_slot", root.volume, "error", err)
	}
}

// logDindDataRoot writes the one log line per DinD create (ADR-006, IO impact and
// observability).
func logDindDataRoot(ctx context.Context, req slotRequest, root dindDataRoot) {
	attrs := []any{
		"instance", req.identity.InstanceName,
		"dind_state", root.state,
		"dind_volume", root.volume,
	}
	if root.reason != "" {
		attrs = append(attrs, "fallback_reason", root.reason)
	}
	if root.isSlot() {
		attrs = append(attrs, "dind_slot", root.volume, "slot_index", root.index, "scrub_ms", root.scrub.Milliseconds(),
			"slot_trust_check", root.trust != nil)
	}
	if s := root.summary; s != nil {
		attrs = append(attrs,
			"images_before", s.ImagesBefore, "build_cache_before", s.BuildCacheBefore,
			"images_after", s.ImagesAfter, "build_cache_after", s.BuildCacheAfter,
			"free_bytes", s.FreeBytes, "engine", s.Engine)
	}
	actions := root.actions
	if root.summary != nil && root.summary.Actions != "" {
		actions = append([]string{root.summary.Actions}, actions...)
	}
	if len(actions) > 0 {
		attrs = append(attrs, "actions", strings.Join(actions, ","))
	}
	slog.InfoContext(ctx, "CreateInstance: DinD data root", attrs...)
}
