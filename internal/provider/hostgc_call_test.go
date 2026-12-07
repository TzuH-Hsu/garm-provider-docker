package provider

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/volume"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// hostGCT0 is the fake daemon's clock at the start of a host GC test, 30 s into a
// window.
var hostGCT0 = time.Date(2026, 12, 1, 10, 0, 30, 0, time.UTC)

const hostGCTestConfigPath = "/etc/garm/garm-provider-docker.toml"

// testClock is a settable daemon clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// roundStarts records the requests handed to startHostGCRound.
type roundStarts struct {
	mu   sync.Mutex
	reqs []hostGCRoundRequest
	err  error
}

func (s *roundStarts) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// stubRoundStart replaces startHostGCRound for the test.
func stubRoundStart(t *testing.T) *roundStarts {
	t.Helper()
	s := &roundStarts{}
	prev := startHostGCRound
	startHostGCRound = func(req hostGCRoundRequest) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.reqs = append(s.reqs, req)
		return s.err
	}
	t.Cleanup(func() { startHostGCRound = prev })
	return s
}

// newHostGCProvider is a provider with [host_gc] at its defaults (mode "log"), a
// config path, the runner image present, a settable daemon clock and a reaping PID 1.
func newHostGCProvider(t *testing.T) (*Provider, *docker.FakeClient, *testClock, *roundStarts) {
	t.Helper()
	p, fake := newTestProvider(t)
	p.cfg.HostGC = config.DefaultHostGC()
	p.configPath = hostGCTestConfigPath
	fake.PresentImages[p.cfg.RunnerImage] = true
	clk := &testClock{t: hostGCT0}
	fake.Now = clk.now
	withReaperCheck(t, true, "docker-init")
	return p, fake, clk, stubRoundStart(t)
}

// ownedContainers lists the host GC containers of role for any controller.
func ownedContainers(t *testing.T, fake *docker.FakeClient, role string) []container.Summary {
	t.Helper()
	list, err := fake.ContainerList(context.Background(), container.ListOptions{All: true,
		Filters: filters.NewArgs(filters.Arg("label", spec.LabelRole+"="+role))})
	if err != nil {
		t.Fatalf("list %s: %v", role, err)
	}
	return list
}

// recordVolumes lists the record volumes.
func recordVolumes(t *testing.T, fake *docker.FakeClient) []*volume.Volume {
	t.Helper()
	resp, err := fake.VolumeList(context.Background(), volume.ListOptions{
		Filters: filters.NewArgs(filters.Arg("label", spec.LabelResource+"="+hostgc.ResourceRecord))})
	if err != nil {
		t.Fatalf("list records: %v", err)
	}
	return resp.Volumes
}

// inlineHousekeepingRan reports whether the call ran the throttled cache GC itself.
func inlineHousekeepingRan(t *testing.T, fake *docker.FakeClient, p *Provider) bool {
	t.Helper()
	_, err := fake.ContainerInspect(context.Background(), spec.ThrottleStampName(p.controllerID, spec.StampCacheGC))
	return err == nil
}

func TestHousekeepModeOffStaysInline(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(p *Provider)
	}{
		{"mode off", func(p *Provider) { p.cfg.HostGC.Mode = config.HostGCModeOff }},
		{"hand-built config", func(p *Provider) { p.cfg.HostGC = config.HostGC{} }},
		{"no config path", func(p *Provider) { p.configPath = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, fake, _, starts := newHostGCProvider(t)
			tc.set(p)
			p.housekeep(context.Background(), "ListInstances")
			if !inlineHousekeepingRan(t, fake, p) {
				t.Fatal("the housekeeping must run inline")
			}
			if starts.count() != 0 {
				t.Fatal("no round may start")
			}
			for _, role := range []string{hostgc.RoleRoundStamp, hostgc.RoleProtection, hostgc.RoleResult} {
				if n := len(ownedContainers(t, fake, role)); n != 0 {
					t.Fatalf("%d %s containers, want none", n, role)
				}
			}
			if n := len(recordVolumes(t, fake)); n != 0 {
				t.Fatalf("%d records, want none", n)
			}
		})
	}
}

func TestHousekeepStartsOneRoundPerWindow(t *testing.T) {
	p, fake, clk, starts := newHostGCProvider(t)
	p.cfg.Logging.File = "/var/log/garm/provider.log"
	ctx := context.Background()

	p.housekeep(ctx, "ListInstances")
	if inlineHousekeepingRan(t, fake, p) {
		t.Fatal("with a round started, the call must not run the housekeeping inline")
	}
	if starts.count() != 1 {
		t.Fatalf("%d rounds started, want 1", starts.count())
	}
	req := starts.reqs[0]
	if req.ConfigPath != hostGCTestConfigPath || req.ControllerID != p.controllerID || req.Window != hostgc.Window(hostGCT0) {
		t.Fatalf("request = %+v", req)
	}
	if req.LogFile != p.cfg.Logging.File {
		t.Fatalf("the round must log where the call logs, got %q", req.LogFile)
	}
	if err := req.validate(time.Now()); err != nil {
		t.Fatalf("the request must validate: %v", err)
	}

	// A peer in the same window gets 409 on the stamp.
	peer, _ := New(fake, p.cfg, p.controllerID, WithConfigPath(hostGCTestConfigPath))
	peer.housekeep(ctx, "CreateInstance")
	if starts.count() != 1 {
		t.Fatalf("a second round started in one window")
	}

	clk.advance(hostgc.Interval)
	p.housekeep(ctx, "ListInstances")
	if starts.count() != 2 {
		t.Fatalf("the next window must start a round")
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleRoundStamp)); n != 1 {
		t.Fatalf("%d round stamps, want only the newest", n)
	}
}

func TestHousekeepWithoutReaperRunsInlineAndNotesItDaily(t *testing.T) {
	p, fake, clk, starts := newHostGCProvider(t)
	withReaperCheck(t, false, "sh")
	ctx := context.Background()

	p.housekeep(ctx, "ListInstances")
	if !inlineHousekeepingRan(t, fake, p) || starts.count() != 0 {
		t.Fatal("without a reaper the call runs the housekeeping inline and starts no round")
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleProtection)); n != 1 {
		t.Fatalf("the protection record is still published, got %d", n)
	}
	results := ownedContainers(t, fake, hostgc.RoleResult)
	if len(results) != 1 {
		t.Fatalf("%d results, want 1", len(results))
	}
	l := results[0].Labels
	if l[hostgc.LabelSummaryPrefix+"round"] != "not_started" || l[hostgc.LabelSummaryPrefix+"reason"] != hostgc.NoticeNoReaper {
		t.Fatalf("result labels = %v", l)
	}
	if _, ok := hostgc.ParseNotices(l)[hostgc.NoticeNoLogFile]; !ok {
		t.Fatal("a host without [logging].file must get the no_log_file notice")
	}

	clk.advance(hostgc.Interval)
	p.housekeep(ctx, "ListInstances")
	if n := len(ownedContainers(t, fake, hostgc.RoleResult)); n != 1 || summaryName(ownedContainers(t, fake, hostgc.RoleResult)[0]) != summaryName(results[0]) {
		t.Fatal("the notice is recorded at most once a day")
	}

	clk.advance(hostGCNotStartedEvery)
	p.housekeep(ctx, "ListInstances")
	got := ownedContainers(t, fake, hostgc.RoleResult)
	if len(got) != 1 || summaryName(got[0]) == summaryName(results[0]) {
		t.Fatal("a day later the notice is recorded again, replacing the old result")
	}
}

func TestHousekeepStartFailureFallsBackInline(t *testing.T) {
	p, fake, _, starts := newHostGCProvider(t)
	starts.err = errors.New("exec format error")

	p.housekeep(context.Background(), "CreateInstance")
	if !inlineHousekeepingRan(t, fake, p) {
		t.Fatal("a round that cannot start leaves the housekeeping inline")
	}
	results := ownedContainers(t, fake, hostgc.RoleResult)
	if len(results) != 1 || results[0].Labels[hostgc.LabelSummaryPrefix+"reason"] != hostgc.NoticeStartFailed {
		t.Fatalf("results = %+v", results)
	}
}

func TestHousekeepWithoutRunnerImageRunsInline(t *testing.T) {
	p, fake, _, starts := newHostGCProvider(t)
	fake.PresentImages[p.cfg.RunnerImage] = false

	leaked := plantLeakedHelper(t, fake, p)

	p.housekeep(context.Background(), "ListInstances")
	if starts.count() != 0 {
		t.Fatal("without the runner image no round can start")
	}
	if _, err := fake.ContainerInspect(context.Background(), leaked); err == nil {
		t.Fatal("the housekeeping must run inline, unthrottled, and reap the leaked helper")
	}
}

// plantLeakedHelper creates an exited cache helper of p with no created-at label,
// which the leaked-helper reaper removes, and returns its ID.
func plantLeakedHelper(t *testing.T, fake *docker.FakeClient, p *Provider) string {
	t.Helper()
	labels := p.helperLabels()
	delete(labels, spec.LabelCreatedAt)
	resp, err := fake.ContainerCreate(context.Background(), &container.Config{Image: "x", Labels: labels}, nil, nil, nil, "garm-cache-helper-leaked")
	if err != nil {
		t.Fatal(err)
	}
	fake.SetState(resp.ID, "exited", false)
	return resp.ID
}

func TestHousekeepObservationIsBounded(t *testing.T) {
	p, fake, _, starts := newHostGCProvider(t)
	var limit time.Duration
	fake.InfoHook = func(ctx context.Context) error {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Error("the observation must run under a deadline")
			return nil
		}
		limit = time.Until(dl)
		return context.DeadlineExceeded
	}

	p.housekeep(context.Background(), "ListInstances")
	if limit <= 0 || limit > hostGCObserveTimeout {
		t.Fatalf("observation deadline %v, want within %v", limit, hostGCObserveTimeout)
	}
	if starts.count() != 0 || inlineHousekeepingRan(t, fake, p) {
		t.Fatal("a daemon that does not answer in time skips the call's housekeeping")
	}
}

func TestPublishProtection(t *testing.T) {
	p, fake, clk, _ := newHostGCProvider(t)
	ctx := context.Background()
	o, err := p.observeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := p.publishProtection(ctx, o); err != nil {
		t.Fatal(err)
	}
	prots := ownedContainers(t, fake, hostgc.RoleProtection)
	if len(prots) != 1 || prots[0].Labels[hostgc.LabelConfigKey] != hostgc.ConfigKey(hostGCTestConfigPath) {
		t.Fatalf("protections = %+v", prots)
	}
	recs := recordVolumes(t, fake)
	if len(recs) != 1 || recs[0].Labels[hostgc.LabelRecordKind] != string(hostgc.KindImageCurrent) {
		t.Fatalf("records = %+v", recs)
	}

	// Fresh and unchanged: nothing new.
	if err := p.publishProtection(ctx, o); err != nil {
		t.Fatal(err)
	}
	if n := len(ownedContainers(t, fake, hostgc.RoleProtection)); n != 1 || len(recordVolumes(t, fake)) != 1 {
		t.Fatal("an unchanged, fresh record is not republished")
	}

	// The config changes within the window: the window's record is replaced.
	oldFP := prots[0].Labels[hostgc.LabelFingerprint]
	p.cfg.Cache.Generation += "-next"
	if err := p.publishProtection(ctx, o); err != nil {
		t.Fatal(err)
	}
	prots = ownedContainers(t, fake, hostgc.RoleProtection)
	if len(prots) != 1 || prots[0].Labels[hostgc.LabelFingerprint] == oldFP {
		t.Fatalf("a changed config must replace this window's record, got %+v", prots)
	}

	// A new runner image in a later window: a new record and an image-current record.
	clk.advance(hostgc.Interval)
	newImage := "ghcr.io/example/runner@sha256:feedface"
	fake.PresentImages[newImage] = true
	p.cfg.RunnerImage = newImage
	o2, err := p.observeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.publishProtection(ctx, o2); err != nil {
		t.Fatal(err)
	}
	prots = ownedContainers(t, fake, hostgc.RoleProtection)
	if len(prots) != 1 || summaryName(prots[0]) != hostgc.ProtectionName(p.controllerID, hostgc.ConfigKey(hostGCTestConfigPath), o2.window) {
		t.Fatalf("only the newest window's record stays, got %+v", prots)
	}
	if n := len(recordVolumes(t, fake)); n != 2 {
		t.Fatalf("%d records, want 2 image-current", n)
	}
}

func TestPublishProtectionWritesNoRecordsOnUnreadableHistory(t *testing.T) {
	p, fake, _, _ := newHostGCProvider(t)
	ctx := context.Background()
	o, err := p.observeNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A malformed record of this controller and config key fails the read.
	if _, err := fake.VolumeCreate(ctx, volume.CreateOptions{Name: "garm-gcrecord-bad", Labels: map[string]string{
		spec.LabelManaged: "true", spec.LabelResource: hostgc.ResourceRecord, spec.LabelControllerID: p.controllerID,
		hostgc.LabelConfigKey: hostgc.ConfigKey(hostGCTestConfigPath), hostgc.LabelRecordKind: "nope",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := p.publishProtection(ctx, o); err == nil {
		t.Fatal("an unreadable history must fail the record write")
	}
	if n := len(recordVolumes(t, fake)); n != 1 {
		t.Fatalf("%d records, want only the malformed one", n)
	}
}

// TestHostGCRoundRequestCarriesTheEffectiveLogLevel: a detached round logs at the
// level the call resolved from [logging] level and the environment override, so a
// configured debug level shows the round's per-volume and per-image decisions.
func TestHostGCRoundRequestCarriesTheEffectiveLogLevel(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		envUnset   bool
		configured string
		want       string
	}{
		{name: "config level, env unset", envUnset: true, configured: "debug", want: "DEBUG"},
		{name: "config error level, env unset", envUnset: true, configured: "error", want: "ERROR"},
		{name: "env overrides config", env: "warn", configured: "debug", want: "WARN"},
		{name: "unknown env falls back to config", env: "verbose", configured: "debug", want: "DEBUG"},
		{name: "neither set means info", envUnset: true, configured: "", want: "INFO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(logging.LevelEnvVar, tt.env)
			if tt.envUnset {
				if err := os.Unsetenv(logging.LevelEnvVar); err != nil {
					t.Fatal(err)
				}
			}
			p, _, _, starts := newHostGCProvider(t)
			p.cfg.Logging.File = "/var/log/garm/provider.log"
			p.cfg.Logging.Level = tt.configured
			p.housekeep(context.Background(), "ListInstances")
			if starts.count() != 1 {
				t.Fatalf("%d rounds started, want 1", starts.count())
			}
			if got := starts.reqs[0].LogLevel; got != tt.want {
				t.Errorf("request LogLevel = %q, want %q", got, tt.want)
			}
		})
	}
}
