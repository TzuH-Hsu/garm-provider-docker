package provider

import (
	"context"
	"log/slog"
	"strings"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
)

// The bounds of the unknown_keys log attribute.
const (
	unknownKeysLogMax   = 20
	unknownKeyLogLength = 100
)

// warnUnknownConfigKeys names the config keys config.Load ignored, so a misspelled limit
// does not go unnoticed. Only CreateInstance, once per runner the key would have applied
// to, and GetVersion, which operators run to check a config, call it: GARM calls the
// other commands far too often for a line that repeats until the file is edited.
func (p *Provider) warnUnknownConfigKeys(ctx context.Context, caller string) {
	keys := p.cfg.UnknownKeys
	if len(keys) == 0 {
		return
	}
	shown := make([]string, 0, unknownKeysLogMax)
	for _, k := range keys[:min(len(keys), unknownKeysLogMax)] {
		shown = append(shown, logging.Printable(k, unknownKeyLogLength))
	}
	slog.WarnContext(ctx, caller+": the provider config has keys this version does not know; they have no effect, so check them for typos",
		"count", len(keys), "unknown_keys", strings.Join(shown, ", "))
}
