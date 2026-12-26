package entrypoint

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	certA = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	certB = "-----BEGIN CERTIFICATE-----\nBBBB\n-----END CERTIFICATE-----\n"
)

// TestInstallCABundle runs the CA step with a stub update-ca-certificates.
func TestInstallCABundle(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	tests := []struct {
		name     string
		bundle   string
		env      []string
		update   string // the stub's body; empty means the command is missing
		wantNode string // "installed", or the value of NODE_EXTRA_CA_CERTS
		wantLog  string
	}{
		{name: "no bundle", update: "exit 1", wantNode: "unset"},
		{name: "two certificates", bundle: certA + "# a comment\n" + certB, update: "echo noise >&2", wantNode: "installed", wantLog: "installed 2 CA certificate(s)"},
		{name: "keeps the image's own setting", bundle: certA, update: "exit 0", env: []string{"NODE_EXTRA_CA_CERTS=/mine.pem"}, wantNode: "/mine.pem", wantLog: "installed 1"},
		{name: "a failing update does not stop the runner", bundle: certA, update: "echo broken >&2; exit 1", wantNode: "installed", wantLog: "to the system store: broken\n"},
		{name: "an image without the tool", bundle: certA, wantNode: "installed", wantLog: "WARNING"},
		{name: "own setting and a failing update", bundle: certA, update: "exit 1", env: []string{"NODE_EXTRA_CA_CERTS=/mine.pem"}, wantNode: "/mine.pem", wantLog: "WARNING"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			credDir, caDir, binDir := t.TempDir(), filepath.Join(t.TempDir(), "garm"), t.TempDir()
			if tt.bundle != "" {
				if err := os.WriteFile(filepath.Join(credDir, "ca-bundle.pem"), []byte(tt.bundle), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.update != "" {
				writeExecutable(t, filepath.Join(binDir, "update-ca-certificates"), tt.update+"\n")
			}
			// Only the commands the step needs: the host's own update-ca-certificates must
			// never run.
			for _, tool := range []string{"bash", "mkdir", "install", "awk", "grep"} {
				path, err := exec.LookPath(tool)
				if err != nil {
					t.Skipf("%s is not installed", tool)
				}
				if err := os.Symlink(path, filepath.Join(binDir, tool)); err != nil {
					t.Fatal(err)
				}
			}
			script := relocatedEntrypoint(t, credDir, t.TempDir())
			src := readFile(t, script)
			const dirLine = `readonly CA_INSTALL_DIR="/usr/local/share/ca-certificates/garm"`
			if strings.Count(src, dirLine) != 1 {
				t.Fatalf("entrypoint.sh does not contain %q exactly once", dirLine)
			}
			src = strings.Replace(src, dirLine, `readonly CA_INSTALL_DIR="`+caDir+`"`, 1)
			if err := os.WriteFile(script, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command("bash", "-c", `source "$1"; umask 077; install_ca_bundle; umask; echo "node=${NODE_EXTRA_CA_CERTS-unset}"`, "test", script)
			cmd.Env = append([]string{"PATH=" + binDir}, tt.env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("install_ca_bundle failed: %v\n%s", err, out)
			}

			wantNode := tt.wantNode
			if wantNode == "installed" {
				wantNode = filepath.Join(caDir, "bundle.pem")
				if got := readFile(t, wantNode); got != tt.bundle {
					t.Errorf("bundle.pem = %q, want the delivered bundle", got)
				}
			}
			if !strings.Contains(string(out), "node="+wantNode+"\n") {
				t.Errorf("want NODE_EXTRA_CA_CERTS %q:\n%s", wantNode, out)
			}
			if !strings.Contains(string(out), tt.wantLog) {
				t.Errorf("the output lacks %q:\n%s", tt.wantLog, out)
			}
			if strings.Contains(string(out), "noise") {
				t.Errorf("the output of a successful update is in the log:\n%s", out)
			}
			if !strings.Contains(string(out), "0077\n") {
				t.Errorf("the step changed the umask:\n%s", out)
			}
			if strings.Contains(string(out), "Node") && wantNode == "/mine.pem" {
				t.Errorf("the log says that Node.js trusts the bundle, but it does not read it:\n%s", out)
			}
			certs, err := filepath.Glob(filepath.Join(caDir, "*.crt"))
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Count(tt.bundle, "BEGIN CERTIFICATE"); len(certs) != want {
				t.Fatalf("installed %v, want %d files", certs, want)
			}
			if len(certs) > 0 {
				if info, err := os.Stat(caDir); err != nil || info.Mode().Perm() != 0o755 {
					t.Errorf("%s: mode %v (error %v), want 0755", caDir, info.Mode(), err)
				}
			}
			for i, want := range []string{certA, certB}[:len(certs)] {
				if info, err := os.Stat(certs[i]); err != nil || info.Mode().Perm() != 0o644 {
					t.Errorf("%s: mode %v (error %v), want 0644", certs[i], info.Mode(), err)
				}
				if got := readFile(t, certs[i]); got != want {
					t.Errorf("%s = %q, want %q", certs[i], got, want)
				}
			}
		})
	}
}
