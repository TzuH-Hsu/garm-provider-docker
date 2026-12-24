package provider

import (
	"context"
	"strings"
	"testing"
)

func TestCreateInstanceRejectsUnusableMetadataURLBeforeAnyDockerWork(t *testing.T) {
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
