package config

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/xeipuuv/gojsonschema"
)

// TestDindCacheTrustedEventsParity runs one entry at a time through the loader and the
// published schema: both accept the same events and refuse every other one.
func TestDindCacheTrustedEventsParity(t *testing.T) {
	schema, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(JSONSchema()))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		events []string
		wantOK bool
	}{
		{events: []string{
			"push", "schedule", "workflow_dispatch", "merge_group", "release", "repository_dispatch",
		}, wantOK: true},
		// The slot's trust hook does not check whose pull request these belong to.
		{events: []string{"pull_request", "pull_request_review", "pull_request_review_comment"}},
		// These run on the default branch, so the hook's ref check passes them.
		{events: []string{
			"pull_request_target", "issue_comment", "issues", "workflow_run", "discussion", "discussion_comment",
			"watch", "fork", "gollum", "check_run", "check_suite", "status", "label", "milestone", "page_build",
			"public", "delete", "branch_protection_rule", "image_version",
		}},
		{events: []string{"create", "deployment", "deployment_status", "registry_package", "workflow_call"}},
		{events: []string{"", "Push", " push", "push ", "push pull_request", "no_such_event"}},
	}
	for _, tt := range tests {
		for _, event := range tt.events {
			t.Run(event, func(t *testing.T) {
				list, err := json.Marshal([]string{event})
				if err != nil {
					t.Fatal(err)
				}
				_, loadErr := Load(writeConfig(t, "[dind_cache]\nenabled = true\ntrusted_events = "+string(list)+"\n"))
				if (loadErr == nil) != tt.wantOK {
					t.Errorf("loader: %v, want accepted = %v", loadErr, tt.wantOK)
				}
				res, err := schema.Validate(gojsonschema.NewStringLoader(`{"runner_image":"x","dind_cache":{"trusted_events":` + string(list) + `}}`))
				if err != nil {
					t.Fatal(err)
				}
				if res.Valid() != tt.wantOK {
					t.Errorf("schema accepts = %v, want %v", res.Valid(), tt.wantOK)
				}
			})
		}
	}
}

func TestDindCacheTrustedEventsErrorNamesTheEventAndTheAllowedOnes(t *testing.T) {
	_, err := Load(writeConfig(t, "[dind_cache]\nenabled = true\ntrusted_events = [\"push\", \"pull_request_target\"]\n"))
	if err == nil {
		t.Fatal("Load accepted pull_request_target")
	}
	for _, want := range []string{
		"[dind_cache]", "trusted_events", `"pull_request_target"`,
		"push, schedule, workflow_dispatch, merge_group, release, repository_dispatch",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestDindCacheTrustedEventsOfADisabledCacheAreNotChecked(t *testing.T) {
	if _, err := Load(writeConfig(t, "[dind_cache]\ntrusted_events = [\"pull_request_target\"]\n")); err != nil {
		t.Errorf("Load returned unexpected error: %v", err)
	}
}

func TestDefaultDindCacheTrustedEventsAreAllowed(t *testing.T) {
	for _, event := range defaultDindCacheTrustedEvents() {
		if !slices.Contains(writeAccessEvents(), event) {
			t.Errorf("default event %q is not allowed", event)
		}
	}
}
