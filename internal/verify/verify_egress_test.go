//go:build dockerverify

package verify

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cloudbase/garm-provider-common/params"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// TestVerifyEgressAndIsolation proves that job networks default to
// internal=false, so the runner keeps egress; that internal=true still blocks it;
// and that job-to-job isolation comes from each allocation owning its own network,
// not from the internal flag (ADR-001, Job network). It runs three allocations under
// one controller ID. Two have no [network] block: the first must report Internal=false
// and reach the public internet. The third sets [network] internal=true and must
// report Internal=true and be blocked. The first runner must then not reach a port that
// either of the others serves, by container IP. Only a real daemon shows real routing
// and firewalling.
func TestVerifyEgressAndIsolation(t *testing.T) {
	root := repoRoot(t)
	controllerID := randControllerID(t)

	imageTag := "garm-alloc-verify-sleep:latest"
	buildSleepImage(t, imageTag)

	bin := filepath.Join(t.TempDir(), "garm-provider-docker")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build provider: %v\n%s", err, out)
	}

	srv := newMetadataServer(t)
	defer srv.Close()
	caBundle := caBundlePEM(t, srv)

	const nameDefault = "owner-verify-default"
	const nameInternal = "owner-verify-internal-true"
	const namePeer = "owner-verify-default-peer"

	configDir := t.TempDir()
	defaultConfigFile := filepath.Join(configDir, "default.toml")
	writeFile(t, defaultConfigFile, fmt.Sprintf(`docker_host = "unix:///var/run/docker.sock"
runner_image = %q
allow_unpinned_runner_image = true
`, imageTag))

	internalConfigFile := filepath.Join(configDir, "internal-true.toml")
	writeFile(t, internalConfigFile, fmt.Sprintf(`docker_host = "unix:///var/run/docker.sock"
runner_image = %q
allow_unpinned_runner_image = true

[network]
internal = true
`, imageTag))

	// Remove everything for this controller ID, whether or not the DeleteInstance
	// calls below succeed.
	defer cleanupController(t, controllerID)

	// Allocation A: the default config gives internal=false and working egress.
	bDefault := bootstrapFor(nameDefault, srv.URL, caBundle)
	stdoutA, codeA := runProvider(t, bin, defaultConfigFile, controllerID, "CreateInstance", "", &bDefault)
	if codeA != 0 {
		t.Fatalf("CreateInstance(%s) exit=%d, want 0; stdout=%s", nameDefault, codeA, stdoutA)
	}
	var createdA params.ProviderInstance
	if err := json.Unmarshal([]byte(stdoutA), &createdA); err != nil {
		t.Fatalf("parse CreateInstance(%s) stdout %q: %v", nameDefault, stdoutA, err)
	}
	defer runProvider(t, bin, defaultConfigFile, controllerID, "DeleteInstance", nameDefault, nil)

	netA := spec.JobNetworkName(nameDefault)
	internalA := dockerOut(t, "network", "inspect", netA, "-f", "{{.Internal}}")
	t.Logf("[default] network %s Internal=%s", netA, internalA)
	if internalA != "false" {
		t.Errorf("[default] job network Internal=%s, want false (default)", internalA)
	}
	if ok, out := reachesInternet(createdA.ProviderID); !ok {
		t.Errorf("[default] runner could NOT reach %s on an internal=false network: %s", egressProbeURL, out)
	} else {
		t.Logf("[default] egress succeeded")
	}

	// Allocation B: internal=true must block egress, so the opt-in still works for
	// operators who want the stricter posture.
	bInternal := bootstrapFor(nameInternal, srv.URL, caBundle)
	stdoutB, codeB := runProvider(t, bin, internalConfigFile, controllerID, "CreateInstance", "", &bInternal)
	if codeB != 0 {
		t.Fatalf("CreateInstance(%s) exit=%d, want 0; stdout=%s", nameInternal, codeB, stdoutB)
	}
	var createdB params.ProviderInstance
	if err := json.Unmarshal([]byte(stdoutB), &createdB); err != nil {
		t.Fatalf("parse CreateInstance(%s) stdout %q: %v", nameInternal, stdoutB, err)
	}
	defer runProvider(t, bin, internalConfigFile, controllerID, "DeleteInstance", nameInternal, nil)

	netB := spec.JobNetworkName(nameInternal)
	internalB := dockerOut(t, "network", "inspect", netB, "-f", "{{.Internal}}")
	t.Logf("[internal=true] network %s Internal=%s", netB, internalB)
	if internalB != "true" {
		t.Errorf("[internal=true] job network Internal=%s, want true (explicit opt-in still honored)", internalB)
	}
	if ok, out := reachesInternet(createdB.ProviderID); ok {
		t.Errorf("[internal=true] runner reached %s on an internal=true network, want blocked: %s", egressProbeURL, out)
	} else {
		t.Logf("[internal=true] egress correctly blocked: %s", out)
	}

	// Allocation C: a second one with the default config. Only between two such
	// allocations does the separation not depend on the internal flag.
	bPeer := bootstrapFor(namePeer, srv.URL, caBundle)
	stdoutC, codeC := runProvider(t, bin, defaultConfigFile, controllerID, "CreateInstance", "", &bPeer)
	if codeC != 0 {
		t.Fatalf("CreateInstance(%s) exit=%d, want 0; stdout=%s", namePeer, codeC, stdoutC)
	}
	var createdC params.ProviderInstance
	if err := json.Unmarshal([]byte(stdoutC), &createdC); err != nil {
		t.Fatalf("parse CreateInstance(%s) stdout %q: %v", namePeer, stdoutC, err)
	}
	defer runProvider(t, bin, defaultConfigFile, controllerID, "DeleteInstance", namePeer, nil)

	// Isolation: distinct networks, and no reachability by IP from the default
	// allocation, whatever the other one's internal setting.
	assertIsolated(t, imageTag, createdA.ProviderID, netA, createdB.ProviderID, netB)
	assertIsolated(t, imageTag, createdA.ProviderID, netA, createdC.ProviderID, spec.JobNetworkName(namePeer))
}

// isolationPort is where assertIsolated's target container listens.
const isolationPort = "8080"

// assertIsolated fails if container from, on network fromNet, can reach a port that
// container to serves on toNet. A container on toNet must reach that port first:
// without a listener the request would fail on a shared network too.
func assertIsolated(t *testing.T, image, from, fromNet, to, toNet string) {
	t.Helper()
	fromID := dockerOut(t, "network", "inspect", fromNet, "-f", "{{.Id}}")
	toID := dockerOut(t, "network", "inspect", toNet, "-f", "{{.Id}}")
	if fromID == toID {
		t.Errorf("[isolation] %s and %s are the same network %s, want distinct networks", fromNet, toNet, fromID)
	}

	dockerOut(t, "exec", "-d", to, "sh", "-c",
		"while :; do printf 'HTTP/1.0 200 OK\\r\\n\\r\\nok' | nc -l -p "+isolationPort+"; done")
	url := fmt.Sprintf("http://%s:%s/", dockerOut(t, "inspect", to, "-f",
		"{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}"), isolationPort)
	var out string
	var err error
	for range 10 {
		if out, err = dockerTry("run", "--rm", "--network", toNet, "--entrypoint", "wget", image, "-qO-", "-T", "2", url); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		t.Errorf("[isolation] a container on %s itself cannot reach %s, so the check would prove nothing: %v\n%s", toNet, url, err, out)
		return
	}

	if out, err := dockerTry("exec", from, "wget", "-qO-", "-T", "4", url); err == nil {
		t.Errorf("[isolation] the allocation on %s reached %s on %s: %q", fromNet, url, toNet, out)
	} else {
		t.Logf("[isolation] the allocation on %s cannot reach %s on %s: %s", fromNet, url, toNet, strings.TrimSpace(out))
	}
}

// bootstrapFor is bootstrap with a caller-chosen instance name, for tests that run
// several allocations under one controller ID.
func bootstrapFor(name, metadataURL string, caBundle []byte) params.BootstrapInstance {
	return params.BootstrapInstance{
		Name:             name,
		RepoURL:          "https://github.com/example-org/example-repo",
		MetadataURL:      metadataURL,
		InstanceToken:    instanceToken,
		CACertBundle:     caBundle,
		OSType:           params.Linux,
		OSArch:           hostOSArch(),
		PoolID:           poolID,
		JitConfigEnabled: true,
	}
}
