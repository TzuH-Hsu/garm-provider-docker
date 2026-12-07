package spec

import (
	"strings"
	"testing"
	"time"
)

func TestDindPoolKeyIsStableAndSeparatesInputs(t *testing.T) {
	a := DindPoolKey("pool-1", "overlay2", "privileged-sidecar")
	if a != DindPoolKey("pool-1", "overlay2", "privileged-sidecar") || len(a) != dindPoolKeyLen {
		t.Fatalf("DindPoolKey = %q, want a stable %d-hex key", a, dindPoolKeyLen)
	}
	for _, other := range []string{
		DindPoolKey("pool-2", "overlay2", "privileged-sidecar"),
		DindPoolKey("pool-1", "vfs", "privileged-sidecar"),
		DindPoolKey("pool-1", "overlay2", "sysbox-runc"),
		// NUL separation: moving a byte across a field boundary changes the key.
		DindPoolKey("pool-1o", "verlay2", "privileged-sidecar"),
	} {
		if other == a {
			t.Errorf("DindPoolKey collided for a different input: %q", other)
		}
	}
}

func TestDindSlotNames(t *testing.T) {
	vol := DindSlotVolumeName("repo-key", "0011aabb", 3)
	if vol != "garm-dind-slot-repo-key-0011aabb-3" {
		t.Errorf("DindSlotVolumeName = %q", vol)
	}
	lease := DindSlotLeaseName(vol)
	if !strings.HasPrefix(lease, "garm-dind-lease-") || len(lease) != len("garm-dind-lease-")+dindLeaseHashLen {
		t.Errorf("DindSlotLeaseName = %q", lease)
	}
	if lease == DindSlotLeaseName(DindSlotVolumeName("repo-key", "0011aabb", 4)) {
		t.Error("two slots share a lease name")
	}
	if err := ValidateDerivedName("slot", vol); err != nil {
		t.Errorf("slot name is not a valid Docker name: %v", err)
	}
}

func TestDindSlotIdentityLabelsAreAValidUnownedCache(t *testing.T) {
	id := DindSlotIdentity{ControllerID: "c", RepoKey: "r", RepoURLDigest: "d", PoolKey: "p", StorageDriver: "overlay2", DindMode: "privileged-sidecar", Index: 2}
	labels := id.Labels(time.Now())
	if err := ValidateCacheVolumeKind(labels); err != nil {
		t.Fatalf("slot labels fail validation: %v", err)
	}
	if _, ok := labels[LabelInstanceName]; ok {
		t.Error("a slot volume must not carry instance-name, or teardown could match it")
	}
	if labels[LabelCacheKind] != string(CacheKindDindState) || labels[LabelSlot] != "2" {
		t.Errorf("labels = %v", labels)
	}
	other := id
	other.Index = 3
	if err := ValidateAdoptedCacheVolume("v", other.Labels(time.Now()), labels); err == nil {
		t.Error("a different slot index was adopted as this slot")
	}
}

func TestBuildDindSlotLeaseContainer(t *testing.T) {
	cfg, host := BuildDindSlotLeaseContainer("img", map[string]string{"k": "v"}, "slot")
	if host.NetworkMode != "none" || host.Privileged || host.Resources.Memory != dindSlotLeaseMemoryBytes {
		t.Errorf("lease host config = %+v", host)
	}
	if len(host.Mounts) != 1 || !host.Mounts[0].ReadOnly || host.Mounts[0].Source != "slot" {
		t.Errorf("lease mounts = %+v", host.Mounts)
	}
	if cfg.Image != "img" || cfg.Labels["k"] != "v" {
		t.Errorf("lease config = %+v", cfg)
	}
}

func TestParseDindSlotProbe(t *testing.T) {
	p, err := ParseDindSlotProbe("noise\nslot 1700000000 2 5368709120 used\n")
	if err != nil {
		t.Fatalf("ParseDindSlotProbe returned unexpected error: %v", err)
	}
	if !p.HasMarker || p.LastLease.Unix() != 1700000000 || p.Attempts != 2 || p.UsageBytes != 5368709120 || !p.Used {
		t.Errorf("probe = %+v", p)
	}
	p, err = ParseDindSlotProbe("slot - 0 -1 empty")
	if err != nil || p.HasMarker || p.UsageBytes != -1 || p.Used {
		t.Errorf("empty probe = %+v, %v", p, err)
	}
	for _, bad := range []string{"", "slot x 0 0 used", "slot - y 0 used", "slot - 0 z used", "slot - 0 0 maybe"} {
		if _, err := ParseDindSlotProbe(bad); err == nil {
			t.Errorf("ParseDindSlotProbe(%q) returned nil, want an error", bad)
		}
	}
}

func TestParseDindSlotSummaryTakesTheLastLine(t *testing.T) {
	out := `garm-slot-summary {"mode":"scrub","attempts":0}
noise
garm-slot-summary {"mode":"wipe","engine":"27.3","attempts":1,"actions":"wipe","images_before":-1,"build_cache_before":-1,"images_after":0,"build_cache_after":0,"free_bytes":42,"low_free":0}`
	s, err := ParseDindSlotSummary(out)
	if err != nil || s.Mode != "wipe" || s.Engine != "27.3" || s.FreeBytes != 42 {
		t.Errorf("ParseDindSlotSummary = %+v, %v", s, err)
	}
	if _, err := ParseDindSlotSummary("nothing"); err == nil {
		t.Error("no summary parsed without error")
	}
	if _, err := ParseDindSlotSummary("garm-slot-summary {bad"); err == nil {
		t.Error("malformed summary parsed without error")
	}
}

func validHelperSpec() DindSlotHelperSpec {
	return DindSlotHelperSpec{
		Image: "img", Labels: map[string]string{"k": "v"}, SlotVolume: "slot", Mode: DindSlotModeScrub,
		StorageDriver: "overlay2", Retain: "pulled", MaxBytes: 1 << 30, MinFreeBytes: 0, TimeoutSeconds: 300,
	}
}

func TestDindSlotHelperSpecValidation(t *testing.T) {
	mutate := map[string]func(*DindSlotHelperSpec){
		"mode":    func(s *DindSlotHelperSpec) { s.Mode = "rm -rf" },
		"driver":  func(s *DindSlotHelperSpec) { s.StorageDriver = "overlay2; reboot" },
		"retain":  func(s *DindSlotHelperSpec) { s.Retain = "some" },
		"max":     func(s *DindSlotHelperSpec) { s.MaxBytes = 0 },
		"minfree": func(s *DindSlotHelperSpec) { s.MinFreeBytes = -1 },
		"timeout": func(s *DindSlotHelperSpec) { s.TimeoutSeconds = 0 },
		"volume":  func(s *DindSlotHelperSpec) { s.SlotVolume = "" },
	}
	for name, m := range mutate {
		s := validHelperSpec()
		m(&s)
		if _, _, err := BuildDindSlotHelperContainer(s); err == nil {
			t.Errorf("%s: invalid spec accepted", name)
		}
	}
}

func TestBuildDindSlotHelperContainer(t *testing.T) {
	cfg, host, err := BuildDindSlotHelperContainer(validHelperSpec())
	if err != nil {
		t.Fatalf("BuildDindSlotHelperContainer returned unexpected error: %v", err)
	}
	if !host.Privileged || host.NetworkMode != "none" {
		t.Errorf("helper must be privileged with no network: %+v", host)
	}
	if len(host.Mounts) != 1 || host.Mounts[0].Source != "slot" || host.Mounts[0].Target != DindStateDir {
		t.Errorf("helper mounts = %+v", host.Mounts)
	}
	ep := strings.Join(cfg.Entrypoint, " ")
	if !strings.HasPrefix(ep, "timeout -s KILL 300 /bin/sh -c ") {
		t.Errorf("helper entrypoint = %q, want the in-script timeout first", ep)
	}
	for _, want := range []string{"MODE=scrub\n", "DRIVER=overlay2\n", "RETAIN=pulled\n", "ALLOW_DELETE=0\n", "READY_SECONDS=75\n",
		"--bridge=none", "--iptables=false", "--config-file=", dindSlotHelperSocketDir} {
		if !strings.Contains(cfg.Entrypoint[len(cfg.Entrypoint)-1], want) {
			t.Errorf("helper script lacks %q", want)
		}
	}
}

func TestBuildDindContainerSetsTheSlotStopTimeout(t *testing.T) {
	base := DindContainerSpec{Image: "img", SocketVolumeName: "sock", DindStateVolumeName: "slot"}
	cfg, _ := BuildDindContainer(base)
	if cfg.StopTimeout != nil {
		t.Errorf("an ephemeral sidecar got StopTimeout %d", *cfg.StopTimeout)
	}
	base.StopTimeoutSeconds = DindSlotStopTimeoutSeconds
	cfg, _ = BuildDindContainer(base)
	if cfg.StopTimeout == nil || *cfg.StopTimeout != 30 {
		t.Errorf("slot sidecar StopTimeout = %v, want 30", cfg.StopTimeout)
	}
}

func TestDindSlotReadySecondsIsClamped(t *testing.T) {
	for in, want := range map[int]int{30: 10, 300: 75, 600: 120} {
		if got := dindSlotReadySeconds(in); got != want {
			t.Errorf("dindSlotReadySeconds(%d) = %d, want %d", in, got, want)
		}
	}
}
