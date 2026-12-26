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
		{name: "a failing update does not stop the runner", bundle: certA, update: "echo broken >&2; exit 1", wantNode: "installed", wantLog: "set in GARM: broken\n"},
		{name: "an image without the tool", bundle: certA, wantNode: "installed", wantLog: "WARNING"},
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

			cmd := exec.Command("bash", "-c", `source "$1"; install_ca_bundle; echo "node=${NODE_EXTRA_CA_CERTS-unset}"`, "test", script)
			cmd.Env = append([]string{"PATH=" + binDir + ":/usr/bin:/bin"}, tt.env...)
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
			certs, err := filepath.Glob(filepath.Join(caDir, "*.crt"))
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Count(tt.bundle, "BEGIN CERTIFICATE"); len(certs) != want {
				t.Fatalf("installed %v, want %d files", certs, want)
			}
			for i, want := range []string{certA, certB}[:len(certs)] {
				if got := readFile(t, certs[i]); got != want {
					t.Errorf("%s = %q, want %q", certs[i], got, want)
				}
			}
		})
	}
}
