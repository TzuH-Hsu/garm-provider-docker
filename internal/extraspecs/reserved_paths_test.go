package extraspecs

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// Package config keeps its own list of the paths package spec mounts, because neither
// imports the other. This package imports both, so it checks that config rejects the
// paths below. Add a new mount path in package spec to the list here too.
func TestConfigRejectsCachePathsAtReservedMounts(t *testing.T) {
	load := func(t *testing.T, key, mountPath string) error {
		t.Helper()
		file := filepath.Join(t.TempDir(), "config.toml")
		body := fmt.Sprintf("runner_image = \"example/runner\"\nallow_unpinned_runner_image = true\n\n[cache]\n%s = %q\n", key, mountPath)
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := config.Load(file)
		return err
	}
	reserved := []string{
		spec.CredentialDir,
		spec.RunnerWorkDir,
		spec.RunnerExternalsDir,
		spec.RunnerDiagDir,
		spec.DindSocketDir,
		spec.DindStateDir,
		path.Dir(spec.JobStartedHookPath),
	}
	for _, key := range []string{"toolcache_path", "pnpm_store_path"} {
		if err := load(t, key, "/opt/some-cache"); err != nil {
			t.Fatalf("%s at an unreserved path: %v", key, err)
		}
		for _, p := range reserved {
			t.Run(key+"="+p, func(t *testing.T) {
				err := load(t, key, p)
				if err == nil || !strings.Contains(err.Error(), "reserved in-runner mount") {
					t.Errorf("Load error = %v, want a reserved mount error", err)
				}
			})
		}
	}
}
