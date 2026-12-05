package hostgc

import (
	"testing"
	"time"
)

func TestLineageChanges(t *testing.T) {
	const ctrl, key = "c1", "k1"
	cur := func(lineage, id string, age time.Duration) Record {
		return listedRecord(t, Record{Kind: KindImageCurrent, ControllerID: ctrl, ConfigKey: key,
			Lineage: lineage, ImageID: id, ImageRef: "ref-" + id}, Window(t0.Add(-age)), age)
	}
	removed := func(lineage string, age time.Duration) Record {
		return listedRecord(t, Record{Kind: KindLineageRemoved, ControllerID: ctrl, ConfigKey: key,
			Lineage: lineage}, Window(t0.Add(-age)), age)
	}
	other := listedRecord(t, Record{Kind: KindImageCurrent, ControllerID: ctrl, ConfigKey: "k2",
		Lineage: LineageDindImage, ImageID: "sha256:z", ImageRef: "z"}, 1, time.Hour)

	tests := []struct {
		name    string
		current map[string]ProtectedImage
		records []Record
		want    []string // kind:lineage:imageID, sorted by lineage
	}{
		{
			name:    "first sighting writes image-current",
			current: map[string]ProtectedImage{LineageRunnerImage: {Lineage: LineageRunnerImage, Ref: "r", ImageID: "sha256:a"}},
			want:    []string{"image-current:runner_image:sha256:a"},
		},
		{
			name:    "an unchanged image writes nothing",
			current: map[string]ProtectedImage{LineageRunnerImage: {Lineage: LineageRunnerImage, Ref: "r", ImageID: "sha256:a"}},
			records: []Record{cur(LineageRunnerImage, "sha256:a", time.Hour)},
		},
		{
			name:    "a new image ID for the lineage writes image-current",
			current: map[string]ProtectedImage{LineageRunnerImage: {Lineage: LineageRunnerImage, Ref: "r", ImageID: "sha256:b"}},
			records: []Record{cur(LineageRunnerImage, "sha256:a", time.Hour)},
			want:    []string{"image-current:runner_image:sha256:b"},
		},
		{
			name:    "the newest record decides, not the first",
			current: map[string]ProtectedImage{LineageRunnerImage: {Lineage: LineageRunnerImage, Ref: "r", ImageID: "sha256:a"}},
			records: []Record{cur(LineageRunnerImage, "sha256:a", 2*time.Hour), cur(LineageRunnerImage, "sha256:b", time.Hour)},
			want:    []string{"image-current:runner_image:sha256:a"},
		},
		{
			name:    "an absent image records nothing",
			current: map[string]ProtectedImage{LineageRunnerImage: {Lineage: LineageRunnerImage, Ref: "r"}},
		},
		{
			name:    "a lineage no longer configured writes lineage-removed once",
			current: map[string]ProtectedImage{},
			records: []Record{cur(LineageDindImage, "sha256:d", time.Hour), other},
			want:    []string{"lineage-removed:dind_image:"},
		},
		{
			name:    "a removed lineage stays removed",
			current: map[string]ProtectedImage{},
			records: []Record{cur(LineageDindImage, "sha256:d", 2*time.Hour), removed(LineageDindImage, time.Hour)},
		},
		{
			name:    "a lineage configured again writes image-current",
			current: map[string]ProtectedImage{LineageDindImage: {Lineage: LineageDindImage, Ref: "d", ImageID: "sha256:d"}},
			records: []Record{cur(LineageDindImage, "sha256:d", 2*time.Hour), removed(LineageDindImage, time.Hour)},
			want:    []string{"image-current:dind_image:sha256:d"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := LineageChanges(ctrl, key, tt.current, tt.records)
			if len(got) != len(tt.want) {
				t.Fatalf("got %d records %+v, want %v", len(got), got, tt.want)
			}
			for i, r := range got {
				s := string(r.Kind) + ":" + r.Lineage + ":" + r.ImageID
				if s != tt.want[i] {
					t.Errorf("record %d = %s, want %s", i, s, tt.want[i])
				}
				if r.ControllerID != ctrl || r.ConfigKey != key {
					t.Errorf("record %d scoped to %s/%s", i, r.ControllerID, r.ConfigKey)
				}
				if _, err := ParseRecord(r.VolumeName(1), r.Labels("id"), FormatTime(t0)); err != nil {
					t.Errorf("record %d does not round-trip: %v", i, err)
				}
			}
		})
	}
}

func TestNameWindow(t *testing.T) {
	for _, name := range []string{RoundStampName("c", 42), ResultName("c", 42), ProbeResultName("c", 42), ProtectionName("c", "k", 42)} {
		if w, ok := NameWindow(name); !ok || w != 42 {
			t.Errorf("NameWindow(%s) = %d, %v", name, w, ok)
		}
	}
	for _, name := range []string{"", "garm-dind-slot-prune", "garm-hostgc-abc-", "garm-hostgc-abc-x1", "x"} {
		if _, ok := NameWindow(name); ok {
			t.Errorf("NameWindow(%q) should fail", name)
		}
	}
}
