package spec

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// The DinD image cache's trust attestation (ADR-006, Amendments, trusted refs). The
// provider delivers a request with a per-job token next to the credentials; the runner
// image's job-started hook (runner-images/common/hooks/slot-trust.sh) deletes it before
// the first step and writes an attestation on the runner's own filesystem; the
// provider reads it at teardown. A slot's state carries forward only after a valid
// trusted attestation. Keep these values in sync with slot-trust.sh.
const (
	// SlotTrustRequestFile is the request's name in CredentialDir.
	SlotTrustRequestFile = "slot-trust-request"

	// SlotTrustAttestationPath is where the hook writes the attestation. It is on the
	// container's writable layer, not a tmpfs, so the archive API can read it after
	// the ephemeral runner has exited.
	SlotTrustAttestationPath = "/var/tmp/garm-slot-trust/attestation"

	// SlotTrustAttestationMaxBytes bounds what the provider reads of it.
	SlotTrustAttestationMaxBytes = 4096

	// SlotTrustTrusted is the attestation verdict that keeps a slot's state.
	SlotTrustTrusted = "trusted"

	slotTrustRequestVersion   = "1"
	slotTrustAttestationTitle = "garm-slot-trust v1"
	slotTrustTokenBytes       = 16
	dindSlotUntrustedPrefix   = "garm-dind-untrusted-"
)

// slotTrustReasonPattern is what the provider accepts as an untrusted reason, so a
// tampered file cannot inject arbitrary text into a log line.
var slotTrustReasonPattern = regexp.MustCompile(`^[a-z_]{1,32}$`)

// DindSlotUntrustedName is the never-started container that marks a slot untrusted
// until its job attested a trusted ref. It lives on the host, out of every job's
// reach, and survives the allocation: the next lease of the slot wipes it first.
func DindSlotUntrustedName(slotVolume string) string {
	sum := sha256.Sum256([]byte(slotVolume))
	return dindSlotUntrustedPrefix + hex.EncodeToString(sum[:])[:dindLeaseHashLen]
}

// NewSlotTrustToken returns a fresh random token and its digest. Only the digest is
// stored, in the untrusted marker's labels.
func NewSlotTrustToken() (token, digest string, err error) {
	b := make([]byte, slotTrustTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("failed to generate a slot trust token: %w", err)
	}
	token = hex.EncodeToString(b)
	return token, SlotTrustDigest(token), nil
}

// SlotTrustDigest is the hex SHA-256 of a token.
func SlotTrustDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// BuildSlotTrustRequest returns the request file. The lists were validated at config
// load: no entry holds a space or a newline.
func BuildSlotTrustRequest(token string, events, untrustedActors []string) []byte {
	return []byte("version=" + slotTrustRequestVersion + "\n" +
		"token=" + token + "\n" +
		"events=" + strings.Join(events, " ") + "\n" +
		"untrusted_actors=" + strings.Join(untrustedActors, " ") + "\n")
}

// SlotTrustAttestation is a parsed attestation.
type SlotTrustAttestation struct {
	Verdict string
	Reason  string
	Token   string
}

// ParseSlotTrustAttestation parses the file the hook wrote. Anything but the exact
// format is an error.
func ParseSlotTrustAttestation(b []byte) (SlotTrustAttestation, error) {
	if len(b) > SlotTrustAttestationMaxBytes {
		return SlotTrustAttestation{}, fmt.Errorf("attestation is larger than %d bytes", SlotTrustAttestationMaxBytes)
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	if !sc.Scan() || sc.Text() != slotTrustAttestationTitle {
		return SlotTrustAttestation{}, fmt.Errorf("attestation does not start with %q", slotTrustAttestationTitle)
	}
	var a SlotTrustAttestation
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			return SlotTrustAttestation{}, fmt.Errorf("malformed attestation line %q", sc.Text())
		}
		switch key {
		case "verdict":
			a.Verdict = value
		case "reason":
			a.Reason = value
		case "token":
			a.Token = value
		default:
			return SlotTrustAttestation{}, fmt.Errorf("unknown attestation key %q", key)
		}
	}
	if a.Verdict != SlotTrustTrusted && a.Verdict != "untrusted" {
		return SlotTrustAttestation{}, fmt.Errorf("unknown attestation verdict %q", a.Verdict)
	}
	if !slotTrustReasonPattern.MatchString(a.Reason) {
		return SlotTrustAttestation{}, fmt.Errorf("malformed attestation reason")
	}
	return a, nil
}

// TrustedFor reports whether a is a trusted verdict whose token matches digest. The
// comparison is constant-time.
func (a SlotTrustAttestation) TrustedFor(digest string) bool {
	if a.Verdict != SlotTrustTrusted || a.Token == "" || digest == "" {
		return false
	}
	got := SlotTrustDigest(a.Token)
	return subtle.ConstantTimeCompare([]byte(got), []byte(digest)) == 1
}
