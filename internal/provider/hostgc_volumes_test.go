package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// toolcacheLabels are a toolcache volume's labels for controllerID at generation.
func toolcacheLabels(controllerID, generation string) map[string]string {
	return map[string]string{
		spec.LabelManaged: "true", spec.LabelCache: "true", spec.LabelControllerID: controllerID,
		spec.LabelCacheKind: string(spec.CacheKindToolcache), spec.LabelGeneration: generation,
		spec.LabelOSRelease: "ubuntu-24.04",
	}
}

// On a shared host another controller's records must survive the logged command.
func TestHostGCRoundLogsADropCommandForItsOwnRecordsOnly(t *testing.T) {
	p, fake, clk, _ := newActProvider(t)
	supersede(t, p, fake, "garm-toolcache-old")
	log := captureLog(t)
	runRound(t, p, fake, clk)
	want := "docker volume prune -a --filter label=garm.docker/resource=gc-record --filter label=garm.docker/controller-id=" + p.controllerID
	if !strings.Contains(log.String(), want) {
		t.Fatalf("the log lacks %q: %s", want, log.String())
	}
}

func TestHostGCRoundRecordsSupersededVolumesAndWipesNothing(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availNone) })
	p.cfg.Cache.Generation = "gen-new"
	fake.ImageLabels[p.cfg.RunnerImage] = map[string]string{spec.LabelOSRelease: "ubuntu-24.04"}
	const superseded = "garm-toolcache-old"
	seedVol(t, fake, superseded, toolcacheLabels(p.controllerID, "gen-old"))
	seedVol(t, fake, "garm-toolcache-gone", toolcacheLabels("controller-gone", "gen-old"))
	ctx := context.Background()

	if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	s := latestResult(t, fake)
	for k, want := range map[string]string{
		"volumes": "decided", "superseded": "1", "in_grace": "1", "eligible": "0", "wiped": "0",
		"volume_records_written": "1", "inactive_controller": "1",
	} {
		if s[k] != want {
			t.Errorf("first round %s = %q, want %q (summary %v)", k, s[k], want, s)
		}
	}
	notices := hostgc.ParseNotices(newestSummary(ownedContainers(t, fake, hostgc.RoleResult)).Labels)
	if _, ok := notices[hostgc.NoticeInactiveCtrl]; !ok {
		t.Error("an inactive controller's volumes must raise the notice")
	}

	// Past the grace the volume is eligible, and log mode still leaves it alone.
	clk.advance(p.cfg.HostGC.VolumeGrace())
	if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	s = latestResult(t, fake)
	if s["eligible"] != "1" || s["wiped"] != "0" || s["volume_records_written"] != "0" {
		t.Fatalf("second round summary = %v", s)
	}
	if !volPresent(t, fake, superseded) || !volPresent(t, fake, "garm-toolcache-gone") {
		t.Fatal("log mode must not remove any cache volume")
	}

	// The config protects it again: a volume-protected record restarts the cycle.
	p.cfg.Cache.Generation = "gen-old"
	clk.advance(hostgc.Interval)
	if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	if s = latestResult(t, fake); s["superseded"] != "0" || s["volume_records_written"] != "1" {
		t.Fatalf("third round summary = %v", s)
	}
}
