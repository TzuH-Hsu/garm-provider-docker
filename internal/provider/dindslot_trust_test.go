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

// trustedAttestation is what the hook writes for a trusted job.
func trustedAttestation(token string) []byte {
	return []byte("garm-slot-trust v1\nverdict=trusted\nreason=trusted\ntoken=" + token + "\n")
}

// markerDigest returns the token digest the slot's marker waits for, or "" when the
// slot has no marker.
func markerDigest(t *testing.T, fake *docker.FakeClient, slot string) string {
	t.Helper()
	c, err := fake.ContainerInspect(context.Background(), spec.DindSlotUntrustedName(slot))
	if err != nil {
		return ""
	}
	return c.Config.Labels[spec.LabelSlotTrustDigest]
}

// deliveredTrustRequest returns the trust request in the credential archive and the
// archive's entry order, or "" when none was delivered.
func deliveredTrustRequest(t *testing.T, fake *docker.FakeClient) (string, []string) {
	t.Helper()
	for _, ex := range fake.Execs {
		if len(ex.Stdin) == 0 {
			continue
		}
		if req, ok := decodeTar(t, ex.Stdin)[spec.SlotTrustRequestFile]; ok {
			return req, tarEntryOrder(t, ex.Stdin)
		}
	}
	return "", nil
}

func requestToken(t *testing.T, req string) string {
	t.Helper()
	for _, line := range strings.Split(req, "\n") {
		if v, ok := strings.CutPrefix(line, "token="); ok {
			return v
		}
	}
	t.Fatalf("no token in the trust request %q", req)
	return ""
}

// createOnSlot runs CreateInstance for a job opted into the cache and returns the
// bootstrap, the slot and the delivered token.
func createOnSlot(t *testing.T, p *Provider, fake *docker.FakeClient) (name, slot, token string) {
	t.Helper()
	srv := newJITMetadataServer(t)
	t.Cleanup(srv.Close)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	b := jitBootstrap(srv.URL)
	b.ExtraSpecs = []byte(`{"dind_cache": true}`)
	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance returned unexpected error: %v", err)
	}
	slot = slotVolumeFor(slotRequestFor(p, true), 0)
	req, _ := deliveredTrustRequest(t, fake)
	if req == "" {
		return b.Name, slot, ""
	}
	return b.Name, slot, requestToken(t, req)
}

func TestCreateInstanceOnASlotMarksItUntrustedAndDeliversTheRequest(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	_, slot, token := createOnSlot(t, p, fake)

	if token == "" {
		t.Fatal("no trust request was delivered with the credentials")
	}
	if got := markerDigest(t, fake, slot); got == "" || got != spec.SlotTrustDigest(token) {
		t.Errorf("marker digest = %q, want the digest of the delivered token", got)
	}
	marker := createdNamed(fake, spec.DindSlotUntrustedName(slot))
	if len(marker) != 1 || marker[0].Labels[spec.LabelInstanceName] != "" || marker[0].Labels[spec.LabelCreateNonce] != "" {
		t.Fatalf("marker = %+v, want one with no instance or nonce label, so no teardown matches it", marker)
	}
	req, order := deliveredTrustRequest(t, fake)
	for _, want := range []string{"version=1\n", "events=push schedule\n", "untrusted_actors=dependabot[bot]\n"} {
		if !strings.Contains(req, want) {
			t.Errorf("trust request %q lacks %q", req, want)
		}
	}
	if i := slices.Index(order, spec.SlotTrustRequestFile); i < 0 || order[len(order)-1] != spec.ReadyMarker || i == len(order)-1 {
		t.Errorf("archive order = %v, want the request before the ready marker", order)
	}
}

func TestDeleteInstanceClearsTheMarkerOfATrustedJob(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	name, slot, token := createOnSlot(t, p, fake)
	fake.ContainerFiles = map[string]map[string][]byte{
		spec.RunnerContainerName(name): {spec.SlotTrustAttestationPath: trustedAttestation(token)},
	}
	if err := p.DeleteInstance(context.Background(), name); err != nil {
		t.Fatalf("DeleteInstance returned unexpected error: %v", err)
	}
	if containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
		t.Error("a trusted job's slot kept its untrusted marker")
	}
}

func TestDeleteInstanceKeepsTheMarkerUnlessTheJobAttestsTrust(t *testing.T) {
	tests := []struct {
		name    string
		file    func(token string) []byte // nil: no attestation file
		copyErr error
	}{
		{name: "no attestation"},
		{name: "untrusted verdict", file: func(string) []byte {
			return []byte("garm-slot-trust v1\nverdict=untrusted\nreason=event_not_trusted\n")
		}},
		{name: "token mismatch", file: func(string) []byte {
			return trustedAttestation(strings.Repeat("ab", 16))
		}},
		{name: "trusted without a token", file: func(string) []byte {
			return []byte("garm-slot-trust v1\nverdict=trusted\nreason=trusted\n")
		}},
		{name: "malformed", file: func(token string) []byte {
			return []byte("verdict=trusted\ntoken=" + token + "\n")
		}},
		{name: "unknown key", file: func(token string) []byte {
			return append(trustedAttestation(token), "extra=1\n"...)
		}},
		{name: "oversized", file: func(token string) []byte {
			return append(trustedAttestation(token), strings.Repeat("reason=trusted\n", 400)...)
		}},
		{name: "archive read fails", file: trustedAttestation, copyErr: errors.New("daemon unavailable")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTrustTestProvider(t)
			name, slot, token := createOnSlot(t, p, fake)
			if tt.file != nil {
				fake.ContainerFiles = map[string]map[string][]byte{
					spec.RunnerContainerName(name): {spec.SlotTrustAttestationPath: tt.file(token)},
				}
			}
			fake.CopyFromContainerErr = tt.copyErr
			if err := p.DeleteInstance(context.Background(), name); err != nil {
				t.Fatalf("DeleteInstance returned unexpected error: %v", err)
			}
			if !containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
				t.Error("the marker was removed without a valid trusted attestation")
			}
		})
	}
}

func TestSettleSlotTrustLeavesAMarkerItCannotVerify(t *testing.T) {
	t.Run("no runner", func(t *testing.T) {
		p, fake := newTrustTestProvider(t)
		_, slot, _ := createOnSlot(t, p, fake)
		p.settleOneSlot(context.Background(), "inst", slot, "")
		if !containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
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
		if err != nil || !m.present || m.id != "" {
			t.Fatalf("findSlotMarker = %+v, %v; want present and not owned", m, err)
		}
		p.settleOneSlot(context.Background(), "inst", slot, "runner")
		if !containerExists(t, fake, squatter) {
			t.Error("a container the provider does not own was removed")
		}
	})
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
	firstDigest := markerDigest(t, fake, first.volume)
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
	if !strings.Contains(strings.Join(scrubs[0].Entrypoint, " "), "UNTRUSTED=0") {
		t.Error("the first lease of a fresh slot ran an untrusted scrub")
	}
	if !strings.Contains(strings.Join(scrubs[1].Entrypoint, " "), "UNTRUSTED=1") {
		t.Error("the lease after an unattested job did not wipe the slot")
	}
	if !slices.Contains(second.actions, "untrusted_marker_cleared") {
		t.Errorf("actions = %v, want untrusted_marker_cleared", second.actions)
	}
	if d := markerDigest(t, fake, second.volume); d == "" || d == firstDigest {
		t.Errorf("marker digest = %q, want a new one for the new job", d)
	}
}

func TestTrustCheckOffCreatesNoMarker(t *testing.T) {
	p, fake := newTrustTestProvider(t)
	p.cfg.DindCache.Untrusted = config.DindCacheUntrustedKeep
	_, slot, token := createOnSlot(t, p, fake)
	if token != "" {
		t.Error("a trust request was delivered with the check off")
	}
	if containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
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
	p.dindSlotGCRound(context.Background(), refs)
	if len(h.ran()) != 1 {
		t.Fatalf("helper runs = %v, want one wipe", h.ran())
	}
	if containerExists(t, fake, spec.DindSlotUntrustedName(slot)) {
		t.Error("a wiped slot kept its untrusted marker")
	}
}
