package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	gErrors "github.com/cloudbase/garm-provider-common/errors"
)

func TestCreateInstanceRejectsUnusableMetadataURLBeforeAnyPull(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{"cleartext http", "http://garm.example.com/api/v1/metadata", "cleartext http"},
		{"no URL", "", "has no host"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := newTestProvider(t)

			_, err := p.CreateInstance(context.Background(), jitBootstrap(tt.url))

			if err == nil || !strings.Contains(err.Error(), "metadata-url") || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CreateInstance err = %v, want a metadata-url error with %q", err, tt.want)
			}
			if len(fake.PulledImages) != 0 {
				t.Errorf("PulledImages = %v, want none for a create that cannot succeed", fake.PulledImages)
			}
			assertNoLeftovers(t, fake)
		})
	}
}

// A name that is already claimed is a duplicate (exit 31) whatever the metadata URL is.
func TestCreateInstanceReportsDuplicateBeforeAnUnusableMetadataURL(t *testing.T) {
	p, fake := newTestProvider(t)
	b := jitBootstrap("http://garm.example.com/api/v1/metadata")
	seedClaimNetwork(t, fake, b.Name, "peer-nonce")

	_, err := p.CreateInstance(context.Background(), b)

	if !errors.Is(err, gErrors.ErrDuplicateEntity) {
		t.Errorf("CreateInstance err = %v, want a duplicate error", err)
	}
}
