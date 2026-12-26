package spec

import (
	"strings"
	"testing"
)

// FuzzParseEntity checks that an accepted URL always names its scope in full: an empty
// name would give entities of different owners the same cache volumes.
func FuzzParseEntity(f *testing.F) {
	for _, seed := range []string{
		"https://github.com/acme/widget.git", "https://github.com/acme", "https://github.com/enterprises/e",
		"https://github.com/acme/.git", "https://github.com/enterprises/.git", "https://github.com//acme/widget/",
		"github.com/acme", "https://github.com/acme/%2F",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		e, err := ParseEntity(raw)
		if err != nil {
			return
		}
		var names []string
		switch e.Scope {
		case EntityRepo:
			names = []string{e.Org, e.Repo}
		case EntityOrg:
			names = []string{e.Org}
		case EntityEnterprise:
			names = []string{e.Enterprise}
		default:
			t.Fatalf("ParseEntity(%q) = unknown scope %+v", raw, e)
		}
		for _, name := range names {
			if strings.TrimSpace(name) == "" {
				t.Errorf("ParseEntity(%q) = %+v, with an empty name", raw, e)
			}
		}
	})
}

// FuzzParseSlotTrustAttestation checks that a file a job could have written never counts
// as trusted without the MAC of this instance's key.
func FuzzParseSlotTrustAttestation(f *testing.F) {
	const key, instance, nonce = "00112233445566778899aabbccddeeff", "runner-1", "nonce"
	want, err := SlotTrustMAC(key, instance, nonce, SlotTrustTrusted)
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(slotTrustAttestationTitle + "\nverdict=trusted\nreason=ok\nmac=\n"))
	f.Add([]byte(slotTrustAttestationTitle + "\nverdict=trusted\nreason=ok\nmac=" + want + "\n"))
	f.Add([]byte(slotTrustAttestationTitle + "\nverdict=untrusted\nreason=event\nverdict=trusted\n"))
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := ParseSlotTrustAttestation(b)
		if err != nil {
			return
		}
		if a.TrustedFor(key, instance, nonce) && !strings.Contains(string(b), "mac="+want) {
			t.Errorf("trusted without the right MAC: %q", b)
		}
	})
}
