//go:build dockerverify

package verify

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/hostgc"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// jitCredentialBodies maps each file in the credential tmpfs to the body that
// newMetadataServer serves for it. assertCredentialsDelivered compares the two, so a
// body that changes in only one place fails there. Neither the server nor the provider
// encodes a body, so the plain text is what a leak would show.
var jitCredentialBodies = map[string]string{
	"runner":                "VERIFY-RUNNER-FILE",
	"credentials":           "VERIFY-CREDENTIALS-FILE",
	"credentials_rsaparams": "VERIFY-RSAPARAMS-FILE",
}

// assertNoCredentialsInInspect requires that nothing `docker inspect` shows of a
// container, not only its env, holds a JIT credential or the instance token. The dump
// stays out of the failure message. For a runner, call assertCredentialsDelivered too:
// it proves that these are the bodies the provider handled.
func assertNoCredentialsInInspect(t *testing.T, container string) {
	t.Helper()
	dump := dockerOut(t, "container", "inspect", container)
	if strings.Contains(dump, instanceToken) {
		t.Errorf("[security] docker inspect of %s shows the instance token", container)
	}
	for file, body := range jitCredentialBodies {
		if strings.Contains(dump, body) {
			t.Errorf("[security] docker inspect of %s shows the body of credential file %q", container, file)
		}
	}
}

// assertCredentialsDelivered requires the runner's credential directory to be a tmpfs
// that holds exactly the served credentials, the CA bundle (every metadata server here
// needs one) and the delivery marker, all owned by the runner user, with mode 0600 below
// a 0700 directory.
func assertCredentialsDelivered(t *testing.T, runner string) {
	t.Helper()
	for file, body := range jitCredentialBodies {
		got, err := dockerTry("exec", runner, "cat", spec.CredentialDir+"/"+file)
		if err != nil || got != body {
			t.Errorf("[creds] %s/%s in %s is not the body that the metadata server served (read error: %v)", spec.CredentialDir, file, runner, err)
		}
	}

	want := []string{". 700 " + spec.RunnerUID, "./" + spec.ReadyMarker + " 600 " + spec.RunnerUID,
		"./" + metadata.CABundleFile + " 600 " + spec.RunnerUID}
	for file := range jitCredentialBodies {
		want = append(want, "./"+file+" 600 "+spec.RunnerUID)
	}
	got := lines(dockerOut(t, "exec", "-w", spec.CredentialDir, runner,
		"find", ".", "-exec", "stat", "-c", "%n %a %u", "{}", ";"))
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("[creds] %s in %s has (name, mode, uid) %q, want %q", spec.CredentialDir, runner, got, want)
	}

	isTmpfs := slices.ContainsFunc(lines(dockerOut(t, "exec", runner, "cat", "/proc/mounts")), func(l string) bool {
		f := strings.Fields(l)
		return len(f) > 2 && f[1] == spec.CredentialDir && f[2] == "tmpfs"
	})
	if !isTmpfs {
		t.Errorf("[creds] %s in %s is not a tmpfs mount, so credentials reach the disk", spec.CredentialDir, runner)
	}
}

// assertOnlyVolumeMounts requires every mount of a container to be a Docker volume.
// Looking for the path of the host's docker.sock would miss the same socket under
// another path, or a bind of a directory above it. The provider mounts nothing else:
// the credential tmpfs is in HostConfig.Tmpfs, which .Mounts does not list.
func assertOnlyVolumeMounts(t *testing.T, container string) {
	t.Helper()
	mounts := lines(dockerOut(t, "container", "inspect", container, "-f",
		"{{range .Mounts}}{{println .Type .Source .Destination}}{{end}}"))
	if len(mounts) == 0 {
		t.Errorf("[security] %s has no mounts at all, want at least a volume", container)
	}
	for _, m := range mounts {
		if !strings.HasPrefix(m, "volume ") {
			t.Errorf("[security] %s has a mount that is not a volume (type, source, destination): %s", container, m)
		}
	}
}

// foreignCanaryStates holds each canary's containerState from its creation, for
// assertForeignPresent.
var foreignCanaryStates sync.Map

// containerState identifies one run of one container: a replaced, stopped or restarted
// container has another state.
func containerState(name string) (string, error) {
	out, err := dockerTry("container", "inspect", name, "-f", "id={{.Id}} running={{.State.Running}} started={{.State.StartedAt}}")
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}

// foreignSentinel is the file that seedSentinel writes into a volume.
const foreignSentinel = "sentinel"

// seedSentinel writes content into a volume, for volumeState to read back.
func seedSentinel(t *testing.T, volume, content string) {
	t.Helper()
	dockerOut(t, "run", "--rm", "-v", volume+":/x", foreignCanaryImage, "sh", "-c", "echo "+content+" > /x/"+foreignSentinel)
}

// volumeState identifies a volume and its content. A volume has no ID, and one that was
// removed and created again has the same name, so this reads the creation time, which
// has a resolution of one second, and the sentinel. The inspect comes first because
// `docker run -v` would create a missing volume.
func volumeState(name string) (string, error) {
	created, err := dockerTry("volume", "inspect", name, "-f", "{{.CreatedAt}}")
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(created))
	}
	content, err := dockerTry("run", "--rm", "-v", name+":/x:ro", foreignCanaryImage, "cat", "/x/"+foreignSentinel)
	if err != nil {
		return "", fmt.Errorf("read the sentinel: %w: %s", err, strings.TrimSpace(content))
	}
	return "created=" + strings.TrimSpace(created) + " sentinel=" + strings.TrimSpace(content), nil
}

// networkState identifies a network.
func networkState(name string) (string, error) {
	out, err := dockerTry("network", "inspect", name, "-f", "id={{.Id}}")
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
	}
	return strings.TrimSpace(out), nil
}

// watchedResource is a resource the provider must not touch, with its state from before.
type watchedResource struct {
	what, name string
	state      func(name string) (string, error)
	before     string
}

// watchResource records the current state of a resource.
func watchResource(t *testing.T, what, name string, state func(string) (string, error)) watchedResource {
	t.Helper()
	before, err := state(name)
	if err != nil {
		t.Fatalf("read the state of %s %q: %v", what, name, err)
	}
	return watchedResource{what: what, name: name, state: state, before: before}
}

func (w watchedResource) assertUnchanged(t *testing.T, step string) {
	t.Helper()
	if now, err := w.state(w.name); err != nil {
		t.Errorf("[%s] %s %q is gone or unreadable: %v", step, w.what, w.name, err)
	} else if now != w.before {
		t.Errorf("[%s] %s %q changed:\n  before: %s\n  now:    %s", step, w.what, w.name, w.before, now)
	}
}

// seedAbandonedAllocation creates what an abandoned allocation of controllerID leaves
// behind: a network, a volume with a sentinel, and a running sidecar without a runner,
// all created a day ago by their labels. That is what the orphan sweep and
// RemoveAllInstances of controllerID itself would remove. The caller cleans up with
// cleanupController.
func seedAbandonedAllocation(t *testing.T, controllerID, instance string) []watchedResource {
	t.Helper()
	id := spec.AllocationIdentity{ControllerID: controllerID, PoolID: poolID, InstanceName: instance}
	created := time.Now().Add(-24 * time.Hour)
	labelArgs := func(labels map[string]string) []string {
		labels[spec.LabelCreateNonce] = "seeded"
		var args []string
		for k, v := range labels {
			args = append(args, "--label", k+"="+v)
		}
		return args
	}
	network := spec.JobNetworkName(instance)
	volume := spec.WorkspaceVolumeName(instance, "seeded")
	sidecar := spec.DindContainerName(instance)
	dockerOut(t, append(append([]string{"network", "create"}, labelArgs(id.ResourceLabels(spec.ResourceJobNetwork, created))...), network)...)
	dockerOut(t, append(append([]string{"volume", "create"}, labelArgs(id.ResourceLabels(spec.ResourceWorkspace, created))...), volume)...)
	seedSentinel(t, volume, "other-controller")
	// The sidecar does not mount the volume: Docker would then refuse to remove it.
	run := append([]string{"run", "-d", "--name", sidecar, "--network", network}, labelArgs(id.ContainerLabels(spec.RoleDind, created))...)
	dockerOut(t, append(run, foreignCanaryImage, "sleep", "3600")...)
	return []watchedResource{
		watchResource(t, "other controller's network", network, networkState),
		watchResource(t, "other controller's volume", volume, volumeState),
		watchResource(t, "other controller's container", sidecar, containerState),
	}
}

// inlineGCConfig is noCacheConfig with host GC off, so the cache GC runs inside the call
// and has finished when the call returns, instead of in a detached round.
func inlineGCConfig(t *testing.T, imageTag string) string {
	t.Helper()
	f := noCacheConfig(t, imageTag)
	base, err := os.ReadFile(f)
	if err != nil {
		t.Fatalf("read %s: %v", f, err)
	}
	writeFile(t, f, string(base)+"\n[host_gc]\nmode = \"off\"\n")
	return f
}

// hostGCResultLabels returns the labels of each result container of controllerID.
func hostGCResultLabels(t *testing.T, controllerID string) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, id := range lines(dockerOut(t, "ps", "-aq",
		"--filter", "label="+spec.LabelControllerID+"="+controllerID,
		"--filter", "label="+spec.LabelRole+"="+hostgc.RoleResult)) {
		raw, err := dockerTry("container", "inspect", id, "-f", "{{json .Config.Labels}}")
		if err != nil {
			continue // a newer result replaced it since the list
		}
		var labels map[string]string
		if err := json.Unmarshal([]byte(raw), &labels); err != nil {
			t.Fatalf("parse the labels of host GC result %s: %v\n%s", id, err, raw)
		}
		out = append(out, labels)
	}
	return out
}
