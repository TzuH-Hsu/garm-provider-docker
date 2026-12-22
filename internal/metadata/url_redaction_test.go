package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// urlMarker stands in for the password in a URL. It must never appear in an error.
const urlMarker = "synthetic-marker"

// TestURLErrorsOmitPassword: a metadata or callback URL with user:password@ is
// always refused, and the error is logged, so it must name the field and the
// problem without showing the password.
func TestURLErrorsOmitPassword(t *testing.T) {
	constructors := []struct {
		field string
		build func(raw string) error
	}{
		{metadataURLField, func(raw string) error {
			_, err := NewClient(raw, testToken, nil)
			return err
		}},
		{callbackURLField, func(raw string) error {
			_, err := NewStatusReporter(raw, testToken, nil)
			return err
		}},
	}
	tests := []struct {
		name    string
		url     string
		wantMsg string
	}{
		{"https with userinfo", "https://user:" + urlMarker + "@garm.example.com/api", "userinfo"},
		{"cleartext http with userinfo", "http://user:" + urlMarker + "@garm.example.com/api", "userinfo"},
		{"unsupported scheme with userinfo", "ftp://user:" + urlMarker + "@garm.example.com/api", "userinfo"},
		{"no host after userinfo", "https://user:" + urlMarker + "@/api", "no host"},
		{"no scheme", "user:" + urlMarker + "@garm.example.com/api", "no host"},
		{"unparsable port", "https://user:" + urlMarker + "@garm.example.com:bad/api", "not a valid URL"},
		{"unparsable password with a slash", "https://user:" + urlMarker + "/x@garm.example.com/api", "not a valid URL"},
		{"unparsable percent-encoded at sign", "https://user:" + urlMarker + "%40garm.example.com/api", "not a valid URL"},
	}
	for _, c := range constructors {
		for _, tt := range tests {
			t.Run(c.field+"/"+tt.name, func(t *testing.T) {
				err := c.build(tt.url)
				if err == nil {
					t.Fatal("the URL was accepted, want an error")
				}
				if strings.Contains(err.Error(), urlMarker) {
					t.Errorf("error shows the password: %v", err)
				}
				for _, want := range []string{c.field, tt.wantMsg} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q does not contain %q", err, want)
					}
				}
			})
		}
	}
}

// TestURLErrorsShowValueWithoutPassword keeps the value in errors for URLs that
// cannot hold a password, so an ordinary typo stays easy to find.
func TestURLErrorsShowValueWithoutPassword(t *testing.T) {
	for _, raw := range []string{
		"http://garm.example.com/api",
		"https://garm.example.com:bad/api",
		"https:///api",
	} {
		_, err := NewClient(raw, testToken, nil)
		if err == nil {
			t.Fatalf("NewClient(%q) succeeded, want an error", raw)
		}
		if got := strings.Count(err.Error(), raw); got != 1 {
			t.Errorf("error shows %q %d times, want once: %v", raw, got, err)
		}
	}
}

func TestRedirectErrorOmitsPassword(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://user:"+urlMarker+"@"+r.Host+"/metadata", http.StatusFound)
	}))
	defer srv.Close()

	c := newTestClient(t, srv, WithRetry(0, time.Millisecond))
	_, err := c.get(context.Background(), "credentials/runner")
	if err == nil {
		t.Fatal("a redirect to a URL with userinfo was followed, want an error")
	}
	if strings.Contains(err.Error(), urlMarker) {
		t.Errorf("error shows the password: %v", err)
	}
}
