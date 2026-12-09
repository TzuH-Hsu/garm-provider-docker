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

// newTrustTestProvider is a slot test provider with the trust check on, as the
// defaults set it.
func newTrustTestProvider(t *testing.T) (*Provider, *docker.FakeClient) {
	t.Helper()
	p, fake := newSlotTestProvider(t)
	p.cfg.DindCache.Untrusted = config.DindCacheUntrustedWipe
	p.cfg.DindCache.TrustedEvents = []string{"push", "schedule"}
	p.cfg.DindCache.UntrustedActors = []string{"dependabot[bot]"}
	return p, fake
}

// markerKey returns the HMAC key the slot's marker holds, or "" when the slot has no
// marker.
func markerKey(t *testing.T, fake *docker.FakeClient, slot string) string {
	t.Helper()
	c, err := fake.ContainerInspect(context.Background(), spec.DindSlotUntrustedName(slot))
	if err != nil {
		return ""
	}
	return c.Config.Labels[spec.LabelSlotTrustKey]
}

// trustDelivery returns the delivered trust request and the index of its exec and of
// the credential exec, or "" when none was delivered.
func trustDelivery(t *testing.T, fake *docker.FakeClient) (req string, trustAt, credsAt int) {
	t.Helper()
	trustAt, credsAt = -1, -1
	for i, ex := range fake.Execs {
		switch {
		case slices.Equal(ex.Cmd, spec.SlotTrustDeliverCmd):
			req, trustAt = decodeTar(t, ex.Stdin)[spec.SlotTrustRequestEntry], i
		case slices.Equal(ex.Cmd, credentialDeliverCmd):
			credsAt = i
			if _, ok := decodeTar(t, ex.Stdin)["slot-trust-request"]; ok {
				t.Error("the trust request went into the credential tmpfs")
			}
		}
	}
	return req, trustAt, credsAt
}

// slotJob is one CreateInstance on a slot, with what the hook would sign for.
type slotJob struct {
	name, slot, nonce, request string
}

// createOnSlot runs CreateInstance for a job opted into the cache.
func createOnSlot(t *testing.T, p *Provider, fake *docker.FakeClient) slotJob {
	t.Helper()
	srv := newJITMetadataServer(t)
	t.Cleanup(srv.Close)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	b := jitBootstrap(srv.URL)
	b.ExtraSpecs = []byte(`{"dind_cache": true}`)
	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance returned unexpected error: %v", err)
	}
	req, _, _ := trustDelivery(t, fake)
	runner := createdNamed(fake, spec.RunnerContainerName(b.Name))
	if len(runner) == 0 {
		t.Fatal("no runner was created")
	}
	return slotJob{
		name: b.Name, slot: slotVolumeFor(slotRequestFor(p, true), 0),
		nonce: runner[len(runner)-1].Labels[spec.LabelCreateNonce], request: req,
	}
}

// signed is what the hook writes for a trusted job.
func signed(t *testing.T, key, instance, nonce string) []byte {
	t.Helper()
	mac, err := spec.SlotTrustMAC(key, instance, nonce, spec.SlotTrustTrusted)
	if err != nil {
		t.Fatal(err)
	}
	return []byte("garm-slot-trust v2\nverdict=trusted\nreason=trusted\nmac=" + mac + "\n")
}

// runnerFiles sets the files the runner's archive API serves.
func runnerFiles(fake *docker.FakeClient, job slotJob, files map[string][]byte) {
	fake.ContainerFiles = map[string]map[string][]byte{spec.RunnerContainerName(job.name): files}
}

func TestCreateInstanceOnASlotMarksItUntrustedAndDeliversTheRequest(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	job := createOnSlot(t, p, fake)

	key := markerKey(t, fake, job.slot)
	if len(key) != 64 {
		t.Fatalf("marker key = %q, want 64 hex characters", key)
	}
	marker := createdNamed(fake, spec.DindSlotUntrustedName(job.slot))
	if len(marker) != 1 || marker[0].Labels[spec.LabelInstanceName] != "" || marker[0].Labels[spec.LabelCreateNonce] != "" {
		t.Fatalf("marker = %+v, want one with no instance or nonce label, so no teardown matches it", marker)
	}
	req, trustAt, credsAt := trustDelivery(t, fake)
	for _, want := range []string{
		"version=2\n", "key" + "=" + key + "\n", "instance=" + job.name + "\n", "nonce=" + job.nonce + "\n",
		"events=push schedule\n", "untrusted_actors=dependabot[bot]\n",
	} {
		if !strings.Contains(req, want) {
			t.Errorf("trust request %q lacks %q", req, want)
		}
	}
	if trustAt < 0 || credsAt < 0 || trustAt > credsAt {
		t.Errorf("trust request exec #%d, credential exec #%d: want the request delivered first", trustAt, credsAt)
	}
}

func TestDeleteInstanceClearsTheMarkerOfATrustedJob(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	job := createOnSlot(t, p, fake)
	runnerFiles(fake, job, map[string][]byte{
		spec.SlotTrustAttestationPath: signed(t, markerKey(t, fake, job.slot), job.name, job.nonce),
	})
	if err := p.DeleteInstance(context.Background(), job.name); err != nil {
		t.Fatalf("DeleteInstance returned unexpected error: %v", err)
	}
	if containerExists(t, fake, spec.DindSlotUntrustedName(job.slot)) {
		t.Error("a trusted job's slot kept its untrusted marker")
	}
	if slices.Contains(fake.KeptVolumes, spec.DindSlotUntrustedName(job.slot)) {
		t.Error("the marker was removed without its anonymous volume, which piles up one per job")
	}
}

func TestDeleteInstanceKeepsTheMarkerUnlessTheJobAttestsTrust(t *testing.T) {
	tests := []struct {
		name    string
		files   func(t *testing.T, key string, job slotJob) map[string][]byte
		copyErr error
	}{
		{name: "no attestation", files: func(*testing.T, string, slotJob) map[string][]byte { return nil }},
		{name: "hook did not run", files: func(_ *testing.T, _ string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustRequestPath: []byte(job.request)}
		}},
		{name: "valid signature but the request is still present", files: func(t *testing.T, key string, job slotJob) map[string][]byte {
			return map[string][]byte{
				spec.SlotTrustRequestPath:     []byte(job.request),
				spec.SlotTrustAttestationPath: signed(t, key, job.name, job.nonce),
			}
		}},
		{name: "untrusted verdict", files: func(*testing.T, string, slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: []byte("garm-slot-trust v2\nverdict=untrusted\nreason=event_not_trusted\n")}
		}},
		{name: "signed with another key", files: func(t *testing.T, _ string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: signed(t, strings.Repeat("ab", 32), job.name, job.nonce)}
		}},
		{name: "signed for another instance", files: func(t *testing.T, key string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: signed(t, key, "another-runner", job.nonce)}
		}},
		{name: "signed for another create", files: func(t *testing.T, key string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: signed(t, key, job.name, strings.Repeat("0", 32))}
		}},
		{name: "trusted without a signature", files: func(*testing.T, string, slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: []byte("garm-slot-trust v2\nverdict=trusted\nreason=trusted\n")}
		}},
		{name: "version 1 attestation", files: func(*testing.T, string, slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: []byte("garm-slot-trust v1\nverdict=trusted\nreason=trusted\n")}
		}},
		{name: "unknown key", files: func(t *testing.T, key string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: append(signed(t, key, job.name, job.nonce), "extra=1\n"...)}
		}},
		{name: "oversized", files: func(t *testing.T, key string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: append(signed(t, key, job.name, job.nonce), strings.Repeat("reason=trusted\n", 400)...)}
		}},
		{name: "archive read fails", files: func(t *testing.T, key string, job slotJob) map[string][]byte {
			return map[string][]byte{spec.SlotTrustAttestationPath: signed(t, key, job.name, job.nonce)}
		}, copyErr: errors.New("daemon unavailable")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTrustTestProvider(t)
			job := createOnSlot(t, p, fake)
			runnerFiles(fake, job, tt.files(t, markerKey(t, fake, job.slot), job))
			fake.CopyFromContainerErr = tt.copyErr
			if err := p.DeleteInstance(context.Background(), job.name); err != nil {
				t.Fatalf("DeleteInstance returned unexpected error: %v", err)
			}
			if !containerExists(t, fake, spec.DindSlotUntrustedName(job.slot)) {
				t.Error("the marker was removed without a valid trusted attestation")
			}
		})
	}
}

func TestSettleSlotTrustLeavesAMarkerItCannotVerify(t *testing.T) {
	t.Run("no runner", func(t *testing.T) {
		p, fake := newTrustTestProvider(t)
		job := createOnSlot(t, p, fake)
		p.settleOneSlot(context.Background(), attestedRunner{instance: job.name, nonce: job.nonce}, job.slot)
		if !containerExists(t, fake, spec.DindSlotUntrustedName(job.slot)) {
			t.Error("the marker was removed with no runner to read")
		}
	})
	t.Run("marker not owned", func(t *testing.T) {
		p, fake := newTrustTestProvider(t)
		slot := slotVolumeFor(slotRequestFor(p, true), 0)
		squatter := spec.DindSlotUntrustedName(slot)
		if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "x", Labels: map[string]string{"other": "1"}}, &container.HostConfig{}, nil, nil, squatter); err != nil {
			t.Fatal(err)
		}
		m, err := p.findSlotMarker(context.Background(), slot)
		if err != nil || !m.present || m.id != "" || m.key != "" {
			t.Fatalf("findSlotMarker = %+v, %v; want present and not owned", m, err)
		}
		p.settleOneSlot(context.Background(), attestedRunner{instance: "inst", nonce: "n", id: "runner"}, slot)
		if !containerExists(t, fake, squatter) {
			t.Error("a container the provider does not own was removed")
		}
	})
}

func TestTrustRequestDeliveryFailureLeavesTheSlotUntrusted(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	fake.ExecExitCodeFor = func(cmd []string) int {
		if slices.Equal(cmd, spec.SlotTrustDeliverCmd) {
			return 2
		}
		return 0
	}
	job := createOnSlot(t, p, fake)
	if err := p.DeleteInstance(context.Background(), job.name); err != nil {
		t.Fatalf("DeleteInstance returned unexpected error: %v", err)
	}
	if !containerExists(t, fake, spec.DindSlotUntrustedName(job.slot)) {
		t.Error("a job that never got its request left a trusted slot")
	}
}

func TestTheNextLeaseWipesAnUntrustedSlotAndMarksItAgain(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}
	h.install(fake)
	ctx := context.Background()
	req := slotRequestFor(p, true)

	first := p.planDindSlot(ctx, req)
	if !first.isSlot() || first.trust == nil {
		t.Fatalf("first root = %+v, want a slot with a trust request", first)
	}
	firstKey := markerKey(t, fake, first.volume)
	p.releaseLease(ctx, first.leaseID, first.volume) // the job ended without an attestation

	req.nonce = "n2"
	second := p.planDindSlot(ctx, req)
	if !second.isSlot() || second.trust == nil {
		t.Fatalf("second root = %+v, want the slot again", second)
	}
	scrubs := createdNamed(fake, "garm-dind-scrub-")
	if len(scrubs) != 2 {
		t.Fatalf("scrub helpers = %d, want 2", len(scrubs))
	}
	// A fresh slot has no trusted record either: its scrub runs untrusted, and the
	// script skips the wipe of its empty data root.
	if !strings.Contains(strings.Join(scrubs[0].Entrypoint, " "), "UNTRUSTED=1") || !slices.Contains(first.actions, trustActionNoRecord) {
		t.Errorf("first lease: actions %v; want an untrusted scrub with no trusted record", first.actions)
	}
	if !strings.Contains(strings.Join(scrubs[1].Entrypoint, " "), "UNTRUSTED=1") {
		t.Error("the lease after an unattested job did not wipe the slot")
	}
	if !slices.Contains(second.actions, "untrusted_marker_cleared") {
		t.Errorf("actions = %v, want untrusted_marker_cleared", second.actions)
	}
	if k := markerKey(t, fake, second.volume); k == "" || k == firstKey {
		t.Errorf("marker key = %q, want a new one for the new job", k)
	}
}

func TestTrustCheckOffCreatesNoMarker(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	p.cfg.DindCache.Untrusted = config.DindCacheUntrustedKeep
	job := createOnSlot(t, p, fake)
	if job.request != "" {
		t.Error("a trust request was delivered with the check off")
	}
	if containerExists(t, fake, spec.DindSlotUntrustedName(job.slot)) {
		t.Error("a marker was created with the check off")
	}
	if !strings.Contains(strings.Join(createdNamed(fake, "garm-dind-scrub-")[0].Entrypoint, " "), "UNTRUSTED=0") {
		t.Error("the scrub ran untrusted with the check off")
	}
}

func TestASquattedMarkerWipesTheSlotAndFallsBack(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	req := slotRequestFor(p, true)
	slot := slotVolumeFor(req, 0)
	if _, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "x"}, &container.HostConfig{}, nil, nil, spec.DindSlotUntrustedName(slot)); err != nil {
		t.Fatal(err)
	}

	root := p.planDindSlot(context.Background(), req)
	if root.isSlot() || root.reason != slotReasonTrustMarker {
		t.Fatalf("root = %+v, want a per-job fallback with reason %q", root, slotReasonTrustMarker)
	}
	scrubs := createdNamed(fake, "garm-dind-scrub-")
	if len(scrubs) != 1 || !strings.Contains(strings.Join(scrubs[0].Entrypoint, " "), "UNTRUSTED=1") {
		t.Error("a slot with a foreign marker was not wiped")
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(slot)) {
		t.Error("the fallback kept the lease")
	}
	if !containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
		t.Error("a container the provider does not own was removed")
	}
}

func TestRollbackLeavesTheMarker(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newTrustTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	b := jitBootstrap(srv.URL)
	b.ExtraSpecs = []byte(`{"dind_cache": true}`)
	fake.StartErr = errors.New("runner failed to start")
	fake.StartErrContainerName = spec.RunnerContainerName(b.Name)

	if _, err := p.CreateInstance(context.Background(), b); err == nil {
		t.Fatal("CreateInstance returned nil, want the start error")
	}
	if !containerExists(t, fake, spec.DindSlotUntrustedName(slotVolumeFor(slotRequestFor(p, true), 0))) {
		t.Error("the rollback removed the untrusted marker")
	}
}

func TestDindSlotGCWipeClearsTheMarker(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	h := &helperScript{codes: map[string][]int{"garm-dind-gcwipe-": {0}}}
	h.install(fake)
	req := slotRequestFor(p, true)
	seedSlots(t, p, fake, req, 1, func(int) string { return "slot - 2 100 used" })
	slot := slotVolumeFor(req, 0)
	if _, err := p.markSlotUntrusted(context.Background(), slot); err != nil {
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
	if containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
		t.Error("a wiped slot kept its untrusted marker")
	}
	if slices.Contains(fake.KeptVolumes, spec.DindSlotUntrustedName(slot)) {
		t.Error("the marker was removed without its anonymous volume")
	}
}
