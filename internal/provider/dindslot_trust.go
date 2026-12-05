package provider

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Trusted refs for the DinD image cache (ADR-006, Amendments). Every job on a slot
// starts with a host-side "untrusted" marker for the slot, created before the job
// can run. Only a valid trusted attestation, read from the runner at DeleteInstance,
// removes it; anything else (no hook, a custom image, an unreadable file, a sweep or
// a rollback that never reads it) leaves it, and the next lease wipes the slot. The
// marker is outside every job's reach, unlike a flag inside the slot, which a
// privileged sidecar's job can write.
//
// The attestation is signed with a per-job HMAC key the marker holds, over the
// instance, its create nonce and the verdict, and a request the hook did not delete
// voids it. Job code that runs before the hook, on an image without it, or with the
// sidecar's privileges can still read the key and sign; this is defense in depth.

// slotReasonTrustMarker is the fallback reason when the marker cannot be created.
const slotReasonTrustMarker = "trust_marker_failed"

// Untrusted reasons the provider adds to the hook's own (spec.ParseSlotTrustAttestation).
const (
	trustReasonNoRunner          = "no_runner"
	trustReasonHookNotRun        = "hook_not_run"
	trustReasonRequestUnreadable = "request_unreadable"
	trustReasonNoAttestation     = "no_attestation"
	trustReasonUnreadable        = "attestation_unreadable"
	trustReasonMalformed         = "attestation_malformed"
	trustReasonBadSignature      = "signature_mismatch"
	trustReasonMarkerNotOwned    = "marker_not_owned"
)

// slotTrust is the request CreateInstance delivers to the runner.
type slotTrust struct {
	key string
}

// slotMarker is the untrusted marker found for a slot.
type slotMarker struct {
	// present is true when any container holds the marker name.
	present bool
	// id is set only when the marker is ours to remove.
	id string
	// key is the HMAC key an owned marker's job signs with.
	key string
}

// findSlotMarker looks up the untrusted marker of volume. A container squatting the
// name that is not our marker still counts as present, so the slot is wiped, but it is
// never removed.
func (p *Provider) findSlotMarker(ctx context.Context, volume string) (slotMarker, error) {
	c, err := p.cli.ContainerInspect(ctx, spec.DindSlotUntrustedName(volume))
	if cerrdefs.IsNotFound(err) {
		return slotMarker{}, nil
	}
	if err != nil {
		return slotMarker{}, fmt.Errorf("failed to inspect the untrusted marker of %s: %w", volume, err)
	}
	m := slotMarker{present: true}
	var labels map[string]string
	if c.Config != nil {
		labels = c.Config.Labels
	}
	if labels[spec.LabelManaged] == "true" && labels[spec.LabelControllerID] == p.controllerID &&
		labels[spec.LabelRole] == spec.RoleDindSlotUntrusted && labels[spec.LabelDindSlot] == volume {
		m.id = c.ID
		m.key = labels[spec.LabelSlotTrustKey]
	}
	return m, nil
}

// removeSlotMarker removes an owned marker by ID, with the anonymous volume Docker gave
// it for the dind image's VOLUME /var/lib/docker; a marker is created for every cached
// job, so a kept volume would pile up on the host.
func (p *Provider) removeSlotMarker(ctx context.Context, m slotMarker) error {
	if m.id == "" {
		return nil
	}
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := p.cli.ContainerRemove(rmCtx, m.id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("failed to remove the untrusted marker %s: %w", m.id, err)
	}
	return nil
}

// markSlotUntrusted creates the slot's marker with a fresh HMAC key and returns the
// key for the runner. Its labels carry no instance-name, so no teardown matches it.
func (p *Provider) markSlotUntrusted(ctx context.Context, volume string) (*slotTrust, error) {
	key, err := spec.NewSlotTrustKey()
	if err != nil {
		return nil, err
	}
	labels := p.ownedHelperLabels(spec.RoleDindSlotUntrusted)
	labels[spec.LabelDindSlot] = volume
	labels[spec.LabelSlotTrustKey] = key
	cfg, host := spec.BuildStampContainer(p.cfg.DindImage, labels)
	name := spec.DindSlotUntrustedName(volume)
	if _, err := p.cli.ContainerCreate(ctx, cfg, host, nil, nil, name); err != nil {
		return nil, fmt.Errorf("failed to create the untrusted marker %s: %w", name, err)
	}
	return &slotTrust{key: key}, nil
}

// clearSlotMarker removes the slot's marker after its data root was wiped, so the next
// lease does not wipe it again. A failure costs one more wipe.
func (p *Provider) clearSlotMarker(ctx context.Context, volume string) {
	m, err := p.findSlotMarker(ctx, volume)
	if err == nil {
		err = p.removeSlotMarker(ctx, m)
	}
	if err != nil {
		slog.WarnContext(ctx, "DinD slot: could not clear the untrusted marker of a wiped slot; its next lease wipes it again",
			"dind_slot", volume, "error", err)
	}
}

// applySlotTrust runs after a slot was leased and scrubbed. A marker found at lease
// made the scrub wipe the slot, so it is removed; with the trust check on, a new one
// is created for this job. If that fails, the create falls back to a per-job data root.
func (p *Provider) applySlotTrust(ctx context.Context, req slotRequest, lease *slotLease, root dindDataRoot) dindDataRoot {
	if lease.marker.present {
		if err := p.removeSlotMarker(ctx, lease.marker); err != nil {
			slog.WarnContext(ctx, "CreateInstance: could not clear the untrusted marker of a wiped DinD slot",
				"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", err)
		} else if lease.marker.id != "" {
			root.actions = append(root.actions, "untrusted_marker_cleared")
		}
	}
	if !p.cfg.DindCache.TrustEnforced() {
		return root
	}
	trust, err := p.markSlotUntrusted(ctx, lease.volume)
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: could not mark the DinD slot untrusted for this job; releasing it and using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", err)
		p.releaseLease(ctx, lease.leaseID, lease.volume)
		return ephemeralRoot(slotReasonTrustMarker)
	}
	root.trust = trust
	return root
}

// deliverSlotTrustRequest writes the trust request to the runner's writable layer when
// the allocation runs on a slot under the trust check. A failure only logs: the hook
// then finds no request, nothing is attested, and the slot is wiped at its next lease.
func (p *Provider) deliverSlotTrustRequest(ctx context.Context, runnerID string, root dindDataRoot, instance, nonce string) {
	if root.trust == nil {
		return
	}
	dc := p.cfg.DindCache
	body := spec.BuildSlotTrustRequest(spec.SlotTrustRequest{
		Key: root.trust.key, Instance: instance, Nonce: nonce,
		Events: dc.TrustedEvents, UntrustedActors: dc.UntrustedActors,
	})
	archive, err := metadata.TarArchive([]metadata.CredentialFileContent{{Name: spec.SlotTrustRequestEntry, Bytes: body}})
	if err == nil {
		var code int
		code, err = p.cli.ExecStream(ctx, runnerID, spec.SlotTrustDeliverCmd, archive)
		if err == nil && code != 0 {
			err = fmt.Errorf("exec exited with code %d", code)
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: could not deliver the DinD slot trust request; the slot is wiped before its next job",
			"instance", instance, "dind_slot", root.volume, "error", err)
	}
}

// settleSlotTrust reads, before DeleteInstance tears instanceName down, the trust
// attestation of each of its slot sidecars' runners, and removes the slot's marker
// when the attestation is valid. It is best-effort and never fails the delete: any
// failure leaves the marker, and the slot is wiped at its next lease.
func (p *Provider) settleSlotTrust(ctx context.Context, instanceName string) {
	f := filters.NewArgs(
		filters.Arg("label", spec.LabelManaged+"=true"),
		filters.Arg("label", spec.LabelControllerID+"="+p.controllerID),
		filters.Arg("label", spec.LabelInstanceName+"="+instanceName),
	)
	list, err := p.cli.ContainerList(ctx, container.ListOptions{All: true, Filters: f})
	if err != nil {
		slog.WarnContext(ctx, "teardown: could not list the allocation for the DinD slot trust check; its slot is wiped at the next lease",
			"instance", instanceName, "error", err)
		return
	}
	runners := map[string]string{} // create-nonce -> runner ID
	for _, c := range list {
		if c.Labels[spec.LabelRole] == spec.RoleRunner {
			runners[c.Labels[spec.LabelCreateNonce]] = c.ID
		}
	}
	for _, c := range list {
		if c.Labels[spec.LabelRole] != spec.RoleDind || c.Labels[spec.LabelDindState] != spec.DindStateSlot || c.Labels[spec.LabelDindSlot] == "" {
			continue
		}
		nonce := c.Labels[spec.LabelCreateNonce]
		p.settleOneSlot(ctx, attestedRunner{instance: instanceName, nonce: nonce, id: runners[nonce]}, c.Labels[spec.LabelDindSlot])
	}
}

// attestedRunner is the runner whose attestation a slot's trust depends on.
type attestedRunner struct {
	instance, nonce, id string
}

// settleOneSlot checks one runner's attestation against its slot's marker.
func (p *Provider) settleOneSlot(ctx context.Context, r attestedRunner, volume string) {
	m, err := p.findSlotMarker(ctx, volume)
	if err != nil || !m.present {
		if err != nil {
			slog.WarnContext(ctx, "teardown: DinD slot trust check failed", "instance", r.instance, "dind_slot", volume, "error", err)
		}
		return // no marker: the trust check was off for this job
	}
	verdict, reason := "untrusted", trustReasonMarkerNotOwned
	if m.id != "" {
		verdict, reason = p.attestationVerdict(ctx, r, m.key)
	}
	attrs := []any{"instance", r.instance, "dind_slot", volume, "slot_trust", verdict, "slot_trust_reason", reason}
	if verdict != spec.SlotTrustTrusted {
		slog.InfoContext(ctx, "teardown: DinD slot trust: not attested as trusted; the slot is wiped before its next job", attrs...)
		return
	}
	if err := p.removeSlotMarker(ctx, m); err != nil {
		slog.WarnContext(ctx, "teardown: DinD slot trust: attested as trusted, but the marker could not be removed; the slot is wiped before its next job",
			append(attrs, "error", err)...)
		return
	}
	slog.InfoContext(ctx, "teardown: DinD slot trust: attested as trusted; the slot keeps its state", attrs...)
}

// attestationVerdict checks a runner's attestation. It returns "trusted" and
// "trusted", or "untrusted" and why. A request the hook did not delete voids any
// attestation, since only job code could have written one then.
func (p *Provider) attestationVerdict(ctx context.Context, r attestedRunner, key string) (string, string) {
	if r.id == "" {
		return "untrusted", trustReasonNoRunner
	}
	if _, err := p.readRunnerFile(ctx, r.id, spec.SlotTrustRequestPath); err == nil {
		return "untrusted", trustReasonHookNotRun
	} else if !cerrdefs.IsNotFound(err) {
		slog.WarnContext(ctx, "teardown: could not check the DinD slot trust request", "container_id", r.id, "error", err)
		return "untrusted", trustReasonRequestUnreadable
	}
	b, err := p.readRunnerFile(ctx, r.id, spec.SlotTrustAttestationPath)
	if cerrdefs.IsNotFound(err) {
		return "untrusted", trustReasonNoAttestation
	}
	if err != nil {
		slog.WarnContext(ctx, "teardown: could not read the DinD slot trust attestation", "container_id", r.id, "error", err)
		return "untrusted", trustReasonUnreadable
	}
	a, err := spec.ParseSlotTrustAttestation(b)
	if err != nil {
		return "untrusted", trustReasonMalformed
	}
	if a.Verdict != spec.SlotTrustTrusted {
		return "untrusted", a.Reason
	}
	if !a.TrustedFor(key, r.instance, r.nonce) {
		return "untrusted", trustReasonBadSignature
	}
	return spec.SlotTrustTrusted, spec.SlotTrustTrusted
}

// readRunnerFile reads one regular file from a runner through the archive API, which
// works on the stopped runner an ephemeral job leaves. It reads at most
// spec.SlotTrustMaxBytes+1 bytes, so an oversized file fails the parse. A missing
// file is a cerrdefs.IsNotFound error.
func (p *Provider) readRunnerFile(ctx context.Context, runnerID, path string) ([]byte, error) {
	rc, _, err := p.cli.CopyFromContainer(ctx, runnerID, path)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	hdr, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("failed to read the archive of %s: %w", path, err)
	}
	if hdr.Typeflag != tar.TypeReg {
		return nil, errors.New(path + " is not a regular file")
	}
	return io.ReadAll(io.LimitReader(tr, spec.SlotTrustMaxBytes+1))
}
