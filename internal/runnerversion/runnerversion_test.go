// Package runnerversion has no production code. It holds the test of
// scripts/check-runner-version.sh, which CI runs once a day. The real script
// asks a registry and GitHub, so an alarm would otherwise be seen for the first
// time when a runner version is about to be retired.
package runnerversion

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	exitOK      = 0
	exitUpdate  = 1
	exitUnknown = 2

	day = 24 * time.Hour
)

type release struct {
	TagName     string `json:"tag_name"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	PublishedAt string `json:"published_at"`
}

// released returns a release that is age old. The extra hour keeps the number
// of whole days left the same while the test runs.
func released(tag string, age time.Duration) release {
	return release{TagName: tag, PublishedAt: time.Now().Add(-age + time.Hour).UTC().Format(time.RFC3339)}
}

// imageConfig is what `imagetools inspect --format '{{json .Image}}'` prints
// for a multi-arch image: one config per platform.
func imageConfig(versionByPlatform map[string]string) string {
	type entry struct {
		CreatedBy string `json:"created_by"`
	}
	type config struct {
		History []entry `json:"history"`
	}
	image := map[string]config{}
	for platform, version := range versionByPlatform {
		history := []entry{{CreatedBy: "RUN /bin/sh -c apt-get update"}}
		if version != "" {
			history = append(history, entry{CreatedBy: "ARG GH_RUNNER_VERSION=" + version})
		}
		image[platform] = config{History: history}
	}
	out, _ := json.Marshal(image)
	return string(out)
}

func bothPlatforms(version string) string {
	return imageConfig(map[string]string{"linux/amd64": version, "linux/arm64": version})
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// run starts the script with a docker and a gh that answer from files. The
// docker stub fails for an image that is not in images and records every image
// it was asked for.
func run(t *testing.T, releases []release, images map[string]string, args ...string) (exit int, out string, asked []string) {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve the caller for the repository root")
	}
	script := filepath.Join(filepath.Dir(thisFile), "..", "..", "scripts", "check-runner-version.sh")

	dir := t.TempDir()
	raw, err := json.Marshal(releases)
	if err != nil {
		t.Fatalf("encode the releases: %v", err)
	}
	writeFile(t, filepath.Join(dir, "releases.json"), string(raw), 0o600)
	writeFile(t, filepath.Join(dir, "gh"), "#!/bin/sh\ncat \"$STUB_DIR/releases.json\"\n", 0o700)
	writeFile(t, filepath.Join(dir, "docker"), `#!/bin/sh
# docker buildx imagetools inspect IMAGE --format FORMAT
echo "$4" >>"$STUB_DIR/asked"
cat "$STUB_DIR/$(echo "$4" | tr '/:@' '___').json"
`, 0o700)
	for image, config := range images {
		name := strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(image)
		writeFile(t, filepath.Join(dir, name+".json"), config, 0o600)
	}

	cmd := exec.Command("bash", append([]string{script}, args...)...)
	cmd.Env = append(os.Environ(), "STUB_DIR="+dir, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	raw, err = cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		t.Fatalf("run the script: %v", err)
	}
	if log, err := os.ReadFile(filepath.Join(dir, "asked")); err == nil {
		asked = strings.Fields(string(log))
	}
	return cmd.ProcessState.ExitCode(), string(raw), asked
}

func TestCheckRunnerVersion(t *testing.T) {
	const image = "ghcr.io/example/runner:latest"
	prerelease := released("v2.11.0", 60*day)
	prerelease.Prerelease = true

	tests := []struct {
		name     string
		config   string
		releases []release
		wantExit int
		wantOut  string
	}{
		{
			name: "latest release", config: bothPlatforms("2.10.0"),
			releases: []release{released("v2.10.0", 90*day), released("v2.9.0", 120*day)},
			wantExit: exitOK, wantOut: "is the latest release",
		},
		{
			name: "newer release with 28 days left", config: bothPlatforms("2.9.0"),
			releases: []release{released("v2.10.0", 35*day), released("v2.9.0", 120*day)},
			wantExit: exitOK, wantOut: "::notice title=Newer runner available::",
		},
		{
			name: "newer release with 27 days left", config: bothPlatforms("2.9.0"),
			releases: []release{released("v2.10.0", 36*day), released("v2.9.0", 120*day)},
			wantExit: exitUpdate, wantOut: "(27 days left)",
		},
		{
			name: "past the deadline", config: bothPlatforms("2.9.0"),
			releases: []release{released("v2.10.0", 70*day), released("v2.9.0", 120*day)},
			wantExit: exitUpdate, wantOut: "::error title=Outdated runner image::",
		},
		{
			name: "the first newer release counts, not the latest", config: bothPlatforms("2.9.0"),
			releases: []release{released("v2.11.0", 1*day), released("v2.10.0", 50*day), released("v2.9.0", 120*day)},
			wantExit: exitUpdate, wantOut: "after the release of 2.10.0",
		},
		{
			name: "a pre-release does not count", config: bothPlatforms("2.10.0"),
			releases: []release{prerelease, released("v2.10.0", 90*day)},
			wantExit: exitOK, wantOut: "is the latest release",
		},
		{
			name: "no version in the history", config: bothPlatforms(""),
			releases: []release{released("v2.10.0", 90*day)},
			wantExit: exitUnknown, wantOut: "expected one GH_RUNNER_VERSION",
		},
		{
			name:     "platforms with different versions",
			config:   imageConfig(map[string]string{"linux/amd64": "2.10.0", "linux/arm64": "2.9.0"}),
			releases: []release{released("v2.10.0", 90*day)},
			wantExit: exitUnknown, wantOut: "expected one GH_RUNNER_VERSION",
		},
		{
			name: "no releases", config: bothPlatforms("2.10.0"),
			releases: []release{},
			wantExit: exitUnknown, wantOut: "could not parse the actions/runner releases",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exit, out, _ := run(t, tt.releases, map[string]string{image: tt.config}, image)
			if exit != tt.wantExit {
				t.Errorf("exit = %d, want %d\n%s", exit, tt.wantExit, out)
			}
			if !strings.Contains(out, tt.wantOut) {
				t.Errorf("output does not contain %q:\n%s", tt.wantOut, out)
			}
		})
	}
}

func TestEveryImageIsReported(t *testing.T) {
	images := map[string]string{
		"ghcr.io/example/old:latest": bothPlatforms("2.9.0"),
		"ghcr.io/example/new:latest": bothPlatforms("2.10.0"),
	}
	releases := []release{released("v2.10.0", 70*day), released("v2.9.0", 120*day)}

	exit, out, _ := run(t, releases, images, "ghcr.io/example/old:latest", "ghcr.io/example/new:latest")

	if exit != exitUpdate {
		t.Errorf("exit = %d, want %d\n%s", exit, exitUpdate, out)
	}
	for image := range images {
		if !strings.Contains(out, image+": ") {
			t.Errorf("no result for %s:\n%s", image, out)
		}
	}
}

func TestUnreadableImageFails(t *testing.T) {
	exit, out, _ := run(t, []release{released("v2.10.0", 90*day)}, nil, "ghcr.io/example/missing:latest")
	if exit != exitUnknown {
		t.Errorf("exit = %d, want %d\n%s", exit, exitUnknown, out)
	}
}

// Without arguments the script checks the pinned base of every Dockerfile. No
// config is stubbed here, so it stops at the first one.
func TestPinnedBasesAreTheDefault(t *testing.T) {
	_, out, asked := run(t, []release{released("v2.10.0", 90*day)}, nil)
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "myoung34/github-runner:") {
		t.Errorf("the script asked for %q, want a pinned myoung34/github-runner base\n%s", asked, out)
	}
}

// CI names the published images one by one, so an image that is added to
// runner-images/ must also be added there.
func TestWorkflowChecksEveryPublishedRunnerImage(t *testing.T) {
	root := filepath.Join("..", "..")
	workflow, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read the workflow: %v", err)
	}
	dockerfiles, err := filepath.Glob(filepath.Join(root, "runner-images", "*", "Dockerfile"))
	if err != nil || len(dockerfiles) == 0 {
		t.Fatalf("found no runner Dockerfile: %v", err)
	}
	for _, dockerfile := range dockerfiles {
		image := fmt.Sprintf("ghcr.io/tzuh-hsu/garm-runner-%s:latest", filepath.Base(filepath.Dir(dockerfile)))
		if !strings.Contains(string(workflow), image) {
			t.Errorf("ci.yml does not check %s", image)
		}
	}
}
