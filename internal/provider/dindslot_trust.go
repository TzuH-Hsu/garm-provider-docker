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

// slotReasonTrustMarker is the fallback reason when the marker cannot be created.
const slotReasonTrustMarker = "trust_marker_failed"

// Untrusted reasons the provider adds to the hook's own (spec.ParseSlotTrustAttestation).
const (
	trustReasonNoRunner       = "no_runner"
	trustReasonNoAttestation  = "no_attestation"
	trustReasonUnreadable     = "attestation_unreadable"
	trustReasonMalformed      = "attestation_malformed"
	trustReasonTokenMismatch  = "token_mismatch"
	trustReasonMarkerNotOwned = "marker_not_owned"
)

// slotTrust is the request CreateInstance delivers with the credentials.
type slotTrust struct {
	token string
}

// slotMarker is the untrusted marker found for a slot at lease time.
type slotMarker struct {
	// present is true when any container holds the marker name.
	present bool
	// id is set only when the marker is ours to remove.
	id string
	// digest is the token digest an owned marker waits for.
	digest string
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
		m.digest = labels[spec.LabelSlotTrustDigest]
	}
	return m, nil
}

// removeSlotMarker removes an owned marker by ID.
func (p *Provider) removeSlotMarker(ctx context.Context, m slotMarker) error {
	if m.id == "" {
		return nil
	}
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := p.cli.ContainerRemove(rmCtx, m.id, container.RemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("failed to remove the untrusted marker %s: %w", m.id, err)
	}
	return nil
}

// markSlotUntrusted creates the slot's marker with a fresh token's digest and returns
// the token for the runner. Its labels carry no instance-name, so no teardown matches it.
func (p *Provider) markSlotUntrusted(ctx context.Context, volume string) (*slotTrust, error) {
	token, digest, err := spec.NewSlotTrustToken()
	if err != nil {
		return nil, err
	}
	labels := p.ownedHelperLabels(spec.RoleDindSlotUntrusted)
	labels[spec.LabelDindSlot] = volume
	labels[spec.LabelSlotTrustDigest] = digest
	cfg, host := spec.BuildStampContainer(p.cfg.DindImage, labels)
	name := spec.DindSlotUntrustedName(volume)
	if _, err := p.cli.ContainerCreate(ctx, cfg, host, nil, nil, name); err != nil {
		return nil, fmt.Errorf("failed to create the untrusted marker %s: %w", name, err)
	}
	return &slotTrust{token: token}, nil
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

// withSlotTrustRequest adds the trust request to the credential files, before the
// ready marker, when the allocation runs on a slot under the trust check.
func (p *Provider) withSlotTrustRequest(files []metadata.CredentialFileContent, root dindDataRoot) []metadata.CredentialFileContent {
	if root.trust == nil {
		return files
	}
	dc := p.cfg.DindCache
	req := metadata.CredentialFileContent{
		Name:  spec.SlotTrustRequestFile,
		Bytes: spec.BuildSlotTrustRequest(root.trust.token, dc.TrustedEvents, dc.UntrustedActors),
	}
	return append(append([]metadata.CredentialFileContent(nil), files...), req)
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
		p.settleOneSlot(ctx, instanceName, c.Labels[spec.LabelDindSlot], runners[c.Labels[spec.LabelCreateNonce]])
	}
}

// settleOneSlot checks one runner's attestation against its slot's marker.
func (p *Provider) settleOneSlot(ctx context.Context, instanceName, volume, runnerID string) {
	m, err := p.findSlotMarker(ctx, volume)
	if err != nil || !m.present {
		if err != nil {
			slog.WarnContext(ctx, "teardown: DinD slot trust check failed", "instance", instanceName, "dind_slot", volume, "error", err)
		}
		return // no marker: the trust check was off for this job
	}
	verdict, reason := "untrusted", trustReasonMarkerNotOwned
	if m.id != "" {
		verdict, reason = p.attestationVerdict(ctx, runnerID, m.digest)
	}
	attrs := []any{"instance", instanceName, "dind_slot", volume, "slot_trust", verdict, "slot_trust_reason", reason}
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

// attestationVerdict reads and checks a runner's attestation. It returns "trusted" and
// "trusted", or "untrusted" and why.
func (p *Provider) attestationVerdict(ctx context.Context, runnerID, digest string) (string, string) {
	if runnerID == "" {
		return "untrusted", trustReasonNoRunner
	}
	b, err := p.readAttestation(ctx, runnerID)
	if cerrdefs.IsNotFound(err) {
		return "untrusted", trustReasonNoAttestation
	}
	if err != nil {
		slog.WarnContext(ctx, "teardown: could not read the DinD slot trust attestation", "container_id", runnerID, "error", err)
		return "untrusted", trustReasonUnreadable
	}
	a, err := spec.ParseSlotTrustAttestation(b)
	if err != nil {
		return "untrusted", trustReasonMalformed
	}
	if a.Verdict != spec.SlotTrustTrusted {
		return "untrusted", a.Reason
	}
	if !a.TrustedFor(digest) {
		return "untrusted", trustReasonTokenMismatch
	}
	return spec.SlotTrustTrusted, spec.SlotTrustTrusted
}

// readAttestation reads the attestation file through the archive API, which works on
// the stopped runner an ephemeral job leaves. It reads one regular file, at most
// spec.SlotTrustAttestationMaxBytes+1 bytes, so an oversized file fails the parse.
func (p *Provider) readAttestation(ctx context.Context, runnerID string) ([]byte, error) {
	rc, _, err := p.cli.CopyFromContainer(ctx, runnerID, spec.SlotTrustAttestationPath)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	hdr, err := tr.Next()
	if err != nil {
		return nil, fmt.Errorf("failed to read the attestation archive: %w", err)
	}
	if hdr.Typeflag != tar.TypeReg {
		return nil, errors.New("the attestation is not a regular file")
	}
	return io.ReadAll(io.LimitReader(tr, spec.SlotTrustAttestationMaxBytes+1))
}
