package provider

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const (
	// slotHelperWaitSlack is how much longer than the in-script timeout the provider
	// waits for a slot helper, so the helper's own SIGKILL ends it first.
	slotHelperWaitSlack = 30 * time.Second

	// slotHelperLogLimit bounds how much helper output is read for the summary.
	slotHelperLogLimit = 64 << 10
)

// errSlotHelperNotRemoved means a slot helper could not be confirmed removed, so a
// daemon may still run on the slot and its lease must stay until teardown.
var errSlotHelperNotRemoved = errors.New("slot helper could not be removed")

// slotHelperResult is what one slot helper run reported.
type slotHelperResult struct {
	code    int
	summary *spec.DindSlotSummary
}

// slotHelperSpec returns the helper spec for mode on volume, with the [dind_cache]
// limits.
func (p *Provider) slotHelperSpec(volume, storageDriver string, mode spec.DindSlotHelperMode, labels map[string]string, allowDelete bool) spec.DindSlotHelperSpec {
	dc := p.cfg.DindCache
	return spec.DindSlotHelperSpec{
		Image:          p.cfg.DindImage,
		Labels:         labels,
		SlotVolume:     volume,
		Mode:           mode,
		StorageDriver:  storageDriver,
		Retain:         dc.Retain,
		MaxBytes:       int64(dc.MaxSizeGiB) * bytesPerGiB,
		MinFreeBytes:   int64(dc.MinFreeGiB) * bytesPerGiB,
		AllowDelete:    allowDelete,
		TimeoutSeconds: dc.ScrubTimeoutSeconds,
	}
}

// runSlotHelper runs one slot helper to completion and removes it. An error wrapping
// errSlotHelperNotRemoved means the removal failed; any other error, or a non-zero
// code, means the helper did not finish its work.
func (p *Provider) runSlotHelper(ctx context.Context, s spec.DindSlotHelperSpec, name string) (slotHelperResult, error) {
	cfg, hostCfg, err := spec.BuildDindSlotHelperContainer(s)
	if err != nil {
		return slotHelperResult{}, err
	}
	created, err := p.cli.ContainerCreate(ctx, cfg, hostCfg, nil, nil, name)
	if err != nil {
		createErr := fmt.Errorf("failed to create slot helper %q: %w", name, err)
		// The daemon may have recorded it despite the error: remove by name.
		if rerr := p.removeSlotHelper(ctx, name); rerr != nil {
			return slotHelperResult{}, errors.Join(createErr, rerr)
		}
		return slotHelperResult{}, createErr
	}
	res, runErr := p.waitSlotHelper(ctx, created.ID, name, time.Duration(s.TimeoutSeconds)*time.Second+slotHelperWaitSlack)
	if rerr := p.removeSlotHelper(ctx, created.ID); rerr != nil {
		return res, errors.Join(runErr, rerr)
	}
	return res, runErr
}

// waitSlotHelper starts a created helper, waits for it within timeout and reads its
// summary.
func (p *Provider) waitSlotHelper(ctx context.Context, id, name string, timeout time.Duration) (slotHelperResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := p.cli.ContainerStart(runCtx, id, container.StartOptions{}); err != nil {
		return slotHelperResult{}, fmt.Errorf("failed to start slot helper %q: %w", name, err)
	}
	statusCh, errCh := p.cli.ContainerWait(runCtx, id, container.WaitConditionNotRunning)
	var res slotHelperResult
	select {
	case werr := <-errCh:
		return slotHelperResult{}, fmt.Errorf("failed to wait for slot helper %q: %w", name, werr)
	case resp := <-statusCh:
		res.code = int(resp.StatusCode)
		if resp.Error != nil {
			return res, fmt.Errorf("slot helper %q reported a daemon error: %s", name, resp.Error.Message)
		}
	case <-runCtx.Done():
		return slotHelperResult{}, fmt.Errorf("slot helper %q did not complete in time: %w", name, runCtx.Err())
	}
	out, err := p.readHelperOutput(ctx, id)
	if err != nil {
		slog.WarnContext(ctx, "DinD slot: could not read the slot helper's summary", "container_name", name, "error", err)
		return res, nil
	}
	if sum, err := spec.ParseDindSlotSummary(out); err == nil {
		res.summary = &sum
	}
	return res, nil
}

// readHelperOutput reads at most slotHelperLogLimit bytes of a helper's output.
func (p *Provider) readHelperOutput(ctx context.Context, id string) (string, error) {
	rc, err := p.cli.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return "", fmt.Errorf("failed to open helper logs: %w", err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := stdcopy.StdCopy(&buf, &buf, &io.LimitedReader{R: rc, N: slotHelperLogLimit}); err != nil {
		return "", fmt.Errorf("failed to read helper logs: %w", err)
	}
	return buf.String(), nil
}

// removeSlotHelper force-removes a helper by ID or name under a detached context, with
// any anonymous volume the dind image's VOLUME gave it. The slot it mounts is named,
// so it stays.
func (p *Provider) removeSlotHelper(ctx context.Context, ref string) error {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := p.cli.ContainerRemove(rmCtx, ref, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %s: %w", errSlotHelperNotRemoved, ref, err)
	}
	return nil
}

// allocHelperLabels returns a create-time slot helper's labels: job-scoped, with the
// create nonce, so a rollback, the teardown and the orphan sweep remove it before the
// lease (ADR-006, Lease).
func allocHelperLabels(req slotRequest, volume string) map[string]string {
	labels := req.identity.ContainerLabels(spec.RoleCacheHelper, time.Now())
	labels[spec.LabelCreateNonce] = req.nonce
	labels[spec.LabelDindSlot] = volume
	return labels
}

// scrubLeasedSlot runs the scrub helper on a leased slot (ADR-006, Scrub at lease).
// next=true means the slot is quarantined and released, so the caller tries the next
// index. Every other failure falls back to a per-job data root.
func (p *Provider) scrubLeasedSlot(ctx context.Context, req slotRequest, lease *slotLease) (dindDataRoot, bool) {
	guard := p.acquirePruneGuard(ctx)
	defer guard.release(ctx, p)

	start := time.Now()
	s := p.slotHelperSpec(lease.volume, req.storageDriver, spec.DindSlotModeScrub, allocHelperLabels(req, lease.volume), guard.held())
	s.Untrusted = lease.untrusted(p.cfg.DindCache.TrustEnforced())
	res, err := p.runSlotHelper(ctx, s, "garm-dind-scrub-"+req.nonce)
	root := dindDataRoot{state: spec.DindStateSlot, volume: lease.volume, index: lease.index, leaseID: lease.leaseID, summary: res.summary}
	root.scrub = time.Since(start)
	if errors.Is(err, errSlotHelperNotRemoved) {
		return p.keepLeaseFallback(ctx, req, lease, err), false
	}
	if err == nil {
		switch res.code {
		case spec.DindSlotExitOK:
			if res.summary != nil && res.summary.LowFree == 1 && guard.held() {
				root.actions = append(root.actions, p.wipeLargestIdleSlot(ctx, lease.volume, lowFreeWipeDeadline(req.began))...)
			}
			return root, false
		case spec.DindSlotExitQuarantined:
			slog.WarnContext(ctx, "CreateInstance: DinD slot is quarantined after two failed creates in a row; trying the next slot. The idle GC or an operator clears it",
				"instance", req.identity.InstanceName, "dind_slot", lease.volume)
			p.releaseLease(ctx, lease.leaseID, lease.volume)
			return dindDataRoot{}, true
		case spec.DindSlotExitDeleteDeferred:
			p.releaseLease(ctx, lease.leaseID, lease.volume)
			return ephemeralRoot(slotReasonDeferred), false
		}
	}
	slog.WarnContext(ctx, "CreateInstance: DinD slot scrub failed; wiping the slot",
		"instance", req.identity.InstanceName, "dind_slot", lease.volume, "exit_code", res.code, "error", err)
	return p.wipeAfterFailedScrub(ctx, req, lease, guard, root, start), false
}

// wipeAfterFailedScrub empties the slot with a second helper so the create can still
// use it. It needs the burst guard; without it, or if the wipe fails too, the create
// falls back to a per-job data root.
func (p *Provider) wipeAfterFailedScrub(ctx context.Context, req slotRequest, lease *slotLease, guard *pruneGuard, root dindDataRoot, start time.Time) dindDataRoot {
	if !guard.held() {
		p.releaseLease(ctx, lease.leaseID, lease.volume)
		return ephemeralRoot(slotReasonDeferred)
	}
	s := p.slotHelperSpec(lease.volume, req.storageDriver, spec.DindSlotModeWipe, allocHelperLabels(req, lease.volume), true)
	res, err := p.runSlotHelper(ctx, s, "garm-dind-wipe-"+req.nonce)
	if errors.Is(err, errSlotHelperNotRemoved) {
		return p.keepLeaseFallback(ctx, req, lease, err)
	}
	if err != nil || res.code != spec.DindSlotExitOK {
		slog.WarnContext(ctx, "CreateInstance: DinD slot wipe failed after a failed scrub; using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", lease.volume, "exit_code", res.code, "error", err)
		p.releaseLease(ctx, lease.leaseID, lease.volume)
		return ephemeralRoot(slotReasonScrubFailed)
	}
	root.summary = res.summary
	root.scrub = time.Since(start)
	root.actions = append(root.actions, "scrub_failed_wiped")
	return root
}

// keepLeaseFallback falls back to a per-job data root while keeping the lease: a
// helper that could not be removed may still run a daemon on the slot, so only the
// allocation's teardown, after it removes that helper, may release the lease.
func (p *Provider) keepLeaseFallback(ctx context.Context, req slotRequest, lease *slotLease, err error) dindDataRoot {
	slog.WarnContext(ctx, "CreateInstance: a DinD slot helper could not be removed; keeping the slot leased until teardown and using a per-job data root",
		"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", err)
	return ephemeralRoot(slotReasonHelperNotGone)
}
