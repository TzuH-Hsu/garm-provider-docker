package provider

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

func sidecarRecord(t *testing.T, fake *docker.FakeClient, instance string) docker.CreatedContainer {
	t.Helper()
	recs := createdNamed(fake, spec.DindContainerName(instance))
	if len(recs) == 0 {
		t.Fatal("no sidecar was created")
	}
	return recs[len(recs)-1]
}

func dataRootSource(c docker.CreatedContainer) string {
	for _, m := range c.Mounts {
		if m.Target == spec.DindStateDir {
			return m.Source
		}
	}
	return ""
}

func perJobDindStateVolumes(t *testing.T, fake *docker.FakeClient) []string {
	t.Helper()
	list, err := fake.VolumeList(context.Background(), volume.ListOptions{Filters: filters.NewArgs(filters.Arg("label", spec.LabelResource+"="+spec.ResourceDindState))})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range list.Volumes {
		names = append(names, v.Name)
	}
	return names
}

func clearedAttempts(fake *docker.FakeClient) bool {
	for _, e := range fake.OutputExecs {
		if slices.Equal(e.Cmd, spec.DindSlotClearAttemptsCmd) {
			return true
		}
	}
	return false
}

func TestCreateInstanceRunsTheSidecarOnALeasedSlot(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	b := jitBootstrap(srv.URL)
	b.ExtraSpecs = []byte(`{"dind_cache": true}`)
	slot := slotVolumeFor(slotRequestFor(p, true), 0)

	if _, err := p.CreateInstance(context.Background(), b); err != nil {
		t.Fatalf("CreateInstance returned unexpected error: %v", err)
	}
	sidecar := sidecarRecord(t, fake, b.Name)
	if got := dataRootSource(sidecar); got != slot {
		t.Errorf("sidecar data root = %q, want the slot %q", got, slot)
	}
	if sidecar.Labels[spec.LabelDindState] != spec.DindStateSlot || sidecar.Labels[spec.LabelDindSlot] != slot {
		t.Errorf("sidecar labels = %v", sidecar.Labels)
	}
	if v := perJobDindStateVolumes(t, fake); len(v) != 0 {
		t.Errorf("per-job dind-state volumes %v created on the slot path", v)
	}
	if !clearedAttempts(fake) {
		t.Error("the slot was not marked clean after a successful create")
	}

	if err := p.DeleteInstance(context.Background(), b.Name); err != nil {
		t.Fatalf("DeleteInstance returned unexpected error: %v", err)
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(slot)) {
		t.Error("the lease outlived the allocation")
	}
	if _, err := fake.VolumeInspect(context.Background(), slot); err != nil {
		t.Errorf("the slot volume was removed: %v", err)
	}
}

func TestCreateInstanceOnASlotRollsBackDirty(t *testing.T) {
	srv := newJITMetadataServer(t)
	defer srv.Close()
	p, fake := newSlotTestProvider(t)
	(&helperScript{codes: map[string][]int{"garm-dind-scrub-": {0}}}).install(fake)
	b := jitBootstrap(srv.URL)
	b.ExtraSpecs = []byte(`{"dind_cache": true}`)
	fake.StartErr = errors.New("sidecar failed to start")
	fake.StartErrContainerName = spec.DindContainerName(b.Name)
	slot := slotVolumeFor(slotRequestFor(p, true), 0)

	if _, err := p.CreateInstance(context.Background(), b); err == nil {
		t.Fatal("CreateInstance returned nil, want the sidecar start error")
	}
	if clearedAttempts(fake) {
		t.Error("a failed create marked the slot clean; the next lease must wipe it")
	}
	if containerExists(t, fake, spec.DindSlotLeaseName(slot)) {
		t.Error("the rollback left the lease")
	}
	if _, err := fake.VolumeInspect(context.Background(), slot); err != nil {
		t.Errorf("the rollback removed the slot volume: %v", err)
	}
}

func TestCreateInstanceWithoutAnEligibleOptInUsesAPerJobDataRoot(t *testing.T) {
	for name, ceiling := range map[string]bool{"not opted in": true, "ceiling off": false} {
		t.Run(name, func(t *testing.T) {
			srv := newJITMetadataServer(t)
			defer srv.Close()
			p, fake := newSlotTestProvider(t)
			p.cfg.DindCache.Enabled = ceiling
			b := jitBootstrap(srv.URL)
			if !ceiling {
				b.ExtraSpecs = []byte(`{"dind_cache": true}`)
			}
			if _, err := p.CreateInstance(context.Background(), b); err != nil {
				t.Fatalf("CreateInstance returned unexpected error: %v", err)
			}
			sidecar := sidecarRecord(t, fake, b.Name)
			if sidecar.Labels[spec.LabelDindState] != spec.DindStateEphemeral {
				t.Errorf("dind-state = %q, want ephemeral", sidecar.Labels[spec.LabelDindState])
			}
			if _, ok := sidecar.Labels[spec.LabelDindSlot]; ok {
				t.Error("an ephemeral sidecar carries a slot label")
			}
			vols := perJobDindStateVolumes(t, fake)
			if len(vols) != 1 || dataRootSource(sidecar) != vols[0] {
				t.Errorf("data root = %q, per-job volumes %v", dataRootSource(sidecar), vols)
			}
			if len(createdNamed(fake, "garm-dind-lease-")) != 0 {
				t.Error("a lease was taken without an eligible opt-in")
			}
		})
	}
}

func TestValidatePoolInfoReportsDindCache(t *testing.T) {
	p, _ := newSlotTestProvider(t)
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dind_cache": true}`); err != nil {
		t.Errorf("dind_cache on a privileged-sidecar default = %v, want nil", err)
	}
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dind_cache": true, "dind_mode": "sysbox-runc"}`); err == nil {
		t.Error("dind_cache with sysbox-runc was accepted")
	}
	p.cfg.DindCache.Enabled = false
	if err := p.ValidatePoolInfo(context.Background(), "", "", "", `{"dind_cache": true}`); err == nil {
		t.Error("dind_cache with the ceiling off was accepted")
	}
}
