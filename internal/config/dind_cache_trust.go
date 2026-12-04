package config

import (
	"fmt"
	"regexp"
)

// Untrusted values for [dind_cache].untrusted (ADR-006, Amendments, trusted refs).
const (
	// DindCacheUntrustedWipe wipes a slot before its next job unless the job that
	// last used it left a valid trust attestation. The default.
	DindCacheUntrustedWipe = "wipe"

	// DindCacheUntrustedKeep turns the trust check off: every job's slot state
	// carries forward, as without this setting.
	DindCacheUntrustedKeep = "keep"
)

// maxDindCacheTrustListLen bounds trusted_events and untrusted_actors. The lists
// travel to the runner in the credential archive and are matched by a shell loop.
const maxDindCacheTrustListLen = 32

var (
	// dindCacheEventPattern is a GitHub Actions event name, such as push or
	// merge_group.
	dindCacheEventPattern = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)

	// dindCacheActorPattern is a GitHub login, optionally with the [bot] suffix of
	// an app's bot account. No spaces: the runner hook splits the list on them.
	dindCacheActorPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}(\[bot\])?$`)
)

// defaultDindCacheTrustedEvents are the events whose jobs run code that is on the
// default branch already, or about to land there through the merge queue.
func defaultDindCacheTrustedEvents() []string {
	return []string{"push", "schedule", "workflow_dispatch", "merge_group"}
}

// defaultDindCacheUntrustedActors are the dependency bots. Their jobs run code
// that no maintainer has reviewed yet; a push that merges their pull request is
// made by the maintainer and stays trusted.
func defaultDindCacheUntrustedActors() []string {
	return []string{"dependabot[bot]", "renovate[bot]"}
}

// validateTrust checks the trust keys of an enabled [dind_cache] table.
func (d DindCache) validateTrust() error {
	switch d.Untrusted {
	case DindCacheUntrustedWipe, DindCacheUntrustedKeep:
	default:
		return fmt.Errorf("untrusted %q is invalid: must be %q or %q", d.Untrusted, DindCacheUntrustedWipe, DindCacheUntrustedKeep)
	}
	if err := validateTrustList("trusted_events", d.TrustedEvents, dindCacheEventPattern); err != nil {
		return err
	}
	return validateTrustList("untrusted_actors", d.UntrustedActors, dindCacheActorPattern)
}

func validateTrustList(key string, list []string, pattern *regexp.Regexp) error {
	if len(list) > maxDindCacheTrustListLen {
		return fmt.Errorf("%s has %d entries, at most %d are allowed", key, len(list), maxDindCacheTrustListLen)
	}
	for _, v := range list {
		if !pattern.MatchString(v) {
			return fmt.Errorf("%s entry %q is invalid: must match %s", key, v, pattern)
		}
	}
	return nil
}

// TrustEnforced reports whether a slot's state carries forward only from jobs that
// attested a trusted ref.
func (d DindCache) TrustEnforced() bool {
	return d.Enabled && d.Untrusted != DindCacheUntrustedKeep
}
