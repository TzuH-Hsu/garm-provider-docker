package config

import (
	"fmt"
	"slices"
	"strings"
)

// writeAccessEvents are the GitHub Actions events a trusted_events list may name
// without a further check of the job: each needs write access to the repository to
// trigger, or, for schedule, is started by GitHub from the default branch.
//
// Pull request events are not among them, because they may belong to a fork. A list
// may add them only when its runner hook compares the pull request's head repository
// with the job's own.
func writeAccessEvents() []string {
	return []string{"push", "schedule", "workflow_dispatch", "merge_group", "release", "repository_dispatch"}
}

// validateTrustedEvents checks a trusted_events list against the events it may name.
func validateTrustedEvents(list, allowed []string) error {
	if err := validateTrustListLen("trusted_events", list); err != nil {
		return err
	}
	for _, event := range list {
		if !slices.Contains(allowed, event) {
			return fmt.Errorf("trusted_events entry %q is not allowed, remove it: only %s may be listed, because a job of any other event may run code, or act on input, from someone without write access to the repository",
				event, strings.Join(allowed, ", "))
		}
	}
	return nil
}
