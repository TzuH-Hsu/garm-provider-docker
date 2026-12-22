package hostgc

import (
	"strings"
	"testing"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/timing"
)

func TestTombstoneAndHelperNames(t *testing.T) {
	const vol = "garm-externals-0123456789abcdef"
	tomb, helper := TombstoneName(vol), WipeHelperName(vol)
	if !strings.HasPrefix(tomb, "garm-reclaim-") || !strings.HasPrefix(helper, "garm-wipe-") {
		t.Fatalf("names = %q, %q", tomb, helper)
	}
	if strings.TrimPrefix(tomb, "garm-reclaim-") != strings.TrimPrefix(helper, "garm-wipe-") {
		t.Fatal("a tombstone and its helper must carry the same hash")
	}
	if len(strings.TrimPrefix(tomb, "garm-reclaim-")) != 16 {
		t.Fatalf("hash length of %q, want 16 hex", tomb)
	}
	// The hash is over the resolved name, so a "-x" alternate has its own claim.
	if TombstoneName(vol+"-x") == tomb {
		t.Fatal("an alternate volume must not share its primary's tombstone")
	}
}

func TestTombstoneLabels(t *testing.T) {
	l := TombstoneLabels("ctrl", "vol", "2026-12-01T10:00:00Z", spec.CacheKindExternals)
	if !IsTombstone(l) || !IsOwned(l, "ctrl", RoleReclaimTombstone) {
		t.Fatalf("labels %v are not a tombstone of ctrl", l)
	}
	if l[LabelTargetVolume] != "vol" || l[LabelTargetCreated] != "2026-12-01T10:00:00Z" || l[LabelReclaimKind] != "externals" {
		t.Fatalf("labels = %v", l)
	}
	if l[spec.LabelInstanceName] != "" {
		t.Fatal("a tombstone must not carry an instance name")
	}
	if IsTombstone(map[string]string{spec.LabelManaged: "true"}) {
		t.Fatal("a container with only managed=true is not a tombstone")
	}
}

func TestTombstoneReleasable(t *testing.T) {
	created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		kind   spec.CacheKind
		age    time.Duration
		helper bool
		want   bool
	}{
		{"toolcache, helper gone", spec.CacheKindToolcache, 0, false, true},
		{"pnpm, helper gone", spec.CacheKindPnpm, 0, false, true},
		{"toolcache, helper still there", spec.CacheKindToolcache, time.Hour, true, false},
		{"externals inside the hold", spec.CacheKindExternals, timing.TombstoneHold - time.Second, false, false},
		{"externals at the hold", spec.CacheKindExternals, timing.TombstoneHold, false, true},
		{"externals past the hold, helper still there", spec.CacheKindExternals, 2 * timing.TombstoneHold, true, false},
		{"unknown kind is held like externals", spec.CacheKind(""), time.Minute, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TombstoneReleasable(tt.kind, created, created.Add(tt.age), tt.helper); got != tt.want {
				t.Fatalf("TombstoneReleasable = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOneConstantSetsTheWindows(t *testing.T) {
	if timing.WipeDeadline != 5*time.Minute+30*time.Second {
		t.Fatalf("wipe deadline = %s", timing.WipeDeadline)
	}
	if timing.TombstoneHold != timing.InflightCreateGrace+timing.WipeDeadline+5*time.Minute {
		t.Fatalf("tombstone hold = %s", timing.TombstoneHold)
	}
	if timing.TombstoneHold != 30*time.Minute+30*time.Second {
		t.Fatalf("tombstone hold = %s", timing.TombstoneHold)
	}
	if timing.MinVolumeGrace != timing.InflightCreateGrace+5*time.Minute {
		t.Fatalf("minimum volume grace = %s", timing.MinVolumeGrace)
	}
}
