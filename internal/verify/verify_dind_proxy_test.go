//go:build dockerverify

package verify

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudbase/garm-provider-common/params"
)

// TestVerifyDindUsesGarmProxy checks that the DinD daemon pulls through the proxy that
// GARM sends. The proxy is a port nobody listens on, so a pull that uses it fails with
// the proxy's address, and a pull that ignores it succeeds. Run with:
//
//	go test -tags dockerverify -v -run TestVerifyDindUsesGarmProxy ./internal/verify/
func TestVerifyDindUsesGarmProxy(t *testing.T) {
	const deadProxy = "http://127.0.0.1:9"
	controllerID := randControllerID(t)
	runnerTag := "garm-dind-verify-cli:latest"
	buildCliRunnerImage(t, runnerTag)

	bin := filepath.Join(t.TempDir(), "garm-provider-docker")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = repoRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build provider: %v\n%s", err, out)
	}
	configFile := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, configFile, strings.Join([]string{
		`docker_host = "unix:///var/run/docker.sock"`,
		`runner_image = "` + runnerTag + `"`,
		`allow_unpinned_runner_image = true`,
		`allowed_dind_modes = ["none", "privileged-sidecar"]`,
		`dind_mode = "privileged-sidecar"`,
		`dind_image = "` + dindImageDigest + `"`,
		`storage_driver = "overlay2"`,
		`[resources]`,
		`dind_memory = "2GiB"`,
		`[cache]`,
		`enabled = false`,
		"",
	}, "\n"))

	srv := newMetadataServer(t)
	defer srv.Close()
	defer cleanupController(t, controllerID)

	b := dindBootstrap(srv.URL, caBundlePEM(t, srv))
	b.ProxyConfig = params.ProxyConfig{HTTPProxy: deadProxy, HTTPSProxy: deadProxy}
	if stdout, code := runProvider(t, bin, configFile, controllerID, "CreateInstance", "", &b); code != 0 {
		t.Fatalf("CreateInstance exit=%d, want 0; stdout=%s", code, stdout)
	}
	if env := containerEnv(t, dindInstance); !strings.Contains(env, "https_proxy="+deadProxy) {
		t.Errorf("runner environment has no https_proxy: %s", env)
	}
	if !waitForDindReady(t, dindSidecarName()) {
		t.Fatal("dind daemon did not become ready")
	}

	out, err := dockerTry(execIn(dindInstance, "", "docker", "pull", "alpine:3.20")...)
	if err == nil {
		t.Fatalf("the pull succeeded, so the daemon did not use the proxy:\n%s", out)
	}
	if !strings.Contains(out, "proxyconnect") || !strings.Contains(out, "127.0.0.1:9") {
		t.Errorf("the pull failed for another reason than the proxy: %v\n%s", err, out)
	}
	t.Logf("[proxy] pull through the dead proxy: %s", out)
}
