package provider

import (
	"context"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/version"
)

// GetVersion returns the provider's build-time version string.
func (p *Provider) GetVersion(ctx context.Context) string {
	p.warnUnknownConfigKeys(ctx, "GetVersion")
	return version.Version
}
