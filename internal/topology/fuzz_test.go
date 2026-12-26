package topology

import (
	"strings"
	"testing"
)

// FuzzSidecarParsers feeds the three parsers of the DinD I/O report, whose input comes
// from a container that ran a job.
func FuzzSidecarParsers(f *testing.F) {
	f.Add("io_stat\nio 8:0 rbytes=1 wbytes=2 rios=1 wios=1\nio 8:16")
	f.Add("driver overlay2\nstore containerd\ncontent_kib 12\nimage sha256:a 10\nimage sha256:a 10")
	f.Add(`{"blkio_stats":{"io_service_bytes_recursive":[{"op":"Write","value":3}]}}`)
	f.Fuzz(func(_ *testing.T, out string) {
		_, _ = parseIOStat(out)
		_, _ = parseImageProbe(out)
		_, _ = parseBlkioWriteBytes(strings.NewReader(out))
	})
}
