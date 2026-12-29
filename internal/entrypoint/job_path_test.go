package entrypoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestJobPathHasTheRunnersToolDirectories runs the real main with its other steps
// stubbed and reads PATH where a job gets it: in the environment of run.sh. The
// directories in the runner's home must reach the runner user only. Anything root runs,
// gosu included, must not look for a command there first.
func TestJobPathHasTheRunnersToolDirectories(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	const script = `
source "$1"
for step in run_concurrent_waits install_ca_bundle raise_nofile_soft_limit \
  ensure_docker_socket_group prepare_diag prepare_cache_dirs prepare_dep_cache \
  refuse_replaced_hook write_dep_cache_conf install_jit_credentials \
  wait_for_externals_seeded; do
  eval "${step}() { :; }"
done
main
`
	const homeDirs = "/home/runner/.local/bin:/home/runner/.cargo/bin:/home/runner/.dotnet/tools:"

	for _, tc := range []struct {
		name, asRoot, passwd string
		want                 string // in front of the container's own PATH
	}{
		{"runner user", "false", "runner:x:1001:121::/home/runner:/bin/sh", homeDirs},
		{"home directory unknown", "false", "", ""},
		{"job as root", "true", "runner:x:1001:121::/home/runner:/bin/sh", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runnerDir, binDir := t.TempDir(), t.TempDir()
			writeExecutable(t, filepath.Join(runnerDir, "run.sh"), `printf '%s' "${PATH}" >job-path.txt`)
			writeExecutable(t, filepath.Join(binDir, "gosu"), `
printf '%s' "${PATH}" >gosu-path.txt
shift
exec "$@"
`)
			writeExecutable(t, filepath.Join(binDir, "getent"), `
[[ "$*" == "passwd runner" && -n "${TEST_PASSWD}" ]] || exit 2
printf '%s\n' "${TEST_PASSWD}"
`)
			containerPath := binDir + string(os.PathListSeparator) + os.Getenv("PATH")
			cmd := exec.Command("bash", "-c", script, "test", relocatedEntrypoint(t, t.TempDir(), runnerDir))
			cmd.Env = []string{
				"PATH=" + containerPath, "JIT_CONFIG_ENABLED=true",
				"RUN_AS_ROOT=" + tc.asRoot, "TEST_PASSWD=" + tc.passwd,
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("entrypoint failed: %v\n%s", err, out)
			}

			if got := readFile(t, filepath.Join(runnerDir, "job-path.txt")); got != tc.want+containerPath {
				t.Errorf("run.sh got PATH=%q, want %q", got, tc.want+containerPath)
			}
			if tc.asRoot == "false" {
				if got := readFile(t, filepath.Join(runnerDir, "gosu-path.txt")); got != containerPath {
					t.Errorf("gosu, which starts as root, got PATH=%q, want the container's %q", got, containerPath)
				}
			}
			if warned := strings.Contains(string(out), "WARNING"); warned != (tc.passwd == "") {
				t.Errorf("warning printed = %v:\n%s", warned, out)
			}
		})
	}
}
