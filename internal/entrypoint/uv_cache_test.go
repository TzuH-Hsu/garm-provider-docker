package entrypoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestUVCacheDefaultsToWorkspaceVolume runs the real main with its other steps stubbed,
// and reads UV_CACHE_DIR where a job gets it: in the environment of run.sh.
func TestUVCacheDefaultsToWorkspaceVolume(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	const script = `
source "$1"
for step in run_concurrent_waits install_ca_bundle raise_nofile_soft_limit \
  ensure_docker_socket_group prepare_diag prepare_cache_dirs prepare_dep_cache \
  refuse_replaced_hook write_dep_cache_conf install_jit_credentials \
  install_non_jit_registration wait_for_externals_seeded; do
  eval "${step}() { :; }"
done
main
`
	runnerDir := t.TempDir()
	writeExecutable(t, filepath.Join(runnerDir, "run.sh"), `printf '%s' "${UV_CACHE_DIR-unset}" >uv-cache-dir.txt`)
	entrypoint := relocatedEntrypoint(t, t.TempDir(), runnerDir)

	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"provider's work directory", []string{"RUNNER_WORKDIR=/actions-runner/_work"}, "/actions-runner/_work/.uv-cache"},
		{"no work directory set", nil, runnerDir + "/_work/.uv-cache"},
		{"relative work directory", []string{"RUNNER_WORKDIR=work"}, runnerDir + "/work/.uv-cache"},
		{"other work directory", []string{"RUNNER_WORKDIR=/data/jobs"}, "/data/jobs/.uv-cache"},
		{"non-JIT", []string{"RUNNER_WORKDIR=/data/jobs", "JIT_CONFIG_ENABLED=false"}, "/data/jobs/.uv-cache"},
		{"value set on the container wins", []string{"RUNNER_WORKDIR=/data/jobs", "UV_CACHE_DIR=/opt/uv"}, "/opt/uv"},
		{"empty value counts as unset", []string{"RUNNER_WORKDIR=/data/jobs", "UV_CACHE_DIR="}, "/data/jobs/.uv-cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("bash", "-c", script, "test", entrypoint)
			cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "RUN_AS_ROOT=true", "JIT_CONFIG_ENABLED=true"}, tc.env...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("entrypoint failed: %v\n%s", err, out)
			}
			got := readFile(t, filepath.Join(runnerDir, "uv-cache-dir.txt"))
			if strings.TrimSpace(got) != tc.want {
				t.Errorf("run.sh got UV_CACHE_DIR=%q, want %q", got, tc.want)
			}
		})
	}
}
