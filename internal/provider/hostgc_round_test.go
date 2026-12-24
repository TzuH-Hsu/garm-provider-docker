package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const pinnedTestRunner = "ghcr.io/example/runner@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// probeOutput is a probe helper's stdout for `/` and the volume filesystem, both on
// fs1, with 4 KiB blocks: 1,000,000 blocks in all, avail of them free.
func probeOutput(avail int) string {
	line := func(path string) string {
		return path + " fs1 4096 1000000 " + strconv.Itoa(avail) + " 100000 90000\n"
	}
	return line("/") + line(hostgc.ProbeMountDir)
}

// answerProbe makes the fake's probe helpers print out() and exit 0.
func answerProbe(fake *docker.FakeClient, out func() string) {
	fake.HelperResultFunc = func(name string, _ []string) (int, string, bool) {
		if strings.HasPrefix(name, "garm-gcprobe-helper-") {
			return 0, out(), true
		}
		return 0, "", false
	}
}

// newRoundRequest is a request for a round of the daemon's current window.
func newRoundRequest(p *Provider, clk *testClock) hostGCRoundRequest {
	return hostGCRoundRequest{
		ConfigPath:   hostGCTestConfigPath,
		ControllerID: p.controllerID,
		Window:       hostgc.Window(clk.now()),
		Deadline:     time.Now().Add(hostgc.RoundDeadline),
	}
}

// latestResult returns the newest result's summary fields, or fails.
func latestResult(t *testing.T, fake *docker.FakeClient) map[string]string {
	t.Helper()
	n := newestSummary(ownedContainers(t, fake, hostgc.RoleResult))
	if n == nil {
		t.Fatal("no result container")
	}
	out := map[string]string{}
	for k, v := range n.Labels {
		if f, ok := strings.CutPrefix(k, hostgc.LabelSummaryPrefix); ok {
			out[f] = v
		}
	}
	return out
}

// volumeCount is the number of volumes on the fake daemon.
func volumeCount(t *testing.T, fake *docker.FakeClient) int {
	t.Helper()
	resp, err := fake.VolumeList(context.Background(), volume.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(resp.Volumes)
}

// publishNow publishes p's protection record in the daemon's current window.
func publishNow(t *testing.T, p *Provider, clk *testClock) {
	t.Helper()
	o := hostGCObservation{now: clk.now(), window: hostgc.Window(clk.now()), image: p.cfg.RunnerImage}
	if err := p.publishProtection(context.Background(), o); err != nil {
		t.Fatal(err)
	}
}

func TestHostGCRunSkipsWhenPeerOwnsWindow(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	ctx := context.Background()
	o, err := p.observeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if won, err := p.claimHostGCRound(ctx, o); err != nil || !won {
		t.Fatalf("peer claim = %v, %v", won, err)
	}

	var out bytes.Buffer
	if code := p.claimAndRunRound(newRoundRequest(p, clk), true, &out); code != hostGCExitOK {
		t.Fatalf("exit = %d, want 0 when a peer owns the window", code)
	}
	if !strings.Contains(out.String(), "another process owns the round") {
		t.Fatalf("output %q does not say why it skipped", out.String())
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleResult)); n != 0 {
		t.Fatalf("a skipped run wrote %d results", n)
	}
}

func TestHostGCRoundLogOnly(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(800000) })
	leaked := plantLeakedHelper(t, fake, p)
	ctx := context.Background()
	publishNow(t, p, clk)
	volumesBefore := volumeCount(t, fake)

	var out bytes.Buffer
	if code := p.claimAndRunRound(newRoundRequest(p, clk), true, &out); code != hostGCExitOK {
		t.Fatalf("exit = %d: %s", code, out.String())
	}
	sum := latestResult(t, fake)
	for k, want := range map[string]string{
		"mode": "log", "reads": "ok", "protection": "ok", "guard": guardHeld, "probe": "fresh",
		"pressure": string(hostgc.LevelNone), "deadline_hit": "false", "wiped": "0", "images_removed": "0",
		"housekeeping": "reaper",
	} {
		if sum[k] != want {
			t.Errorf("summary %s = %q, want %q (summary %v)", k, sum[k], want, sum)
		}
	}
	if _, err := fake.ContainerInspect(ctx, leaked); err == nil {
		t.Error("the round runs the moved housekeeping: the leaked helper must be reaped")
	}
	if _, err := fake.ContainerInspect(ctx, spec.DindSlotPruneClaimName); err == nil {
		t.Error("the round must release the burst guard")
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleProbeResult)); n != 1 {
		t.Errorf("%d probe results, want 1", n)
	}
	// Log mode adds only the probe volume; it removes no volume.
	if after := volumeCount(t, fake); after != volumesBefore+1 {
		t.Errorf("volumes %d -> %d, want only the probe volume added", volumesBefore, after)
	}
}

func TestHostGCRoundIsLogOnlyForVolumesWhenAReadFails(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(800000) })
	publishNow(t, p, clk)
	fake.ImageListErr = errors.New("daemon busy")
	recordsBefore := len(recordVolumes(t, fake))

	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	sum := latestResult(t, fake)
	if sum["reads"] == "ok" || sum["volumes"] != "log_only" {
		t.Fatalf("summary = %v, want a failed read and log-only volumes", sum)
	}
	if n := len(recordVolumes(t, fake)); n != recordsBefore {
		t.Fatalf("a round with a failed read wrote %d records", n-recordsBefore)
	}
}

func TestHostGCRoundIsLogOnlyWhileAnActiveControllerIsUnpublished(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(800000) })
	// Another controller ran a job recently but publishes no record (an older provider).
	other, err := New(fake, p.cfg, "controller-old")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.createOwned(context.Background(), "garm-old-stamp-1", p.cfg.RunnerImage, hostgc.OwnedLabels("controller-old", "throttle-stamp")); err != nil {
		t.Fatal(err)
	}

	if err := p.runHostGCRound(context.Background(), newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	sum := latestResult(t, fake)
	if sum["protection"] != "unpublished" || sum["volumes"] != "log_only" {
		t.Fatalf("summary = %v, want unpublished protection and log-only volumes", sum)
	}
}

func TestHostGCRoundCarriesNoticesForward(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(800000) })
	ctx := context.Background()

	if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	clk.advance(hostgc.Interval)
	p.cfg.Logging.File = "/var/log/garm/provider.log"
	if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	results := ownedContainers(t, fake, hostgc.RoleResult)
	if len(results) != 1 {
		t.Fatalf("%d results, want only the newest", len(results))
	}
	n, ok := hostgc.ParseNotices(results[0].Labels)[hostgc.NoticeNoLogFile]
	if !ok || !n.First.Equal(hostGCT0) {
		t.Fatalf("the no_log_file notice must be carried forward from the first round, got %+v", n)
	}
}

// writeHostGCConfig writes a provider config with [host_gc].mode = mode ("" keeps
// the default) and returns its path.
func writeHostGCConfig(t *testing.T, mode string) string {
	t.Helper()
	body := "runner_image = \"" + pinnedTestRunner + "\"\n"
	if mode != "" {
		body += "\n[host_gc]\nmode = \"" + mode + "\"\n"
	}
	path := filepath.Join(t.TempDir(), "provider.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// useFakeRoundClient makes rounds and `host-gc` commands use fake.
func useFakeRoundClient(t *testing.T, fake *docker.FakeClient) {
	t.Helper()
	prev := newHostGCClient
	newHostGCClient = func(string) (docker.Client, error) { return fake, nil }
	t.Cleanup(func() { newHostGCClient = prev })
}

func TestHostGCRunAndDetachedRoundShareOneRound(t *testing.T) {
	_, fake, clk, _ := newHostGCProvider(t)
	fake.PresentImages[pinnedTestRunner] = true
	answerProbe(fake, func() string { return probeOutput(800000) })
	useFakeRoundClient(t, fake)
	cfgPath := writeHostGCConfig(t, "")
	const ctrl = "controller-run"

	// `host-gc run` claims the window and runs the round.
	var out bytes.Buffer
	if code := RunHostGCOnce(cfgPath, ctrl, &out); code != hostGCExitOK {
		t.Fatalf("run exit = %d: %s", code, out.String())
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleRoundStamp)); n != 1 {
		t.Fatalf("%d round stamps, want the run's claim", n)
	}
	runSum := latestResult(t, fake)

	// A second run in the same window skips with exit 0.
	out.Reset()
	if code := RunHostGCOnce(cfgPath, ctrl, &out); code != hostGCExitOK || !strings.Contains(out.String(), "skipping") {
		t.Fatalf("second run = %d, %q", code, out.String())
	}

	// The detached round of the next window, claimed by its caller, runs the same code.
	clk.advance(hostgc.Interval)
	req := hostGCRoundRequest{ConfigPath: cfgPath, ControllerID: ctrl, Window: hostgc.Window(clk.now()), Deadline: time.Now().Add(hostgc.RoundDeadline)}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if code := RunHostGCRound(bytes.NewReader(raw)); code != hostGCExitOK {
		t.Fatalf("detached exit = %d", code)
	}
	detSum := latestResult(t, fake)
	if detSum["window"] != strconv.FormatInt(req.Window, 10) {
		t.Fatalf("detached result window = %s, want %d", detSum["window"], req.Window)
	}
	for _, k := range []string{"mode", "window", "reads", "protection", "volumes", "images", "guard", "pressure", "housekeeping", "deadline_hit", "duration_ms"} {
		if runSum[k] == "" || detSum[k] == "" {
			t.Fatalf("summary field %s missing:\nrun      %v\ndetached %v", k, runSum, detSum)
		}
	}
	if runSum["protection"] != hostgc.ProtectionOK || detSum["protection"] != hostgc.ProtectionOK {
		t.Fatalf("both rounds publish the entry from their config path: run %s, detached %s", runSum["protection"], detSum["protection"])
	}
}

func TestRunHostGCOnceEdges(t *testing.T) {
	_, fake, _, _ := newHostGCProvider(t)
	fake.PresentImages[pinnedTestRunner] = true
	useFakeRoundClient(t, fake)

	var out bytes.Buffer
	if code := RunHostGCOnce(writeHostGCConfig(t, "off"), "c", &out); code != hostGCExitOK || !strings.Contains(out.String(), "nothing to do") {
		t.Fatalf("mode off = %d, %q", code, out.String())
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleRoundStamp)); n != 0 {
		t.Fatal("mode off claims nothing")
	}
	if code := RunHostGCOnce(filepath.Join(t.TempDir(), "absent.toml"), "c", &out); code == hostGCExitOK {
		t.Fatal("a missing config must fail")
	}
	if code := RunHostGCOnce(writeHostGCConfig(t, ""), "", &out); code == hostGCExitOK {
		t.Fatal("a missing controller ID must fail")
	}

	fake.InfoErr = errors.New("connection refused")
	if code := RunHostGCOnce(writeHostGCConfig(t, ""), "c", &out); code != hostGCExitDaemon {
		t.Fatalf("a daemon error = %d, want %d", code, hostGCExitDaemon)
	}
}

func TestRunHostGCOnceSaysWhatToDoOnAFullDisk(t *testing.T) {
	const advice = "Free some by hand"
	run := func(t *testing.T, createErr error) string {
		_, fake, _, _ := newHostGCProvider(t)
		fake.PresentImages[pinnedTestRunner] = true
		useFakeRoundClient(t, fake)
		fake.CreateErr = createErr
		var out bytes.Buffer
		if code := RunHostGCOnce(writeHostGCConfig(t, ""), "c", &out); code != hostGCExitDaemon {
			t.Fatalf("exit = %d, want %d", code, hostGCExitDaemon)
		}
		return out.String()
	}
	for store, noSpace := range noSpaceErrors {
		t.Run(store, func(t *testing.T) {
			if out := run(t, errors.New(noSpace)); !strings.Contains(out, noSpace) || !strings.Contains(out, "no round ran") || !strings.Contains(out, advice) {
				t.Fatalf("output = %q, want the cause and what to do", out)
			}
		})
	}
	if out := run(t, errors.New("daemon busy")); strings.Contains(out, advice) {
		t.Fatalf("output = %q names a full disk for another error", out)
	}
}

func TestRunHostGCRoundRejectsBadRequests(t *testing.T) {
	now := time.Now()
	for name, req := range map[string]hostGCRoundRequest{
		"relative path": {ConfigPath: "provider.toml", ControllerID: "c", Deadline: now.Add(time.Minute)},
		"no controller": {ConfigPath: "/p.toml", Deadline: now.Add(time.Minute)},
		"past deadline": {ConfigPath: "/p.toml", ControllerID: "c", Deadline: now.Add(-time.Second)},
		"far deadline":  {ConfigPath: "/p.toml", ControllerID: "c", Deadline: now.Add(time.Hour)},
	} {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		if code := RunHostGCRound(bytes.NewReader(raw)); code != hostGCExitRequest {
			t.Errorf("%s: exit = %d, want %d", name, code, hostGCExitRequest)
		}
	}
	if code := RunHostGCRound(strings.NewReader("{not json")); code != hostGCExitRequest {
		t.Errorf("malformed JSON: exit = %d", code)
	}
}

func TestRunHostGCCommand(t *testing.T) {
	var gotPath, gotCtrl string
	prev := runHostGCOnceFn
	runHostGCOnceFn = func(path, ctrl string, _ io.Writer) int {
		gotPath, gotCtrl = path, ctrl
		return hostGCExitOK
	}
	t.Cleanup(func() { runHostGCOnceFn = prev })
	t.Setenv("GARM_PROVIDER_CONFIG_FILE", "/env/provider.toml")
	t.Setenv("GARM_CONTROLLER_ID", "")

	var stdout, stderr bytes.Buffer
	if code := RunHostGCCommand([]string{"run", "--controller", "ctrl-1"}, &stdout, &stderr); code != hostGCExitOK {
		t.Fatalf("run = %d: %s", code, stderr.String())
	}
	if gotPath != "/env/provider.toml" || gotCtrl != "ctrl-1" {
		t.Fatalf("run got %q, %q", gotPath, gotCtrl)
	}
	if code := RunHostGCCommand([]string{"run", "--config", "/flag.toml", "--controller", "c2"}, &stdout, &stderr); code != hostGCExitOK || gotPath != "/flag.toml" {
		t.Fatalf("--config must override the environment, got %q", gotPath)
	}
	for _, args := range [][]string{nil, {"run"}, {"frob"}, {"status", "extra"}, {"run", "--nope"}} {
		if code := RunHostGCCommand(args, &stdout, &stderr); code != hostGCExitRequest {
			t.Errorf("%v: exit = %d, want %d", args, code, hostGCExitRequest)
		}
	}
	t.Setenv("GARM_PROVIDER_CONFIG_FILE", "")
	if code := RunHostGCCommand([]string{"status"}, &stdout, &stderr); code != hostGCExitRequest {
		t.Error("status without a config must fail")
	}
}

func TestHostGCStatus(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	ctx := context.Background()
	var out bytes.Buffer
	if err := HostGCStatus(ctx, fake, "", &out); err != nil || !strings.Contains(out.String(), "no host GC result") {
		t.Fatalf("empty status = %v, %q", err, out.String())
	}

	answerProbe(fake, func() string { return probeOutput(800000) })
	if err := p.runHostGCRound(ctx, newRoundRequest(p, clk)); err != nil {
		t.Fatal(err)
	}
	other, err := New(fake, p.cfg, "controller-other", WithConfigPath(hostGCTestConfigPath))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.runHostGCRound(ctx, newRoundRequest(other, clk)); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := HostGCStatus(ctx, fake, "", &out); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"controller controller-abc", "controller controller-other", "pressure", hostgc.NoticeNoLogFile} {
		if !strings.Contains(s, want) {
			t.Fatalf("status output lacks %q:\n%s", want, s)
		}
	}
	out.Reset()
	if err := HostGCStatus(ctx, fake, "controller-other", &out); err != nil || strings.Contains(out.String(), "controller-abc") {
		t.Fatalf("filtered status = %v:\n%s", err, out.String())
	}

	var stdout, stderr bytes.Buffer
	fake.ContainerListErr = errors.New("daemon gone")
	if code := printHostGCStatus(fake, "", &stdout, &stderr); code != hostGCExitDaemon {
		t.Fatalf("status on a daemon error = %d", code)
	}
}

func TestHostGCRoundReplacesANotStartedPlaceholder(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availSoft) })
	req := newRoundRequest(p, clk)
	// A provider call on a host without a reaper wrote its placeholder in this window
	// before a foreground `host-gc run` got there.
	o := hostGCObservation{now: clk.now(), window: req.Window, image: p.cfg.RunnerImage}
	p.noteRoundNotStarted(context.Background(), o, hostgc.NoticeNoReaper, "test")
	if s := latestResult(t, fake); s["round"] != "not_started" {
		t.Fatalf("placeholder not written: %v", s)
	}

	if err := p.runHostGCRound(context.Background(), req); err != nil {
		t.Fatalf("a completed round must replace the placeholder, got %v", err)
	}
	s := latestResult(t, fake)
	if s["round"] == "not_started" || s["pressure"] != string(hostgc.LevelSoft) {
		t.Fatalf("result = %v", s)
	}
	list, err := p.listOwned(context.Background(), hostgc.RoleResult, p.controllerID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("want one result container, got %d", len(list))
	}
	labels := list[0].Labels
	if _, ok := hostgc.ParseNotices(labels)[hostgc.NoticeNoReaper]; !ok {
		t.Fatalf("the placeholder's notice must be kept, labels = %v", labels)
	}
	// The placeholder is built from the runner image, which may declare a VOLUME.
	if len(fake.KeptVolumes) != 0 {
		t.Errorf("containers removed without their anonymous volumes: %v", fake.KeptVolumes)
	}
}

func TestHostGCRoundDoesNotReplaceACompletedResult(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	answerProbe(fake, func() string { return probeOutput(availSoft) })
	req := newRoundRequest(p, clk)
	if err := p.runHostGCRound(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if err := p.runHostGCRound(context.Background(), req); err == nil {
		t.Fatal("a second completed result in one window must still be refused")
	}
}
