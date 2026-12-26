package provider

import (
	"bytes"
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// The certificates of the CA bundle set in GARM, and nothing else in it, reach the
// runner before the ready marker.
func TestCreateInstanceDeliversCABundle(t *testing.T) {
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	defer tlsServer.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw})
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("synthetic")})
	broken := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")})

	tests := map[string]struct{ bundle, want []byte }{
		"not set":              {},
		"one certificate":      {cert, cert},
		"text and CRLF":        {append([]byte("My CA\r\n"), bytes.ReplaceAll(cert, []byte("\n"), []byte("\r\n"))...), cert},
		"with its private key": {slices.Concat(key, cert, key), cert},
		"with a broken block":  {slices.Concat(broken, cert), cert},
		"too large":            {bytes.Repeat(cert, maxCABundleBytes/len(cert)+1), nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			srv := newJITMetadataServer(t)
			defer srv.Close()
			p, fake := newTestProvider(t)
			b := jitBootstrap(srv.URL)
			b.CACertBundle = tt.bundle

			if _, err := p.CreateInstance(context.Background(), b); err != nil {
				t.Fatalf("CreateInstance: %v", err)
			}

			if len(fake.Execs) != 1 {
				t.Fatalf("Execs = %d, want 1", len(fake.Execs))
			}
			ex := fake.Execs[0]
			got, ok := decodeTar(t, ex.Stdin)[metadata.CABundleFile]
			if ok != (tt.want != nil) || got != string(tt.want) {
				t.Errorf("delivered bundle (present %v) = %.300q, want %.300q", ok, got, tt.want)
			}
			if names := tarEntryOrder(t, ex.Stdin); names[len(names)-1] != spec.ReadyMarker {
				t.Errorf("the ready marker is not the last entry: %v", names)
			}
		})
	}
}
