package hostgc

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Notices: conditions that need the operator (ADR-007, Where the operator sees it).
const (
	NoticePressureSoft    = "pressure_soft"
	NoticePressureHard    = "pressure_hard"
	NoticePressureUnknown = "pressure_unknown"
	NoticeNoReaper        = "no_reaper"
	NoticeStartFailed     = "start_failed"
	NoticeDeadlineHit     = "deadline_hit"
	NoticeGuardRecovered  = "guard_recovered"
	NoticeUntouchedImages = "untouched_images"
	NoticeInactiveCtrl    = "inactive_controller"
	NoticeNoLogFile       = "no_log_file"
)

const (
	noticeFieldSeparator = ","
	// NoticeWindow is how long a notice is carried forward after it was last seen.
	NoticeWindow = 7 * 24 * time.Hour
)

// Notice is when a condition was first and last seen in the carried window.
type Notice struct {
	First time.Time
	Last  time.Time
}

// Notices maps a notice name to when it was seen.
type Notices map[string]Notice

// ParseNotices reads the notices from a result container's labels. A malformed value
// is dropped.
func ParseNotices(labels map[string]string) Notices {
	out := Notices{}
	for k, v := range labels {
		name, ok := strings.CutPrefix(k, LabelNoticePrefix)
		if !ok || name == "" {
			continue
		}
		first, last, ok := strings.Cut(v, noticeFieldSeparator)
		if !ok {
			continue
		}
		f, okF := ParseTime(first)
		l, okL := ParseTime(last)
		if okF && okL && !l.Before(f) {
			out[name] = Notice{First: f, Last: l}
		}
	}
	return out
}

// CarryForward returns the notices last seen within NoticeWindow of now.
func (n Notices) CarryForward(now time.Time) Notices {
	out := Notices{}
	for k, v := range n {
		if now.Sub(v.Last) <= NoticeWindow {
			out[k] = v
		}
	}
	return out
}

// Merge returns n with other's notices added: for a notice in both, the earlier first
// and the later last time.
func (n Notices) Merge(other Notices) Notices {
	out := maps.Clone(n)
	if out == nil {
		out = Notices{}
	}
	for k, v := range other {
		cur, ok := out[k]
		if !ok {
			out[k] = v
			continue
		}
		if v.First.Before(cur.First) {
			cur.First = v.First
		}
		if v.Last.After(cur.Last) {
			cur.Last = v.Last
		}
		out[k] = cur
	}
	return out
}

// Seen returns a copy of n with name seen at now.
func (n Notices) Seen(name string, now time.Time) Notices {
	out := maps.Clone(n)
	if out == nil {
		out = Notices{}
	}
	v, ok := out[name]
	if !ok {
		v.First = now
	}
	v.Last = now
	out[name] = v
	return out
}

// Labels returns the notices as result-container labels.
func (n Notices) Labels() map[string]string {
	out := make(map[string]string, len(n))
	for k, v := range n {
		out[LabelNoticePrefix+k] = FormatTime(v.First) + noticeFieldSeparator + FormatTime(v.Last)
	}
	return out
}

// Names returns the notice names, sorted.
func (n Notices) Names() []string { return slices.Sorted(maps.Keys(n)) }

// Summary is the round's aggregate fields, in the order they were added. The same
// fields make the round's log line and its result-container labels.
type Summary struct {
	keys   []string
	values map[string]string
}

// Set records field = value, keeping the first position of a field set twice.
func (s *Summary) Set(field string, value any) {
	if s.values == nil {
		s.values = map[string]string{}
	}
	if _, ok := s.values[field]; !ok {
		s.keys = append(s.keys, field)
	}
	s.values[field] = fmt.Sprint(value)
}

// Get returns a field's value.
func (s *Summary) Get(field string) string { return s.values[field] }

// LogArgs returns the fields as slog key-value pairs.
func (s *Summary) LogArgs() []any {
	out := make([]any, 0, 2*len(s.keys))
	for _, k := range s.keys {
		out = append(out, k, s.values[k])
	}
	return out
}

// Labels returns the fields as result-container labels.
func (s *Summary) Labels() map[string]string {
	out := make(map[string]string, len(s.keys))
	for _, k := range s.keys {
		out[LabelSummaryPrefix+k] = s.values[k]
	}
	return out
}

// ResultFields returns a result container's summary fields and notices, each sorted
// by name, for `host-gc status`.
func ResultFields(labels map[string]string) (summary, notices [][2]string) {
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if f, ok := strings.CutPrefix(k, LabelSummaryPrefix); ok {
			summary = append(summary, [2]string{f, labels[k]})
		}
	}
	n := ParseNotices(labels)
	for _, k := range n.Names() {
		notices = append(notices, [2]string{k, "first " + FormatTime(n[k].First) + ", last " + FormatTime(n[k].Last)})
	}
	return summary, notices
}
