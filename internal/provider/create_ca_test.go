package provider

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// The CA bundle set in GARM reaches the runner before the ready marker, and only when
// there is one.
func TestCreateInstanceDeliversCABundle(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsServer.Close()
	bundle := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw})

	for name, want := range map[string][]byte{"set": bundle, "not set": nil} {
		t.Run(name, func(t *testing.T) {
			srv := newJITMetadataServer(t)
			defer srv.Close()
			p, fake := newTestProvider(t)
			b := jitBootstrap(srv.URL)
			b.CACertBundle = want

			if _, err := p.CreateInstance(context.Background(), b); err != nil {
				t.Fatalf("CreateInstance: %v", err)
			}

			if len(fake.Execs) != 1 {
				t.Fatalf("Execs = %d, want 1", len(fake.Execs))
			}
			ex := fake.Execs[0]
			got, ok := decodeTar(t, ex.Stdin)[metadata.CABundleFile]
			if ok != (want != nil) || got != string(want) {
				t.Errorf("delivered bundle = %q (present %v), want %q", got, ok, want)
			}
			if names := tarEntryOrder(t, ex.Stdin); names[len(names)-1] != spec.ReadyMarker {
				t.Errorf("the ready marker is not the last entry: %v", names)
			}
		})
	}
}
