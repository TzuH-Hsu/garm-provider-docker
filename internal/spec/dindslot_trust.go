package spec

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// The DinD image cache's trust attestation (ADR-006, Amendments, trusted refs). The
// provider delivers a request with a per-job HMAC key to the runner's own filesystem;
// the runner image's job-started hook (runner-images/common/hooks/slot-trust.sh)
// deletes it before the first step and writes an attestation next to it, signed with
// the key over the instance, its create nonce and the verdict. The provider reads both
// paths at teardown: a request still present means the hook never ran, and only a
// correctly signed trusted attestation lets a slot's state carry forward.
//
// This is defense in depth, not a boundary: job code that runs before the hook, on an
// image without it, or with the sidecar's privileges can read the key and sign
// anything. Keep these values in sync with slot-trust.sh.
const (
	// SlotTrustDir holds the request and the attestation. It is on the container's
	// writable layer, not a tmpfs, so the archive API reads it after the ephemeral
	// runner has exited.
	SlotTrustDir = "/var/tmp/garm-slot-trust"

	// SlotTrustRequestPath is the request the hook deletes when it runs.
	SlotTrustRequestPath = SlotTrustDir + "/request"

	// SlotTrustAttestationPath is where the hook writes the attestation.
	SlotTrustAttestationPath = SlotTrustDir + "/attestation"

	// SlotTrustMaxBytes bounds what the provider reads of either file.
	SlotTrustMaxBytes = 4096

	// SlotTrustTrusted is the attestation verdict that keeps a slot's state.
	SlotTrustTrusted = "trusted"

	slotTrustVersion          = "2"
	slotTrustAttestationTitle = "garm-slot-trust v2"
	slotTrustKeyBytes         = 32
	slotTrustDeliverRoot      = "/var/tmp"
	dindSlotUntrustedPrefix   = "garm-dind-untrusted-"
	dindSlotTrustedPrefix     = "garm-dind-trusted-"
)

// SlotTrustDeliverCmd extracts the request archive into the runner's writable layer,
// as the runner user.
var SlotTrustDeliverCmd = []string{"tar", "-x", "-C", slotTrustDeliverRoot}

// SlotTrustRequestEntry is the request's entry name in its archive, relative to the
// extraction root of SlotTrustDeliverCmd.
var SlotTrustRequestEntry = strings.TrimPrefix(SlotTrustRequestPath, slotTrustDeliverRoot+"/")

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

// DindSlotTrustedName is the never-started container that records that the last job
// on a slot attested a trusted ref. With the trust check on, a slot's state carries
// forward only while this record is present and ours; the next lease consumes it. Like
// the untrusted marker, it lives on the host, out of every job's reach. Removing it
// only costs one wipe.
func DindSlotTrustedName(slotVolume string) string {
	sum := sha256.Sum256([]byte(slotVolume))
	return dindSlotTrustedPrefix + hex.EncodeToString(sum[:])[:dindLeaseHashLen]
}

// NewSlotTrustKey returns a fresh random HMAC key, hex encoded.
func NewSlotTrustKey() (string, error) {
	b := make([]byte, slotTrustKeyBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate a slot trust key: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// SlotTrustRequest is what the provider asks the hook to attest.
type SlotTrustRequest struct {
	Key             string
	Instance        string
	Nonce           string
	Events          []string
	UntrustedActors []string
}

// BuildSlotTrustRequest returns the request file. The lists were validated at config
// load, and the instance name and nonce are the provider's own: no value holds a
// space or a newline.
func BuildSlotTrustRequest(r SlotTrustRequest) []byte {
	return []byte("version=" + slotTrustVersion + "\n" +
		"key=" + r.Key + "\n" +
		"instance=" + r.Instance + "\n" +
		"nonce=" + r.Nonce + "\n" +
		"events=" + strings.Join(r.Events, " ") + "\n" +
		"untrusted_actors=" + strings.Join(r.UntrustedActors, " ") + "\n")
}

// SlotTrustMAC is the hex HMAC-SHA256, keyed by the hex key, of
// "garm-slot-trust v2|<instance>|<nonce>|<verdict>".
func SlotTrustMAC(key, instance, nonce, verdict string) (string, error) {
	k, err := hex.DecodeString(key)
	if err != nil || len(k) == 0 {
		return "", fmt.Errorf("malformed slot trust key")
	}
	m := hmac.New(sha256.New, k)
	m.Write([]byte(slotTrustAttestationTitle + "|" + instance + "|" + nonce + "|" + verdict))
	return hex.EncodeToString(m.Sum(nil)), nil
}

// SlotTrustAttestation is a parsed attestation.
type SlotTrustAttestation struct {
	Verdict string
	Reason  string
	MAC     string
}

// ParseSlotTrustAttestation parses the file the hook wrote. Anything but the exact
// format is an error.
func ParseSlotTrustAttestation(b []byte) (SlotTrustAttestation, error) {
	if len(b) > SlotTrustMaxBytes {
		return SlotTrustAttestation{}, fmt.Errorf("attestation is larger than %d bytes", SlotTrustMaxBytes)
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
		case "mac":
			a.MAC = value
		default:
			return SlotTrustAttestation{}, fmt.Errorf("unknown attestation key %q", key)
		}
	}
	if err := sc.Err(); err != nil {
		return SlotTrustAttestation{}, fmt.Errorf("failed to read the attestation: %w", err)
	}
	if a.Verdict != SlotTrustTrusted && a.Verdict != "untrusted" {
		return SlotTrustAttestation{}, fmt.Errorf("unknown attestation verdict %q", a.Verdict)
	}
	if !slotTrustReasonPattern.MatchString(a.Reason) {
		return SlotTrustAttestation{}, fmt.Errorf("malformed attestation reason")
	}
	return a, nil
}

// TrustedFor reports whether a is a trusted verdict signed with key for this instance
// and create nonce. The comparison is constant-time.
func (a SlotTrustAttestation) TrustedFor(key, instance, nonce string) bool {
	if a.Verdict != SlotTrustTrusted || a.MAC == "" {
		return false
	}
	want, err := SlotTrustMAC(key, instance, nonce, SlotTrustTrusted)
	if err != nil {
		return false
	}
	return hmac.Equal([]byte(a.MAC), []byte(want))
}
