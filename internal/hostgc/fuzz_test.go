package hostgc

import "testing"

func FuzzParseProbe(f *testing.F) {
	f.Add("/ 1f 4096 100 50 10 5\n" + ProbeMountDir + " 1f 4096 100 50 10 5\n")
	f.Add("/ 0 4096 100 50 10 5\n" + ProbeMountDir + " 0 4096 100 50 10 5\n/ 0 4096 100 49 10 4\n" + ProbeMountDir + " 0 4096 100 49 10 4")
	f.Add("/ 1f 9223372036854775807 2 2 0 0\n" + ProbeMountDir + " 1f 1 1 1 0 0")
	f.Add("/ 1f 9223372036854775807 3 0 0 0\n" + ProbeMountDir + " 1f 1 1 1 0 0")
	f.Fuzz(func(t *testing.T, out string) {
		p, err := ParseProbe(out)
		if err != nil {
			return
		}
		for _, r := range []FSReading{p.Root, p.Volume} {
			if r.FreeBytes() < 0 || r.TotalBytes()/r.BlockSize != r.Blocks {
				t.Errorf("%+v overflows: %d bytes, %d free", r, r.TotalBytes(), r.FreeBytes())
			}
		}
	})
}
