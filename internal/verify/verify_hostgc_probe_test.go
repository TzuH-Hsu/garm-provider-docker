//go:build dockerverify

// The host GC disk probe against real daemons whose layers and volumes share a
// filesystem, and against ones where they do not. Each case is a throwaway
// docker:dind container with loopback filesystems for its data root. It needs outbound
// internet: the container installs the mkfs tools. Run with:
//
//	go test -tags dockerverify -v -run TestVerifyHostGCProbeFilesystems ./internal/verify/
package verify

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
)

// probeHelperImage stands in for the runner image, which is built on Ubuntu too.
const probeHelperImage = "ubuntu:24.04"

// probeDaemonScript mounts a filesystem of type $FS as the daemon's data root and,
// when $SECOND is set, another one on that directory below it, then starts dockerd.
// The mount names its type: without one, busybox tries only the filesystems that the
// host kernel has loaded, and a GitHub-hosted runner has not loaded xfs.
const probeDaemonScript = `set -e
apk add -q e2fsprogs xfsprogs
img() {
  l=$(losetup -f); [ -e "$l" ] || mknod "$l" b 7 "${l#/dev/loop}"
  truncate -s 3G "/var/lib/docker/$1.img"; "mkfs.$FS" -q "/var/lib/docker/$1.img"
  mkdir -p "$2"; mount -t "$FS" -o loop "/var/lib/docker/$1.img" "$2"
}
img a /data
[ -z "$SECOND" ] || img b "/data/docker/$SECOND"
exec dockerd --data-root /data/docker --bridge none --iptables=false --ip6tables=false $DOCKERD_ARGS`

func TestVerifyHostGCProbeFilesystems(t *testing.T) {
	const (
		containerdStore = "--feature containerd-snapshotter=true"
		overlay2Store   = "--feature containerd-snapshotter=false --storage-driver overlay2"
	)
	tests := []struct {
		name, fs, args, driver string
		// second is the directory under the data root that has its own filesystem.
		second string
	}{
		{name: "containerd-one", fs: "ext4", args: containerdStore, driver: "overlayfs"},
		{name: "containerd-two", fs: "ext4", args: containerdStore, driver: "overlayfs", second: "containerd"},
		{name: "overlay2-one", fs: "xfs", args: overlay2Store, driver: "overlay2"},
		{name: "overlay2-two", fs: "xfs", args: overlay2Store, driver: "overlay2", second: "overlay2"},
	}
	if _, err := dockerTry("image", "inspect", probeHelperImage); err != nil {
		dockerOut(t, "pull", probeHelperImage)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name := "garm-verify-probe-" + strings.TrimPrefix(randControllerID(t), "alloc-verify-")
			t.Cleanup(func() { _, _ = dockerTry("rm", "-f", "-v", name) })
			dockerOut(t, "run", "-d", "--name", name, "--privileged",
				"-e", "FS="+tt.fs, "-e", "SECOND="+tt.second, "-e", "DOCKERD_ARGS="+tt.args,
				"--entrypoint", "dind", dindImageDigest, "sh", "-c", probeDaemonScript)
			waitForProbeDaemon(t, name)
			if got := dockerOut(t, "exec", name, "docker", "info", "-f", "{{.Driver}}"); got != tt.driver {
				t.Fatalf("storage driver %q, want %q", got, tt.driver)
			}
			load := exec.Command("sh", "-c", `docker save "$1" | docker exec -i "$2" docker load`, "sh", probeHelperImage, name)
			if out, err := load.CombinedOutput(); err != nil {
				t.Fatalf("load the helper image: %v\n%s", err, out)
			}
			// A derived runner image may set a user, so the probe must work as non-root.
			for _, user := range []string{"0:0", "1001:1001"} {
				out := dockerOut(t, "exec", name, "docker", "run", "--rm", "--network", "none", "--user", user,
					"-v", "probe:"+hostgc.ProbeMountDir+":ro", "--entrypoint", "/bin/sh", probeHelperImage, "-c", hostgc.ProbeScript)
				p, err := hostgc.ParseProbe(out)
				if err != nil {
					t.Fatalf("user %s: %v\n%s", user, err, out)
				}
				if want := tt.second == ""; p.OneFilesystem != want {
					t.Errorf("user %s: one filesystem %v, want %v\n%s", user, p.OneFilesystem, want, out)
				}
			}
		})
	}
}

// waitForProbeDaemon waits until the daemon inside the container answers.
func waitForProbeDaemon(t *testing.T, name string) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		if _, err := dockerTry("exec", name, "docker", "info"); err == nil {
			return
		}
	}
	logs, _ := dockerTry("logs", "--tail", "20", name)
	t.Fatalf("the daemon in %s did not start\n%s", name, logs)
}

// hostGCRoundWait bounds the wait for a detached round. One takes a few seconds; the
// rest is for a busy daemon.
const hostGCRoundWait = 60 * time.Second

// TestVerifyHostGCRoundRunsByDefault proves that a call starts a detached host GC round
// when the config has no [host_gc] block, and that the round finishes: the binary
// re-executes itself with a hidden argument, and only a real run shows that main
// dispatches it. The round leaves a result container with its summary (ADR-007).
func TestVerifyHostGCRoundRunsByDefault(t *testing.T) {
	controllerID := randControllerID(t)
	bin := buildProviderBinary(t)
	imageTag := "garm-hostgc-round-sleep:latest"
	buildSleepImage(t, imageTag)
	cfg := noCacheConfig(t, imageTag)

	srv := newMetadataServer(t)
	defer srv.Close()
	defer cleanupController(t, controllerID)

	b := bootstrapFor("hostgc-default-01", srv.URL, caBundlePEM(t, srv))
	if out, code := runProvider(t, bin, cfg, controllerID, "CreateInstance", "", &b); code != 0 {
		t.Fatalf("CreateInstance exit=%d, want 0; stdout=%s", code, out)
	}

	// Only a round that ran to its end records its duration: a call that could not start
	// one writes a result too, with the reason instead.
	const durationLabel = hostgc.LabelSummaryPrefix + "duration_ms"
	var results []map[string]string
	start := time.Now()
	for time.Since(start) < hostGCRoundWait {
		results = hostGCResultLabels(t, controllerID)
		for _, labels := range results {
			if labels[durationLabel] == "" {
				continue
			}
			summary, _ := hostgc.ResultFields(labels)
			t.Logf("[host-gc] result found %s after the create; summary: %v", time.Since(start).Round(time.Millisecond), summary)
			if mode := labels[hostgc.LabelSummaryPrefix+"mode"]; mode != "log" {
				t.Errorf("[host-gc] the default round ran in mode %q, want log", mode)
			}
			if hit := labels[hostgc.LabelSummaryPrefix+"deadline_hit"]; hit != "false" {
				t.Errorf("[host-gc] the round has deadline_hit=%q, want false", hit)
			}
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("[host-gc] no result of a finished round within %s; result containers have labels %v", hostGCRoundWait, results)
}
