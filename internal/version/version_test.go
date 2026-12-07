package version

import "testing"

func TestResolvePrefersAMainPackageStamp(t *testing.T) {
	tests := []struct {
		name      string
		mainStamp string
		pkgStamp  string
		want      string
	}{
		{name: "neither stamped", mainStamp: "", pkgStamp: "v0.0.0-unknown", want: "v0.0.0-unknown"},
		{name: "package stamp only", mainStamp: "", pkgStamp: "v0.2.13", want: "v0.2.13"},
		{name: "main stamp only", mainStamp: "v0.3.0", pkgStamp: "v0.0.0-unknown", want: "v0.3.0"},
		{name: "both stamped", mainStamp: "v0.3.0", pkgStamp: "v0.2.13", want: "v0.3.0"},
		{name: "blank main stamp", mainStamp: "  ", pkgStamp: "v0.2.13", want: "v0.2.13"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolve(tt.mainStamp, tt.pkgStamp); got != tt.want {
				t.Fatalf("resolve(%q, %q) = %q, want %q", tt.mainStamp, tt.pkgStamp, got, tt.want)
			}
		})
	}
}

func TestUseMainStampSetsVersion(t *testing.T) {
	saved := Version
	t.Cleanup(func() { Version = saved })

	Version = "v0.0.0-unknown"
	UseMainStamp("v0.3.0")
	if Version != "v0.3.0" {
		t.Fatalf("Version = %q after UseMainStamp, want v0.3.0", Version)
	}

	UseMainStamp("")
	if Version != "v0.3.0" {
		t.Fatalf("an empty main stamp changed Version to %q", Version)
	}
}
