//go:build dockerverify

// The dependency cache and its trust gate (ADR-008) on a real daemon, with the real
// runner image, its production entrypoint and hooks, and the non-root runner user.
// Run with:
//
//	go test -tags dockerverify -v -timeout 25m -run TestVerifyDepCache ./internal/verify/
//
// Only a job is simulated: simjob.sh stands in for Runner.Listener and Runner.Worker,
// and runs the job-started hook and then the steps, with the environment the runner
// gives each and under the conditions the runner applies: a pre: script and an always()
// step run after a failed hook too. Whether GitHub's own events carry what the gate
// expects, and what GitHub shows of a job the gate ended, is the live gate's to show.
//
// The provider runs with [host_gc] mode = "act", which rotation needs, scoped to this
// run's controller ID. No volume can be wiped here, because the shortest grace is
// longer than the test.
package verify

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

const (
	depCacheDir      = "/opt/dep-cache"
	depCacheConfFile = "/etc/garm/dep-cache.conf"
	depTrustedSpecs  = `{"dep_cache":["go"]}`

	// simWorkerKilledExit is simjob.sh's exit status when the hook ended the job by
	// killing the Worker. A hook that only fails makes it 90, after the pre: script and
	// the always() step ran.
	simWorkerKilledExit = 91

	depPushPayload   = `{"repository":{"full_name":"o/r"}}`
	depSameRepoPR    = `{"repository":{"full_name":"o/r"},"pull_request":{"head":{"repo":{"full_name":"o/r"}}}}`
	depForkPR        = `{"repository":{"full_name":"o/r"},"pull_request":{"head":{"repo":{"full_name":"f/r"}}}}`
	depDeletedForkPR = `{"repository":{"full_name":"o/r"},"pull_request":{"head":{"repo":null}}}`

	// depGoStep puts Go on the PATH and checks the sample module out. A job that fills
	// the cache also runs go mod download: a build fetches only the modules this
	// platform needs, and go mod verify wants all of them.
	depGoStep = `export PATH=/usr/local/go/bin:$PATH; cp -R /sample/. .; `
)

// depLab is one run's provider, configuration and repository.
type depLab struct {
	bin, config, controllerID, repoURL, image string
	srv                                       *httptest.Server
	ca                                        []byte
}

// simJob is one simulated job. The zero value is a push by a person.
type simJob struct {
	event, actor, triggeringActor, payload, env, step string
}

func newDepLab(t *testing.T) depLab {
	t.Helper()
	root := repoRoot(t)
	image := "garm-depcache-verify-runner:latest"
	buildDepCacheRunnerImage(t, root, image)

	lab := depLab{
		bin: filepath.Join(t.TempDir(), "garm-provider-docker"), image: image,
		config:       filepath.Join(t.TempDir(), "config.toml"),
		controllerID: randControllerID(t),
		repoURL:      "https://github.com/garm-depcache-verify/repo-" + randHex(t),
		srv:          newMetadataServer(t),
	}
	t.Cleanup(lab.srv.Close)
	lab.ca = caBundlePEM(t, lab.srv)
	build := exec.Command("go", "build", "-o", lab.bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build provider: %v\n%s", err, out)
	}
	writeFile(t, lab.config, depCacheConfig(image))
	t.Cleanup(func() { lab.cleanup(t) })
	return lab
}

// depCacheConfig is a provider config with the dependency cache on, at its defaults,
// and no disk probe.
func depCacheConfig(image string) string {
	return fmt.Sprintf(`docker_host = "unix:///var/run/docker.sock"
runner_image = %q
allow_unpinned_runner_image = true

[host_gc]
mode = "act"
probe_interval_minutes = 0

[dep_cache]
enabled = true
`, image)
}

// buildDepCacheRunnerImage layers a Go toolchain and the job simulator on the real
// runner image, which runnerBaseImageEnv may name already built.
func buildDepCacheRunnerImage(t *testing.T, root, tag string) {
	t.Helper()
	base := os.Getenv(runnerBaseImageEnv)
	if base == "" {
		base = "garm-depcache-verify-noble:latest"
		if out, err := dockerTry(append([]string{"build", "-t", base}, runnerImageBuildArgs(root, "noble")...)...); err != nil {
			t.Fatalf("build runner-images/noble: %v\n%s", err, out)
		}
	}
	goImage := "golang:" + strings.TrimPrefix(strings.Fields(runtime.Version())[0], "go")
	if out, err := dockerTry("build", "-t", tag, "--build-arg", "BASE="+base, "--build-arg", "GO_IMAGE="+goImage,
		filepath.Join(root, "internal", "verify", "testdata", "depcache")); err != nil {
		t.Fatalf("build the dependency cache test image: %v\n%s", err, out)
	}
}

// cleanup removes everything labelled with this run's controller ID. A detached host
// GC round may still be writing records, so it repeats until nothing is left.
func (l depLab) cleanup(t *testing.T) {
	t.Helper()
	label := "label=garm.docker/controller-id=" + l.controllerID
	for range 20 {
		cleanupController(t, l.controllerID)
		time.Sleep(500 * time.Millisecond)
		left := dockerOut(t, "ps", "-aq", "--filter", label) + dockerOut(t, "volume", "ls", "-q", "--filter", label)
		if left == "" {
			return
		}
	}
	t.Errorf("resources of controller %s are left over", l.controllerID)
}

// create starts an instance with the given extra_specs, waits until the entrypoint has
// handed over to the runner, and returns the provider's log.
func (l depLab) create(t *testing.T, name, extraSpecs string) string {
	t.Helper()
	b := cacheBootstrapPayload(name, l.repoURL, l.srv.URL, l.ca)
	b.ExtraSpecs = json.RawMessage(extraSpecs)
	stdout, stderr, code := runProviderIO(t, l.bin, l.config, l.controllerID, "CreateInstance", "", &b)
	if code != 0 {
		t.Fatalf("CreateInstance %s exit=%d, want 0; stdout=%s", name, code, stdout)
	}
	for range 60 {
		if out, err := dockerTry("exec", name, "cat", "/proc/1/comm"); err == nil && strings.TrimSpace(out) == "sleep" {
			return stderr
		}
		time.Sleep(500 * time.Millisecond)
	}
	logs, _ := dockerTry("logs", name)
	t.Fatalf("the entrypoint of %s never started the runner:\n%s", name, logs)
	return ""
}

// run runs one simulated job in the instance and returns its log and exit status.
func (l depLab) run(name string, j simJob) (string, int) {
	if j.event == "" {
		j.event = "push"
	}
	if j.payload == "" {
		j.payload = depPushPayload
	}
	cmd := exec.Command("docker", "exec", "-u", "runner",
		"-e", "SIM_EVENT="+j.event, "-e", "SIM_ACTOR="+j.actor,
		"-e", "SIM_TRIGGERING_ACTOR="+j.triggeringActor, "-e", "SIM_PAYLOAD="+j.payload,
		"-e", "SIM_JOB_ENV="+j.env, name, "simjob", j.step)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), 0
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// mustRun runs a job that must pass, and returns its log.
func (l depLab) mustRun(t *testing.T, name string, j simJob) string {
	t.Helper()
	out, code := l.run(name, j)
	if code != 0 {
		t.Fatalf("job on %s exit=%d, want 0:\n%s", name, code, out)
	}
	return out
}

// mustStop runs a job the trust gate must end for reason, before any step runs,
// whatever the step's condition, and with the reason left for the Listener to report.
func (l depLab) mustStop(t *testing.T, name, reason string, j simJob) {
	t.Helper()
	j.step = "echo STEP-RAN"
	out, code := l.run(name, j)
	if code != simWorkerKilledExit || strings.Contains(out, "-RAN") {
		t.Errorf("exit=%d, want the gate to end the job before any step:\n%s", code, out)
	}
	for _, prefix := range []string{"::error title=Dependency cache trust gate::", "job annotation: Dependency cache trust gate: "} {
		if !slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool {
			return strings.HasPrefix(l, prefix) && strings.Contains(l, "("+reason+")")
		}) {
			t.Errorf("no line starts with %q and names the reason %q:\n%s", prefix, reason, out)
		}
	}
}

// The subtests share instances and run in order: the gate's refusals come first, on a
// volume no trusted job has touched, so an untrusted job that got past the gate would
// leave a directory behind.
func TestVerifyDepCache(t *testing.T) {
	lab := newDepLab(t)
	log := lab.create(t, "depcache-a", depTrustedSpecs)
	if !strings.Contains(log, "dep_cache=mounted") || !strings.Contains(log, "gate=fail") {
		t.Fatalf("the create did not mount a gated dependency cache:\n%s", log)
	}
	t.Run("runner trusts GARM's CA bundle", func(t *testing.T) { verifyCABundle(t, "depcache-a") })
	t.Run("gate stops untrusted jobs", func(t *testing.T) { verifyDepGateStops(t, lab) })
	t.Run("runner user cannot change the settings", func(t *testing.T) { verifyDepConf(t) })
	t.Run("gate passes trusted jobs", func(t *testing.T) { verifyDepGatePasses(t, lab) })
	t.Run("a later job builds offline", func(t *testing.T) { verifyDepReuse(t, lab) })
	t.Run("concurrent jobs share the volume", func(t *testing.T) { verifyDepConcurrency(t, lab) })
	t.Run("tiers do not share", func(t *testing.T) { verifyDepTiers(t, lab) })
	t.Run("damage is redirected", func(t *testing.T) { verifyDepDamage(t, lab) })
	t.Run("rotation", func(t *testing.T) { verifyDepRotation(t, lab) })
	t.Run("image without the capability label", func(t *testing.T) { verifyDepUnlabelledImage(t, lab) })
}

// verifyCABundle checks that the metadata server's self-signed certificate, which GARM's
// CA bundle holds here, is in the runner's system store and in the runner's environment.
func verifyCABundle(t *testing.T, name string) {
	const bundle = "/usr/local/share/ca-certificates/garm/bundle.pem"
	if out, err := execRunner(name, "openssl", "verify", "-CApath", "/etc/ssl/certs", bundle); err != nil {
		logs, _ := dockerTry("logs", name)
		t.Errorf("the system store does not trust the bundle: %v\n%s\n%s", err, out, logs)
	}
	if env, err := execRunner(name, "cat", "/proc/1/environ"); err != nil || !strings.Contains(env, "NODE_EXTRA_CA_CERTS="+bundle) {
		t.Errorf("the runner's environment lacks NODE_EXTRA_CA_CERTS (error %v)", err)
	}
}

func verifyDepGateStops(t *testing.T, lab depLab) {
	const disarm = "GARM_DEP_CACHE_DIR=\nGARM_DEP_CACHE_TIER=untrusted\nGARM_DEP_CACHE_UNTRUSTED=allow"
	cases := map[string]struct {
		reason string
		job    simJob
	}{
		"fork pull request":         {"fork", simJob{event: "pull_request", payload: depForkPR}},
		"deleted fork":              {"fork", simJob{event: "pull_request", payload: depDeletedForkPR}},
		"pull_request_target":       {"event", simJob{event: "pull_request_target", payload: depSameRepoPR}},
		"issue_comment":             {"event", simJob{event: "issue_comment"}},
		"bot actor":                 {"actor", simJob{event: "pull_request", actor: "dependabot[bot]", payload: depSameRepoPR}},
		"person's run rerun by bot": {"actor", simJob{triggeringActor: "renovate[bot]"}},
		"pull request without one":  {"payload", simJob{event: "pull_request", payload: "{}"}},
		"missing payload":           {"payload", simJob{payload: "none"}},
		"unparsable payload":        {"payload", simJob{payload: "{"}},
		"workflow env":              {"fork", simJob{event: "pull_request", payload: depForkPR, env: disarm}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) { lab.mustStop(t, "depcache-a", tc.reason, tc.job) })
	}
	// job_hooks = "off" turns the damage checks off, not the gate.
	lab.create(t, "depcache-hooksoff", `{"dep_cache":["go"],"job_hooks":"off"}`)
	lab.mustStop(t, "depcache-hooksoff", "fork", simJob{event: "pull_request", payload: depForkPR})
	// A gate that cannot decide ends the job as well, even a trusted one.
	dockerOut(t, "exec", "-u", "root", "depcache-hooksoff", "rm", "/opt/garm/hooks/dep-cache.sh")
	lab.mustStop(t, "depcache-hooksoff", "check_failed", simJob{})
	dockerOut(t, "exec", "-u", "root", "depcache-hooksoff", "rm", depCacheConfFile)
	lab.mustStop(t, "depcache-hooksoff", depCacheConfFile, simJob{})

	if out := dockerOut(t, "exec", "depcache-a", "ls", "-A", depCacheDir); out != "" {
		t.Errorf("a stopped job changed the volume: %q", out)
	}
}

func verifyDepConf(t *testing.T) {
	if got := dockerOut(t, "exec", "depcache-a", "stat", "-c", "%U:%G %a", "/etc/garm", depCacheConfFile); got != "root:root 755\nroot:root 444" {
		t.Errorf("settings ownership and modes = %q", got)
	}
	for _, c := range []string{
		"echo x > " + depCacheConfFile, "rm -f " + depCacheConfFile,
		"mv /etc/garm /etc/garm2", "touch /etc/garm/x",
	} {
		if out, err := execRunner("depcache-a", "sh", "-c", c); err == nil {
			t.Errorf("the runner user could run %q: %s", c, out)
		}
	}
}

func verifyDepGatePasses(t *testing.T, lab depLab) {
	for name, j := range map[string]simJob{
		"push":                    {},
		"workflow_dispatch":       {event: "workflow_dispatch"},
		"schedule":                {event: "schedule"},
		"same-repository request": {event: "pull_request", payload: depSameRepoPR},
	} {
		j.step = "echo STEP-RAN"
		if out := lab.mustRun(t, "depcache-a", j); !strings.Contains(out, "STEP-RAN") || strings.Contains(out, "::") {
			t.Errorf("%s: want the step to run without an annotation:\n%s", name, out)
		}
	}
}

func verifyDepReuse(t *testing.T, lab depLab) {
	out := lab.mustRun(t, "depcache-a", simJob{step: depGoStep + `go env GOMODCACHE GOCACHE; ls -A "$GOMODCACHE" "$GOCACHE"; echo FILL; ` +
		"go mod download && go build ./... && go test ./..."})
	mod, build := depCacheDir+"/go/mod", depCacheDir+"/go/build"
	if !strings.HasPrefix(out, mod+"\n"+build+"\n"+build+":\n\n"+mod+":\nFILL\n") {
		t.Errorf("the first job did not start with an empty cache under %s:\n%s", depCacheDir, out)
	}
	if out, code := runProvider(t, lab.bin, lab.config, lab.controllerID, "DeleteInstance", "depcache-a", nil); code != 0 {
		t.Fatalf("DeleteInstance exit=%d: %s", code, out)
	}
	if log := lab.create(t, "depcache-b", depTrustedSpecs); !strings.Contains(log, "hit=true") {
		t.Errorf("the second create did not reuse the volume:\n%s", log)
	}
	out = lab.mustRun(t, "depcache-b", simJob{
		env:  "GOPROXY=off",
		step: depGoStep + "go build ./... && go test ./... && go mod verify",
	})
	if strings.Contains(out, "go: downloading") || !strings.Contains(out, "(cached)") {
		t.Errorf("the second job did not run from the warm cache:\n%s", out)
	}
}

// verifyDepConcurrency empties the volume, then has two runners download and build on
// it at the same time.
func verifyDepConcurrency(t *testing.T, lab depLab) {
	lab.create(t, "depcache-c", depTrustedSpecs)
	lab.mustRun(t, "depcache-b", simJob{step: depGoStep + "go clean -cache -modcache"})
	names := []string{"depcache-b", "depcache-c"}
	outs, codes := make([]string, len(names)), make([]int, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			outs[i], codes[i] = lab.run(n, simJob{step: depGoStep + "go mod download && go build ./... && go test ./..."})
		})
	}
	wg.Wait()
	for i, n := range names {
		if codes[i] != 0 {
			t.Errorf("concurrent job on %s exit=%d:\n%s", n, codes[i], outs[i])
		}
	}
	lab.mustRun(t, "depcache-c", simJob{env: "GOPROXY=off", step: depGoStep + "go mod verify"})
}

func verifyDepTiers(t *testing.T, lab depLab) {
	log := lab.create(t, "depcache-u", `{"dep_cache":["go"],"cache_tier":"untrusted"}`)
	if !strings.Contains(log, "gate=none") || !strings.Contains(log, "rotate_days=7") {
		t.Errorf("untrusted-tier create log:\n%s", log)
	}
	for _, dir := range []string{depCacheDir, "/opt/hostedtoolcache", "/opt/pnpm-store"} {
		untrusted, trusted := mountSource(t, "depcache-u", dir), mountSource(t, "depcache-b", dir)
		if !strings.HasSuffix(untrusted, "-u") || trusted == "" || strings.HasSuffix(trusted, "-u") {
			t.Errorf("%s: the untrusted tier mounts %q, the trusted tier %q", dir, untrusted, trusted)
		}
	}
	// A fork's pull request runs on the untrusted tier, and what it writes stays there.
	lab.mustRun(t, "depcache-u", simJob{event: "pull_request", payload: depForkPR, step: "touch $GOCACHE/planted"})
	if out, err := execRunner("depcache-b", "test", "!", "-e", depCacheDir+"/go/build/planted"); err != nil {
		t.Errorf("an untrusted-tier job's file reached the trusted tier: %v %s", err, out)
	}
}

func verifyDepDamage(t *testing.T, lab depLab) {
	for name, tc := range map[string]struct{ damage, repair string }{
		"symlink":    {"mv go/mod go/keep; ln -s /tmp go/mod", "rm go/mod; mv go/keep go/mod"},
		"file":       {"mv go/build go/keep; touch go/build", "rm go/build; mv go/keep go/build"},
		"read-only":  {"chmod 0555 go/build", "chmod 0755 go/build"},
		"unsearched": {"chmod 0600 go/mod", "chmod 0755 go/mod"},
		// What sudo -E go leaves when it adds a module, or runs first on a new volume.
		"root module":  {"sudo mkdir go/mod/cache/download/root", "sudo rmdir go/mod/cache/download/root"},
		"root objects": {"sudo chown root go/build/00", "sudo chown runner go/build/00"},
	} {
		t.Run(name, func(t *testing.T) {
			lab.mustRun(t, "depcache-b", simJob{step: "cd " + depCacheDir + "; " + tc.damage})
			out := lab.mustRun(t, "depcache-c", simJob{step: `echo "$GOMODCACHE"`})
			if !strings.Contains(out, "::warning title=Dependency cache::The persistent go cache") ||
				!strings.Contains(out, "/actions-runner/_work/_temp/garm-dep-cache/go/mod") {
				t.Errorf("the next job was not redirected:\n%s", out)
			}
			if out, err := execRunner("depcache-b", "sh", "-c", "cd "+depCacheDir+"; "+tc.repair); err != nil {
				t.Fatalf("repair: %v %s", err, out)
			}
		})
	}
}

// verifyDepRotation plants the previous and the next epoch's volumes, as creates in
// those periods make them. A create must keep the current one, and a round must start
// the previous one's grace, and only that one's.
func verifyDepRotation(t *testing.T, lab depLab) {
	current := mountSource(t, "depcache-b", depCacheDir)
	label := dockerOut(t, "volume", "inspect", current, "-f", `{{index .Labels "`+spec.LabelDepEpoch+`"}}`)
	epoch, err := strconv.ParseInt(label, 10, 64)
	if err != nil {
		t.Fatalf("epoch label %q: %v", label, err)
	}
	previous := lab.plantDepsVolume(t, epoch-1)
	lab.plantDepsVolume(t, epoch+1)
	lab.create(t, "depcache-d", depTrustedSpecs)
	if got := mountSource(t, "depcache-d", depCacheDir); got != current {
		t.Errorf("a create mounted %q, want the current epoch's %q", got, current)
	}

	// A round runs at most once per window, and the creates above may have used it, so
	// this waits for the next one.
	var records []string
	for deadline := time.Now().Add(7 * time.Minute); len(records) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Second) {
		out, err := exec.Command(lab.bin, "host-gc", "run", "--config", lab.config, "--controller", lab.controllerID).CombinedOutput()
		if err != nil {
			t.Fatalf("host-gc run: %v\n%s", err, out)
		}
		records = lines(dockerOut(t, "volume", "ls", "-q",
			"--filter", "label=garm.docker/controller-id="+lab.controllerID,
			"--filter", "label="+hostgc.LabelRecordKind+"="+string(hostgc.KindVolumeSuperseded)))
	}
	if len(records) != 1 {
		t.Fatalf("superseded records = %v, want one", records)
	}
	if got := dockerOut(t, "volume", "inspect", records[0], "-f", `{{index .Labels "`+hostgc.LabelTargetVolume+`"}}`); got != previous {
		t.Errorf("the superseded volume is %q, want the previous epoch's %q", got, previous)
	}
}

// plantDepsVolume creates the lab repository's trusted-tier volume of an epoch.
func (l depLab) plantDepsVolume(t *testing.T, epoch int64) string {
	t.Helper()
	id := spec.CacheVolumeIdentity{
		ControllerID: l.controllerID, RepoKey: spec.RepoKey(l.repoURL),
		RepoURLDigest: spec.RepoURLDigest(l.repoURL), OSKey: imageOSKey(t, l.image),
		Tier: spec.CacheTierTrusted,
	}
	key := spec.DepsKey{Generation: "1", RotateDays: 30, Epoch: epoch}
	args := []string{"volume", "create"}
	for k, v := range id.DepsLabels(key, time.Now()) {
		args = append(args, "--label", k+"="+v)
	}
	name := spec.DepsVolumeName(id, key)
	dockerOut(t, append(args, name)...)
	return name
}

// verifyDepUnlabelledImage pairs the provider with a runner image from before the
// feature: the create passes without the cache and logs why.
func verifyDepUnlabelledImage(t *testing.T, lab depLab) {
	image := "garm-depcache-verify-sleep:latest"
	buildSleepImage(t, image)
	config := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, config, depCacheConfig(image))
	b := cacheBootstrapPayload("depcache-old", lab.repoURL, lab.srv.URL, lab.ca)
	b.ExtraSpecs = json.RawMessage(depTrustedSpecs)
	_, stderr, code := runProviderIO(t, lab.bin, config, lab.controllerID, "CreateInstance", "", &b)
	if code != 0 || !strings.Contains(stderr, "dep_cache=ineligible") || !strings.Contains(stderr, "reason=image_label") {
		t.Fatalf("exit=%d, want 0 and reason=image_label:\n%s", code, stderr)
	}
	if v := mountSource(t, "depcache-old", depCacheDir); v != "" {
		t.Errorf("an image without the label got %q", v)
	}
	if env := containerEnv(t, "depcache-old"); strings.Contains(env, "GOMODCACHE") || strings.Contains(env, "GARM_DEP_CACHE") {
		t.Errorf("an image without the label got the cache's variables:\n%s", env)
	}
}
