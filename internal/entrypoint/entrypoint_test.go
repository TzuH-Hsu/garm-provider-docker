// Package entrypoint tests the runner image's entrypoint
// (runner-images/common/entrypoint.sh) without a container. It has no production code.
// The tests need bash and skip without it.
package entrypoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "SYNTHETIC-REGISTRATION-VALUE"

// writeExecutable writes a stub script.
func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/usr/bin/env bash\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// relocatedEntrypoint copies the entrypoint with its two fixed directories pointed at
// temporary ones, so the real registration code runs without root or a container.
func relocatedEntrypoint(t *testing.T, credDir, runnerDir string) string {
	t.Helper()
	src := readFile(t, filepath.Join("..", "..", "runner-images", "common", "entrypoint.sh"))
	for old, dir := range map[string]string{
		`readonly CRED_DIR="/run/garm"`:         credDir,
		`readonly RUNNER_DIR="/actions-runner"`: runnerDir,
	} {
		if strings.Count(src, old) != 1 {
			t.Fatalf("entrypoint.sh does not contain %q exactly once", old)
		}
		name, _, _ := strings.Cut(old, "=")
		src = strings.Replace(src, old, name+`="`+dir+`"`, 1)
	}
	path := filepath.Join(t.TempDir(), "entrypoint.sh")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestNonJITRegistrationKeepsTokenOffCommandLine runs the non-JIT registration with a
// stub config.sh. Every local user of the Docker host can read a process's command line,
// so config.sh must get the token through its environment, and nothing that runs later
// may inherit it.
func TestNonJITRegistrationKeepsTokenOffCommandLine(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	for _, asRoot := range []string{"false", "true"} {
		t.Run("RUN_AS_ROOT="+asRoot, func(t *testing.T) {
			credDir, runnerDir, binDir := t.TempDir(), t.TempDir(), t.TempDir()
			if err := os.WriteFile(filepath.Join(credDir, "registration-token"), []byte(testToken), 0o600); err != nil {
				t.Fatal(err)
			}
			writeExecutable(t, filepath.Join(runnerDir, "config.sh"), `
printf '%s\n' "$@" >argv.txt
printf '%s' "${ACTIONS_RUNNER_INPUT_TOKEN-unset}" >token.txt
for f in .runner .credentials .credentials_rsaparams; do echo generated >"$f"; done
`)
			writeExecutable(t, filepath.Join(binDir, "gosu"), `
printf '%s\n' "$@" >gosu-argv.txt
shift
exec "$@"
`)

			// The chown calls need root; they are not under test.
			script := `
source "$1"
own_runner_dir_as_runner() { :; }
prepare_workdir() { :; }
cd "${RUNNER_DIR}"
install_non_jit_registration
env >env-after.txt
`
			cmd := exec.Command("bash", "-c", script, "test", relocatedEntrypoint(t, credDir, runnerDir))
			cmd.Env = []string{
				"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
				"GITHUB_URL=https://github.com", "RUNNER_ORG=acme", "RUNNER_NAME=runner-1",
				"RUNNER_EPHEMERAL=true", "RUN_AS_ROOT=" + asRoot,
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("registration failed: %v\n%s", err, out)
			}

			if got := readFile(t, filepath.Join(runnerDir, "token.txt")); got != testToken {
				t.Errorf("config.sh got ACTIONS_RUNNER_INPUT_TOKEN=%q, want the token", got)
			}
			argv := readFile(t, filepath.Join(runnerDir, "argv.txt"))
			if asRoot == "false" {
				argv += readFile(t, filepath.Join(runnerDir, "gosu-argv.txt"))
			}
			if strings.Contains(argv, testToken) || strings.Contains(argv, "--token") {
				t.Errorf("the token is on a command line:\n%s", argv)
			}
			for _, want := range []string{"--unattended\n", "--ephemeral\n", "--url\nhttps://github.com/acme\n"} {
				if !strings.Contains(argv, want) {
					t.Errorf("config.sh arguments lack %q:\n%s", want, argv)
				}
			}
			if env := readFile(t, filepath.Join(runnerDir, "env-after.txt")); strings.Contains(env, testToken) {
				t.Errorf("a process started after registration inherits the token:\n%s", env)
			}
			if strings.Contains(string(out), testToken) {
				t.Errorf("the entrypoint printed the token:\n%s", out)
			}
			if _, err := os.Stat(filepath.Join(credDir, "registration-token")); !os.IsNotExist(err) {
				t.Errorf("the token file is still there (stat error %v)", err)
			}
		})
	}
}
