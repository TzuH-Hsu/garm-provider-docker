package provider

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// nextLease leases the slot again for a new job, as the next CreateInstance would,
// and reports whether its scrub ran untrusted.
func nextLease(t *testing.T, p *Provider, fake *docker.FakeClient, nonce string) (dindDataRoot, bool) {
	t.Helper()
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	req.nonce = nonce
	before := len(createdNamed(fake, "garm-dind-scrub-"))
	root := p.planDindSlot(context.Background(), req)
	scrubs := createdNamed(fake, "garm-dind-scrub-")
	if len(scrubs) != before+1 {
		t.Fatalf("scrub helpers = %d, want one more than %d", len(scrubs), before)
	}
	return root, strings.Contains(strings.Join(scrubs[len(scrubs)-1].Entrypoint, " "), "UNTRUSTED=1")
}

// removeByName removes a container as an operator's prune would.
func removeByName(t *testing.T, fake *docker.FakeClient, name string) {
	t.Helper()
	if err := fake.ContainerRemove(context.Background(), name, container.RemoveOptions{Force: true}); err != nil {
		t.Fatalf("removing %s: %v", name, err)
	}
}

// squat creates a container the provider does not own under name.
func squat(t *testing.T, fake *docker.FakeClient, name string, labels map[string]string) {
	t.Helper()
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "x", Labels: labels}, &container.HostConfig{}, nil, nil, name); err != nil {
		t.Fatal(err)
	}
}

// attestTrusted makes the job's runner serve a valid trusted attestation, signed with
// key, or with the marker's key when key is "".
func attestTrusted(t *testing.T, fake *docker.FakeClient, job slotJob, key string) {
	t.Helper()
	if key == "" {
		key = markerKey(t, fake, job.slot)
	}
	runnerFiles(fake, job, map[string][]byte{spec.SlotTrustAttestationPath: signed(t, key, job.name, job.nonce)})
}

func TestTheNextLeaseKeepsASlotOnlyWithAnOwnedTrustedRecord(t *testing.T) {
	tests := []struct {
		name string
		// keep turns the trust check off for both jobs.
		keep bool
		// during runs between CreateInstance and DeleteInstance of the first job.
		during func(t *testing.T, p *Provider, fake *docker.FakeClient, job slotJob)
		// between runs between DeleteInstance and the next lease.
		between func(t *testing.T, p *Provider, fake *docker.FakeClient, job slotJob)
		// wantRecord is whether the first job's teardown left an owned record.
		wantRecord bool
		// wantUntrusted is whether the next lease wipes the slot.
		wantUntrusted bool
		wantAction    string
		// wantSquatter is a container that must survive both the teardown and the lease.
		wantSquatter bool
	}{
		{
			name:       "trusted job: the next lease keeps the state and consumes the record",
			during:     func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) { attestTrusted(t, fake, job, "") },
			wantRecord: true, wantUntrusted: false, wantAction: trustActionRecordConsumed,
		},
		{
			name: "untrusted job",
			during: func(_ *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) {
				runnerFiles(fake, job, map[string][]byte{spec.SlotTrustAttestationPath: []byte("garm-slot-trust v2\nverdict=untrusted\nreason=event_not_trusted\n")})
			},
			wantUntrusted: true, wantAction: trustActionNoRecord,
		},
		{
			name: "marker pruned during the job, then a valid attestation",
			during: func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) {
				key := markerKey(t, fake, job.slot)
				removeByName(t, fake, spec.DindSlotUntrustedName(job.slot))
				attestTrusted(t, fake, job, key)
			},
			wantUntrusted: true, wantAction: trustActionNoRecord,
		},
		{
			name:   "marker pruned between jobs",
			during: func(*testing.T, *Provider, *docker.FakeClient, slotJob) {},
			between: func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) {
				removeByName(t, fake, spec.DindSlotUntrustedName(job.slot))
			},
			wantUntrusted: true, wantAction: trustActionNoRecord,
		},
		{
			name:   "trusted record pruned between jobs",
			during: func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) { attestTrusted(t, fake, job, "") },
			between: func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) {
				removeByName(t, fake, spec.DindSlotTrustedName(job.slot))
			},
			wantRecord: true, wantUntrusted: true, wantAction: trustActionNoRecord,
		},
		{
			name: "trusted record cannot be created",
			during: func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) {
				attestTrusted(t, fake, job, "")
				fake.CreateErr = errors.New("daemon unavailable")
				fake.CreateErrContainerName = spec.DindSlotTrustedName(job.slot)
			},
			between: func(_ *testing.T, _ *Provider, fake *docker.FakeClient, _ slotJob) {
				fake.CreateErr, fake.CreateErrContainerName = nil, ""
			},
			wantUntrusted: true, wantAction: trustActionNoRecord,
		},
		{
			name: "a foreign container squats the record name",
			during: func(t *testing.T, _ *Provider, fake *docker.FakeClient, job slotJob) {
				attestTrusted(t, fake, job, "")
				squat(t, fake, spec.DindSlotTrustedName(job.slot), map[string]string{"other": "1"})
			},
			wantUntrusted: true, wantAction: trustActionNoRecord, wantSquatter: true,
		},
		{
			name: "a record labelled for another slot squats the name",
			during: func(t *testing.T, p *Provider, fake *docker.FakeClient, job slotJob) {
				attestTrusted(t, fake, job, "")
				labels := p.ownedHelperLabels(spec.RoleDindSlotTrusted)
				labels[spec.LabelDindSlot] = "garm-dind-slot-other"
				squat(t, fake, spec.DindSlotTrustedName(job.slot), labels)
			},
			wantUntrusted: true, wantAction: trustActionNoRecord, wantSquatter: true,
		},
		{
			name:   "trust check off: unchanged, no record needed",
			keep:   true,
			during: func(*testing.T, *Provider, *docker.FakeClient, slotJob) {},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTrustTestProvider(t)
			if tt.keep {
				p.cfg.DindCache.Untrusted = config.DindCacheUntrustedKeep
			}
			job := createOnSlot(t, p, fake)
			tt.during(t, p, fake, job)
			if err := p.DeleteInstance(context.Background(), job.name); err != nil {
				t.Fatalf("DeleteInstance returned unexpected error: %v", err)
			}
			record, err := p.findTrustedRecord(context.Background(), job.slot)
			if err != nil {
				t.Fatal(err)
			}
			if record.owned() != tt.wantRecord {
				t.Fatalf("after teardown: owned trusted record = %v, want %v", record.owned(), tt.wantRecord)
			}
			if tt.wantRecord && containerExists(t, fake, spec.DindSlotUntrustedName(job.slot)) {
				t.Error("a trusted record was created while the untrusted marker stayed")
			}
			if tt.between != nil {
				tt.between(t, p, fake, job)
			}

			root, untrusted := nextLease(t, p, fake, "n2")
			if !root.isSlot() {
				t.Fatalf("next root = %+v, want the slot", root)
			}
			if untrusted != tt.wantUntrusted {
				t.Errorf("next lease: untrusted scrub = %v, want %v (actions %v)", untrusted, tt.wantUntrusted, root.actions)
			}
			if tt.wantAction != "" && !slices.Contains(root.actions, tt.wantAction) {
				t.Errorf("next lease: actions = %v, want %s", root.actions, tt.wantAction)
			}
			if tt.keep && (slices.Contains(root.actions, trustActionNoRecord) || slices.Contains(root.actions, trustActionRecordConsumed)) {
				t.Errorf("trust check off: actions = %v, want no record actions", root.actions)
			}
			squatterLeft := containerExists(t, fake, spec.DindSlotTrustedName(job.slot))
			if squatterLeft != tt.wantSquatter {
				t.Errorf("record name held after the lease = %v, want %v: a record is consumed, a squatter never removed", squatterLeft, tt.wantSquatter)
			}
		})
	}
}

func TestTurningTheTrustCheckOffAndOnDoesNotReviveARecord(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	job := createOnSlot(t, p, fake)
	attestTrusted(t, fake, job, "")
	if err := p.DeleteInstance(context.Background(), job.name); err != nil {
		t.Fatalf("DeleteInstance returned unexpected error: %v", err)
	}

	// A job with the check off may leave anything; its lease must still consume
	// the record a trusted job left before it.
	p.cfg.DindCache.Untrusted = config.DindCacheUntrustedKeep
	root, _ := nextLease(t, p, fake, "n2")
	if containerExists(t, fake, spec.DindSlotTrustedName(job.slot)) {
		t.Fatal("a lease with the trust check off left the trusted record")
	}
	p.releaseLease(context.Background(), root.leaseID, root.volume)

	p.cfg.DindCache.Untrusted = config.DindCacheUntrustedWipe
	if _, untrusted := nextLease(t, p, fake, "n3"); !untrusted {
		t.Error("turning the check back on kept the state of a job that ran without it")
	}
}

func TestALeaseThatCannotConsumeTheTrustedRecordDoesNotUseTheSlot(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	slot := slotVolumeFor(req, 0)
	if err := p.markSlotTrusted(context.Background(), slot); err != nil {
		t.Fatal(err)
	}
	fake.RemoveErrFunc = func(name string) error {
		if name == spec.DindSlotTrustedName(slot) {
			return errors.New("daemon unavailable")
		}
		return nil
	}

	root := p.planDindSlot(context.Background(), req)
	if root.isSlot() || root.reason != slotReasonTrustRecord {
		t.Fatalf("root = %+v, want a per-job fallback with reason %q", root, slotReasonTrustRecord)
	}
	if n := len(createdNamed(fake, "garm-dind-scrub-")); n != 0 {
		t.Errorf("scrub helpers = %d, want none: the slot must not be used", n)
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(slot)) {
		t.Error("the fallback kept the lease")
	}
	if !containerExists(t, fake, spec.DindSlotTrustedName(slot)) {
		t.Error("the record vanished although its removal failed")
	}
}

func TestConsumeTrustedRecordFailsClosedWhenTheLookupFails(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	req := slotRequestFor(p, true)
	fake.InspectErr = errors.New("daemon unavailable")
	trusted, reason := p.consumeTrustedRecord(context.Background(), req, slotVolumeFor(req, 0))
	if trusted || reason != slotReasonTrustRecord {
		t.Errorf("consumeTrustedRecord = %v, %q; want untrusted and %q", trusted, reason, slotReasonTrustRecord)
	}
}

func TestDindSlotGCWipeClearsTheTrustedRecord(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	seedSlots(t, p, fake, req, 1, func(int) string { return "slot - 2 100 used" })
	slot := slotVolumeFor(req, 0)
	if err := p.markSlotTrusted(context.Background(), slot); err != nil {
		t.Fatal(err)
	}
	refs, err := p.topo.ListDindSlotVolumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p.dindSlotGCRound(context.Background(), refs, nil)
	if len(h.ran()) != 1 {
		t.Fatalf("helper runs = %v, want one wipe", h.ran())
	}
	if containerExists(t, fake, spec.DindSlotTrustedName(slot)) {
		t.Error("a wiped slot kept its trusted record")
	}
	if slices.Contains(fake.KeptVolumes, spec.DindSlotTrustedName(slot)) {
		t.Error("the record was removed without its anonymous volume")
	}
}

func TestTheTrustedRecordIsOwnedAndCarriesNoInstance(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	slot := slotVolumeFor(slotRequestFor(p, true), 0)
	if err := p.markSlotTrusted(context.Background(), slot); err != nil {
		t.Fatal(err)
	}
	c := createdNamed(fake, spec.DindSlotTrustedName(slot))
	if len(c) != 1 {
		t.Fatalf("records = %d, want 1", len(c))
	}
	l := c[0].Labels
	if l[spec.LabelRole] != spec.RoleDindSlotTrusted || l[spec.LabelDindSlot] != slot || l[spec.LabelControllerID] != p.controllerID ||
		l[spec.LabelInstanceName] != "" || l[spec.LabelSlotTrustKey] != "" {
		t.Errorf("record labels = %v, want ours, for the slot, with no instance or key", l)
	}
}
