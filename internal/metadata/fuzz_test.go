package metadata

import (
	"net/netip"
	"testing"
)

// FuzzParseTokenURL checks that the instance token only goes over https or to this host.
func FuzzParseTokenURL(f *testing.F) {
	for _, seed := range []string{
		"https://garm.example/api", "http://127.0.0.1:9997", "http://[::1]/x", "http://localhost.evil.example",
		"http://user:pass@127.0.0.1/", "HTTP://10.0.0.1", "http://127.0.0.1%2eevil/", "//host",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := parseTokenURL("metadata_url", raw)
		if err != nil {
			return
		}
		if u.User != nil || u.Host == "" {
			t.Errorf("accepted %q", raw)
		}
		// Its own check of the host, so that a looser isLoopbackHost does not pass here too.
		addr, err := netip.ParseAddr(u.Hostname())
		local := u.Hostname() == "localhost" || err == nil && addr.Unmap().IsLoopback()
		if u.Scheme != "https" && (u.Scheme != "http" || !local) {
			t.Errorf("accepted %q, which sends the token in cleartext", raw)
		}
	})
}
