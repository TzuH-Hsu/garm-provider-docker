package hostgc

import (
	"testing"
	"time"
)

func TestNoticesMerge(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := Notices{"x": {First: t0.Add(time.Hour), Last: t0.Add(2 * time.Hour)}, "y": {First: t0, Last: t0}}
	b := Notices{"x": {First: t0, Last: t0.Add(time.Hour)}, "z": {First: t0, Last: t0.Add(3 * time.Hour)}}
	got := a.Merge(b)
	if got["x"].First != t0 || got["x"].Last != t0.Add(2*time.Hour) {
		t.Fatalf("x = %+v", got["x"])
	}
	if _, ok := got["y"]; !ok {
		t.Fatal("y lost")
	}
	if got["z"] != b["z"] {
		t.Fatalf("z = %+v", got["z"])
	}
	if a["x"].First != t0.Add(time.Hour) {
		t.Fatal("Merge must not modify its receiver")
	}
}
