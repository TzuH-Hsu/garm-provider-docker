package releasecheck

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The publishing jobs of images.yml run only for a release tag, so a pull
// request cannot show that one of them is wrong. These tests check what can be
// read from the file.

var (
	jobStart   = regexp.MustCompile(`(?m)^  ([a-z-]+):$`)
	imageName  = regexp.MustCompile(`ghcr\.io/tzuh-hsu/[a-z-]+`)
	signScopes = []string{"id-token: write", "attestations: write"}
)

// imageJobs returns the text of every job in images.yml, without comments.
func imageJobs(t *testing.T) map[string]string {
	t.Helper()
	path := filepath.Join(filepath.Dir(scriptPath(t)), "..", ".github", "workflows", "images.yml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the workflow: %v", err)
	}
	var lines []string
	for line := range strings.Lines(string(raw)) {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			lines = append(lines, line)
		}
	}
	head, body, ok := strings.Cut(strings.Join(lines, ""), "\njobs:\n")
	if !ok {
		t.Fatal("images.yml has no jobs section")
	}
	jobs := map[string]string{"(workflow)": head}
	starts := jobStart.FindAllStringSubmatchIndex(body, -1)
	for i, m := range starts {
		end := len(body)
		if i+1 < len(starts) {
			end = starts[i+1][0]
		}
		jobs[body[m[2]:m[3]]] = body[m[0]:end]
	}
	return jobs
}

// job returns one job and fails the test if images.yml has no such job.
func job(t *testing.T, jobs map[string]string, name string) string {
	t.Helper()
	text, ok := jobs[name]
	if !ok {
		t.Fatalf("images.yml has no job %q", name)
	}
	return text
}

func TestOnlyTheAttestJobCanSign(t *testing.T) {
	jobs := imageJobs(t)
	attest := job(t, jobs, "attest")
	for _, want := range append(slices.Clone(signScopes), "packages: write", "push-to-registry: true") {
		if !strings.Contains(attest, want) {
			t.Errorf("the attest job lacks %q", want)
		}
	}
	for name, text := range jobs {
		if name == "attest" {
			continue
		}
		for _, scope := range append(slices.Clone(signScopes), "write-all", "actions/attest") {
			if strings.Contains(text, scope) {
				t.Errorf("%s contains %q, which belongs only in the attest job", name, scope)
			}
		}
	}
}

// A dry run must neither sign nor publish: every publishing job has the same
// condition, and the dry-run job has no scope to write with.
func TestDryRunCannotPublishOrSign(t *testing.T) {
	jobs := imageJobs(t)
	const releaseOnly = "    if: github.ref_type == 'tag' && (github.event_name == 'push' || inputs.publish)\n"
	for _, name := range []string{"publish-build", "attest", "publish-tag"} {
		if !strings.Contains(job(t, jobs, name), releaseOnly) {
			t.Errorf("%s does not have the condition %q", name, strings.TrimSpace(releaseOnly))
		}
	}
	if strings.Contains(job(t, jobs, "dry-run"), ": write") {
		t.Error("the dry-run job has a write permission")
	}
	if strings.Contains(jobs["(workflow)"], "pull_request") {
		t.Error("images.yml runs for pull requests")
	}
}

func TestImagesAreSignedBeforeTheyAreTagged(t *testing.T) {
	jobs := imageJobs(t)
	if !strings.Contains(job(t, jobs, "attest"), "    needs: publish-build\n") {
		t.Error("attest does not wait for publish-build")
	}
	if !strings.Contains(job(t, jobs, "publish-tag"), "    needs: [publish-build, attest]\n") {
		t.Error("publish-tag does not wait for publish-build and attest")
	}
}

// Every stage names the images on its own, so an image added to one list and
// forgotten in another would be published without a signature or a tag.
func TestEveryStageCoversTheSameImages(t *testing.T) {
	jobs := imageJobs(t)
	images := func(name string) []string {
		found := imageName.FindAllString(job(t, jobs, name), -1)
		slices.Sort(found)
		return slices.Compact(found)
	}
	want := images("publish-build")
	if len(want) == 0 {
		t.Fatal("publish-build names no image")
	}
	for _, name := range []string{"attest", "publish-tag", "promote-latest", "dry-run"} {
		if got := images(name); !slices.Equal(got, want) {
			t.Errorf("%s covers %q, publish-build covers %q", name, got, want)
		}
	}
}
