package hostgc

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// RecordKind is a record volume's kind (ADR-007, Records).
type RecordKind string

const (
	KindVolumeSuperseded   RecordKind = "volume-superseded"
	KindVolumeProtected    RecordKind = "volume-protected"
	KindVolumeReclaimed    RecordKind = "volume-reclaimed"
	KindImageCurrent       RecordKind = "image-current"
	KindLineageRemoved     RecordKind = "lineage-removed"
	KindImageEvidencedSeen RecordKind = "image-evidenced-seen"
)

func (k RecordKind) isVolumeEvent() bool {
	return k == KindVolumeSuperseded || k == KindVolumeProtected || k == KindVolumeReclaimed
}

// Record is one record volume: an empty, never-mounted volume created once and never
// changed. Its time is the volume's own CreatedAt, set by the daemon.
type Record struct {
	Kind         RecordKind
	ControllerID string
	// Name is the volume's name; Created its CreatedAt. Both are set on a listed
	// record and ignored when writing.
	Name    string
	Created time.Time

	// Volume events.
	TargetVolume  string
	TargetCreated string

	// Image records.
	ConfigKey string
	Lineage   string
	ImageID   string
	ImageRef  string
}

// VolumeName is the record's name in window. The name key makes a record of the same
// transition in the same window one volume, whoever writes it.
func (r Record) VolumeName(window int64) string {
	w := strconv.FormatInt(window, 10)
	switch r.Kind {
	case KindImageCurrent:
		return recordVolumeName(r.Kind, r.ControllerID, r.ConfigKey, r.Lineage, r.ImageID, w)
	case KindLineageRemoved:
		return recordVolumeName(r.Kind, r.ControllerID, r.ConfigKey, r.Lineage, w)
	case KindImageEvidencedSeen:
		// Once per controller and image: the first sighting starts the grace.
		return recordVolumeName(r.Kind, r.ControllerID, r.ImageID)
	default:
		return recordVolumeName(r.Kind, r.ControllerID, r.TargetVolume, r.TargetCreated, w)
	}
}

// Labels returns the record volume's labels. recordID makes each record unique. A
// record carries neither the cache label nor an instance name, so no teardown, sweep
// or cache GC matches it.
func (r Record) Labels(recordID string) map[string]string {
	labels := map[string]string{
		spec.LabelManaged:      "true",
		spec.LabelControllerID: r.ControllerID,
		spec.LabelResource:     ResourceRecord,
		LabelRecordKind:        string(r.Kind),
		LabelRecordID:          recordID,
	}
	set := func(k, v string) {
		if v != "" {
			labels[k] = v
		}
	}
	set(LabelTargetVolume, r.TargetVolume)
	set(LabelTargetCreated, r.TargetCreated)
	set(LabelConfigKey, r.ConfigKey)
	set(LabelLineage, r.Lineage)
	set(LabelImageID, r.ImageID)
	set(LabelImageRef, r.ImageRef)
	return labels
}

// ParseRecord reads a listed record volume. createdAt is the volume's CreatedAt.
func ParseRecord(name string, labels map[string]string, createdAt string) (Record, error) {
	if labels[spec.LabelManaged] != "true" || labels[spec.LabelResource] != ResourceRecord {
		return Record{}, errors.New("not a record volume")
	}
	created, ok := ParseTime(createdAt)
	if !ok {
		return Record{}, fmt.Errorf("record volume %q has no usable CreatedAt %q", name, createdAt)
	}
	r := Record{
		Kind:          RecordKind(labels[LabelRecordKind]),
		ControllerID:  labels[spec.LabelControllerID],
		Name:          name,
		Created:       created,
		TargetVolume:  labels[LabelTargetVolume],
		TargetCreated: labels[LabelTargetCreated],
		ConfigKey:     labels[LabelConfigKey],
		Lineage:       labels[LabelLineage],
		ImageID:       labels[LabelImageID],
		ImageRef:      labels[LabelImageRef],
	}
	if err := r.validate(); err != nil {
		return Record{}, fmt.Errorf("record volume %q: %w", name, err)
	}
	return r, nil
}

func (r Record) validate() error {
	switch {
	case r.Kind.isVolumeEvent():
		if r.TargetVolume == "" || r.TargetCreated == "" {
			return errors.New("volume event without its target")
		}
	case r.Kind == KindImageCurrent:
		if r.ConfigKey == "" || r.Lineage == "" || r.ImageID == "" || r.ImageRef == "" {
			return errors.New("image-current record without its lineage or image")
		}
	case r.Kind == KindLineageRemoved:
		if r.ConfigKey == "" || r.Lineage == "" {
			return errors.New("lineage-removed record without its lineage")
		}
	case r.Kind == KindImageEvidencedSeen:
		if r.ImageID == "" {
			return errors.New("image-evidenced-seen record without its image")
		}
	default:
		return fmt.Errorf("unknown record kind %q", r.Kind)
	}
	return nil
}

// newer reports whether a is the later record. Records are compared by their daemon
// CreatedAt; on a tie a volume-protected event wins, since it only restarts a grace,
// then the name decides so the order is stable.
func newer(a, b Record) bool {
	if !a.Created.Equal(b.Created) {
		return a.Created.After(b.Created)
	}
	if (a.Kind == KindVolumeProtected) != (b.Kind == KindVolumeProtected) {
		return a.Kind == KindVolumeProtected
	}
	return a.Name > b.Name
}

// volumeKey identifies the volume a volume event is about: its name and CreatedAt, so
// a new volume that took a freed name starts with no history.
func volumeKey(name, createdAt string) string { return name + "\x00" + createdAt }

// LatestByLineage returns the latest image-current or lineage-removed record of each
// lineage of configKey.
func LatestByLineage(records []Record, configKey string) map[string]Record {
	out := map[string]Record{}
	for _, r := range records {
		if (r.Kind != KindImageCurrent && r.Kind != KindLineageRemoved) || r.ConfigKey != configKey {
			continue
		}
		if cur, ok := out[r.Lineage]; !ok || newer(r, cur) {
			out[r.Lineage] = r
		}
	}
	return out
}

// LineageChanges returns the image records to write so that configKey's history
// matches current, its lineages and their present image IDs and references: an
// image-current record for each lineage whose latest record does not name its image,
// and a lineage-removed record for each recorded lineage no longer configured. A
// lineage whose image is not present (no ID) gets no record until it is pulled.
func LineageChanges(controllerID, configKey string, current map[string]ProtectedImage, records []Record) []Record {
	latest := LatestByLineage(records, configKey)
	var out []Record
	for lineage, img := range current {
		if img.ImageID == "" {
			continue
		}
		if l, ok := latest[lineage]; ok && l.Kind == KindImageCurrent && l.ImageID == img.ImageID {
			continue
		}
		out = append(out, Record{Kind: KindImageCurrent, ControllerID: controllerID, ConfigKey: configKey,
			Lineage: lineage, ImageID: img.ImageID, ImageRef: img.Ref})
	}
	for lineage, l := range latest {
		if _, ok := current[lineage]; ok || l.Kind == KindLineageRemoved {
			continue
		}
		out = append(out, Record{Kind: KindLineageRemoved, ControllerID: controllerID, ConfigKey: configKey, Lineage: lineage})
	}
	slices.SortFunc(out, func(a, b Record) int { return strings.Compare(a.Lineage, b.Lineage) })
	return out
}

// LatestVolumeEvents returns the latest volume event per volume (name and CreatedAt).
func LatestVolumeEvents(records []Record) map[string]Record {
	out := map[string]Record{}
	for _, r := range records {
		if !r.Kind.isVolumeEvent() {
			continue
		}
		k := volumeKey(r.TargetVolume, r.TargetCreated)
		if cur, ok := out[k]; !ok || newer(r, cur) {
			out[k] = r
		}
	}
	return out
}
