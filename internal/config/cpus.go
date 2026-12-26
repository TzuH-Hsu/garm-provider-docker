package config

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const (
	// nanoPerCPU converts CPUs to the unit of Docker's NanoCPUs field.
	nanoPerCPU int64 = 1_000_000_000

	// cpuDecimals is how many decimals a NanoCPUs value can express.
	cpuDecimals = 9

	// minNanoCPUs is 0.01 CPU, the kernel's smallest quota (1 ms) in Docker's 100 ms
	// period. Docker accepts less at create, and the container then fails to start with
	// an "invalid argument" error from the cgroup file system.
	minNanoCPUs = nanoPerCPU / 100
)

var cpusRE = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]+))?$`)

// ParseCPUs parses a CPU limit such as "2" or "1.5" into Docker's NanoCPUs. Zero means
// unlimited, as for a byte size. Any other value below 0.01, more than nine decimals, a
// sign, a unit and an exponent are errors. An upper bound is not checked here: it is the
// host's CPU count, which the daemon enforces at create.
func ParseCPUs(s string) (int64, error) {
	m := cpusRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, fmt.Errorf("CPU limit %q must be a plain decimal number such as \"2\" or \"1.5\"", s)
	}
	whole, fraction := m[1], m[2]
	if len(fraction) > cpuDecimals {
		return 0, fmt.Errorf("CPU limit %q has more than %d decimals", s, cpuDecimals)
	}

	// Integer arithmetic, so "1.1" is exact.
	cpus, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("CPU limit %q has an invalid whole part: %w", s, err)
	}
	nano, err := strconv.ParseInt(fraction+strings.Repeat("0", cpuDecimals-len(fraction)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("CPU limit %q has an invalid fraction: %w", s, err)
	}
	if cpus > (math.MaxInt64-nano)/nanoPerCPU {
		return 0, fmt.Errorf("CPU limit %q is too large", s)
	}
	total := cpus*nanoPerCPU + nano
	if total > 0 && total < minNanoCPUs {
		return 0, fmt.Errorf("CPU limit %q is below 0.01, the smallest limit a container can start with", s)
	}
	return total, nil
}

// ParsePositiveCPUs is ParseCPUs but also rejects zero in any spelling. It is for a
// pool's override, for the reason ParsePositiveByteSize gives: Docker treats zero as
// unlimited, so accepting it would remove the operator's ceiling.
func ParsePositiveCPUs(s string) (int64, error) {
	n, err := ParseCPUs(s)
	if err != nil {
		return 0, err
	}
	if n <= 0 {
		return 0, fmt.Errorf("CPU limit %q must be a positive value (Docker treats 0 as unlimited, which would remove the operator's ceiling)", s)
	}
	return n, nil
}
