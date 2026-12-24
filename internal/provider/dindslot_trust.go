package provider

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Trusted refs for the DinD image cache (ADR-006, Amendments). With the trust check
// on, a slot's state carries forward only when a host-side trusted record proves that
// the last job on the slot attested a trusted ref; anything missing, unreadable,
// foreign or failed means a wipe. Two never-started containers, both outside every
// job's reach (unlike a flag inside the slot, which a privileged sidecar's job can
// write), carry this:
//
//   - The untrusted marker is created at every lease, before the job can run, and
//     holds the job's HMAC key. A marker found at lease wipes the slot.
//   - The trusted record is created at DeleteInstance, after the marker was removed,
//     and only for a valid trusted attestation checked with the marker's key. Every
//     lease removes it, so each job must earn it again; a lease that finds none wipes
//     the slot.
//
// Removing either container out of band (docker container prune, docker system
// prune) only costs a wipe: a pruned marker leaves no key to check the attestation
// with, so no record is created, and a pruned record is simply absent.
//
// The attestation is signed with a per-job HMAC key the marker holds, over the
// instance, its create nonce and the verdict, and a request the hook did not delete
// voids it. Job code that runs before the hook, on an image without it, or with the
// sidecar's privileges can still read the key and sign; this is defense in depth.

// Fallback reasons of the trust check.
const (
	// slotReasonTrustMarker: the untrusted marker could not be created.
	slotReasonTrustMarker = "trust_marker_failed"
	// slotReasonTrustRecord: the trusted record could not be looked up or removed.
	// The slot is not used, so a record that may remain still describes its state.
	slotReasonTrustRecord = "trust_record_not_cleared"
)

// slotTrustTimeout bounds the whole trust check of a delete, so a slow daemon cannot
// hold up the teardown behind it. Running out costs a wipe, so it leaves room for a
// busy disk. It is a variable for tests.
var slotTrustTimeout = 10 * time.Second

// Provider-side lease actions of the trust check, logged with the scrub's own.
const (
	trustActionMarkerCleared  = "untrusted_marker_cleared"
	trustActionRecordConsumed = "trusted_record_consumed"
	trustActionNoRecord       = "no_trusted_record"
)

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
	trustReasonNoMarker          = "no_marker"
)

// slotTrust is the request CreateInstance delivers to the runner.
type slotTrust struct {
	key string
}

// slotMarker is a slot's untrusted marker or trusted record, as found on the host.
type slotMarker struct {
	// present is true when any container holds the name.
	present bool
	// id is set only when the container is ours to remove.
	id string
	// key is the HMAC key an owned untrusted marker's job signs with.
	key string
}

// owned reports whether the container found is ours.
func (m slotMarker) owned() bool { return m.id != "" }

// findSlotMarker looks up the untrusted marker of volume. A container squatting the
// name that is not our marker still counts as present, so the slot is wiped, but it is
// never removed.
func (p *Provider) findSlotMarker(ctx context.Context, volume string) (slotMarker, error) {
	m, labels, err := p.findSlotStamp(ctx, spec.DindSlotUntrustedName(volume), spec.RoleDindSlotUntrusted, volume)
	if err != nil {
		return slotMarker{}, fmt.Errorf("failed to inspect the untrusted marker of %s: %w", volume, err)
	}
	if m.owned() {
		m.key = labels[spec.LabelSlotTrustKey]
	}
	return m, nil
}

// findTrustedRecord looks up the trusted record of volume. A container squatting the
// name is present but not owned: it never counts as trusted and is never removed.
func (p *Provider) findTrustedRecord(ctx context.Context, volume string) (slotMarker, error) {
	m, _, err := p.findSlotStamp(ctx, spec.DindSlotTrustedName(volume), spec.RoleDindSlotTrusted, volume)
	if err != nil {
		return slotMarker{}, fmt.Errorf("failed to inspect the trusted record of %s: %w", volume, err)
	}
	return m, nil
}

// findSlotStamp inspects name and reports it owned only when its labels are exactly
// ours: managed, this controller, role and the slot volume. It returns the labels.
func (p *Provider) findSlotStamp(ctx context.Context, name, role, volume string) (slotMarker, map[string]string, error) {
	c, err := p.cli.ContainerInspect(ctx, name)
	if cerrdefs.IsNotFound(err) {
		return slotMarker{}, nil, nil
	}
	if err != nil {
		return slotMarker{}, nil, err
	}
	m := slotMarker{present: true}
	var labels map[string]string
	if c.Config != nil {
		labels = c.Config.Labels
	}
	if labels[spec.LabelManaged] == "true" && labels[spec.LabelControllerID] == p.controllerID &&
		labels[spec.LabelRole] == role && labels[spec.LabelDindSlot] == volume {
		m.id = c.ID
	}
	return m, labels, nil
}

// removeSlotMarker removes an owned marker or record by ID, never by name, with the
// anonymous volume Docker gave it for the dind image's VOLUME /var/lib/docker; one is
// created for every cached job, so a kept volume would pile up on the host.
func (p *Provider) removeSlotMarker(ctx context.Context, m slotMarker) error {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	return p.removeSlotMarkerWithin(rmCtx, m)
}

// removeSlotMarkerWithin is removeSlotMarker on the caller's own deadline.
func (p *Provider) removeSlotMarkerWithin(ctx context.Context, m slotMarker) error {
	if !m.owned() {
		return nil
	}
	if err := p.cli.ContainerRemove(ctx, m.id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("failed to remove %s: %w", m.id, err)
	}
	return nil
}

// createSlotStamp creates the never-started container name for volume, labelled as
// ours with role, the slot and extra. Its labels carry no instance-name, so no
// teardown or sweep matches it.
func (p *Provider) createSlotStamp(ctx context.Context, name, role, volume string, extra map[string]string) error {
	labels := p.ownedHelperLabels(role)
	maps.Copy(labels, extra)
	labels[spec.LabelDindSlot] = volume
	cfg, host := spec.BuildStampContainer(p.cfg.DindImage, labels)
	if _, err := p.cli.ContainerCreate(ctx, cfg, host, nil, nil, name); err != nil {
		return fmt.Errorf("failed to create %s: %w", name, err)
	}
	return nil
}

// markSlotUntrusted creates the slot's marker with a fresh HMAC key and returns the
// key for the runner.
func (p *Provider) markSlotUntrusted(ctx context.Context, volume string) (*slotTrust, error) {
	key, err := spec.NewSlotTrustKey()
	if err != nil {
		return nil, err
	}
	err = p.createSlotStamp(ctx, spec.DindSlotUntrustedName(volume), spec.RoleDindSlotUntrusted, volume,
		map[string]string{spec.LabelSlotTrustKey: key})
	if err != nil {
		return nil, fmt.Errorf("failed to create the untrusted marker: %w", err)
	}
	return &slotTrust{key: key}, nil
}

// markSlotTrusted creates the slot's trusted record.
func (p *Provider) markSlotTrusted(ctx context.Context, volume string) error {
	if err := p.createSlotStamp(ctx, spec.DindSlotTrustedName(volume), spec.RoleDindSlotTrusted, volume, nil); err != nil {
		return fmt.Errorf("failed to create the trusted record: %w", err)
	}
	return nil
}

// clearSlotTrust removes the slot's marker and trusted record after its data root was
// wiped: an empty slot has nothing left to distrust or to trust. A failure costs at
// most one more wipe.
func (p *Provider) clearSlotTrust(ctx context.Context, volume string) {
	m, err := p.findSlotMarker(ctx, volume)
	if err == nil {
		err = p.removeSlotMarker(ctx, m)
	}
	if err != nil {
		slog.WarnContext(ctx, "DinD slot: could not clear the untrusted marker of a wiped slot; its next lease wipes it again",
			"dind_slot", volume, "error", err)
	}
	r, err := p.findTrustedRecord(ctx, volume)
	if err == nil {
		err = p.removeSlotMarker(ctx, r)
	}
	if err != nil {
		slog.WarnContext(ctx, "DinD slot: could not clear the trusted record of a wiped slot", "dind_slot", volume, "error", err)
	}
}

// consumeTrustedRecord removes, at lease, the slot's trusted record whatever the trust
// setting, so a record never outlives the job that earned it (turning the check off
// and on again must not revive one). It reports whether an owned record was found and
// removed. A non-empty reason means the record could not be looked up or removed: the
// caller must not use the slot, so whatever record remains still describes the slot.
func (p *Provider) consumeTrustedRecord(ctx context.Context, req slotRequest, volume string) (trusted bool, reason string) {
	r, err := p.findTrustedRecord(ctx, volume)
	if err == nil && r.present && !r.owned() {
		slog.WarnContext(ctx, "CreateInstance: a container the provider does not own holds the DinD slot's trusted record name; ignoring it, so the slot counts as untrusted",
			"instance", req.identity.InstanceName, "dind_slot", volume, "container_name", spec.DindSlotTrustedName(volume))
		return false, ""
	}
	if err == nil {
		err = p.removeSlotMarker(ctx, r)
	}
	if err != nil {
		slog.WarnContext(ctx, "CreateInstance: could not consume the DinD slot's trusted record; releasing the slot and using a per-job data root",
			"instance", req.identity.InstanceName, "dind_slot", volume, "error", err)
		return false, slotReasonTrustRecord
	}
	return r.owned(), ""
}

// applySlotTrust runs after a slot was leased and scrubbed. A marker found at lease
// made the scrub wipe the slot, so it is removed; with the trust check on, a new one
// is created for this job. If that fails, the create falls back to a per-job data root.
func (p *Provider) applySlotTrust(ctx context.Context, req slotRequest, lease *slotLease, root dindDataRoot) dindDataRoot {
	if lease.marker.present {
		if err := p.removeSlotMarker(ctx, lease.marker); err != nil {
			slog.WarnContext(ctx, "CreateInstance: could not clear the untrusted marker of a wiped DinD slot",
				"instance", req.identity.InstanceName, "dind_slot", lease.volume, "error", err)
		} else if lease.marker.owned() {
			root.actions = append(root.actions, trustActionMarkerCleared)
		}
	}
	if lease.trusted {
		root.actions = append(root.actions, trustActionRecordConsumed)
	}
	if !p.cfg.DindCache.TrustEnforced() {
		return root
	}
	if !lease.trusted {
		root.actions = append(root.actions, trustActionNoRecord)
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
// attestation of each of its slot sidecars' runners, and for a valid one replaces the
// slot's marker with a trusted record. It is best-effort and never fails the delete:
// any failure, running past slotTrustTimeout included, leaves no record, and the slot is
// wiped at its next lease.
func (p *Provider) settleSlotTrust(ctx context.Context, instanceName string) {
	ctx, cancel := context.WithTimeout(ctx, slotTrustTimeout)
	defer cancel()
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

// settleOneSlot checks one runner's attestation against its slot's marker. Only a
// valid trusted attestation, checked with an owned marker's key, leads to a trusted
// record, created once the marker is gone.
func (p *Provider) settleOneSlot(ctx context.Context, r attestedRunner, volume string) {
	m, err := p.findSlotMarker(ctx, volume)
	if err != nil {
		slog.WarnContext(ctx, "teardown: DinD slot trust check failed; the slot is wiped before its next job",
			"instance", r.instance, "dind_slot", volume, "error", err)
		return
	}
	if !m.present {
		// The trust check was off for this job, or the marker was removed out of
		// band: no key is left to check an attestation with, so no record.
		if p.cfg.DindCache.TrustEnforced() {
			slog.InfoContext(ctx, "teardown: DinD slot trust: no untrusted marker to check the attestation with; the slot is wiped before its next job",
				"instance", r.instance, "dind_slot", volume, "slot_trust", "untrusted", "slot_trust_reason", trustReasonNoMarker)
		}
		return
	}
	verdict, reason := "untrusted", trustReasonMarkerNotOwned
	if m.owned() {
		verdict, reason = p.attestationVerdict(ctx, r, m.key)
	}
	attrs := []any{"instance", r.instance, "dind_slot", volume, "slot_trust", verdict, "slot_trust_reason", reason}
	if verdict != spec.SlotTrustTrusted {
		slog.InfoContext(ctx, "teardown: DinD slot trust: not attested as trusted; the slot is wiped before its next job", attrs...)
		return
	}
	if err := p.removeSlotMarkerWithin(ctx, m); err != nil {
		slog.WarnContext(ctx, "teardown: DinD slot trust: attested as trusted, but the marker could not be removed; the slot is wiped before its next job",
			append(attrs, "error", err)...)
		return
	}
	if err := p.markSlotTrusted(ctx, volume); err != nil {
		slog.WarnContext(ctx, "teardown: DinD slot trust: attested as trusted, but the trusted record could not be created; the slot is wiped before its next job",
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
