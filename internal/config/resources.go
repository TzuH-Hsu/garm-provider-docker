package config

import "fmt"

// Resources is the [resources] table: memory and CPU limits. PID limits are not
// offered (ADR-005).
type Resources struct {
	// RunnerMemory is the runner container's limit, a byte size (see
	// ParseByteSize). Empty means unlimited.
	RunnerMemory string `toml:"runner_memory"`

	// DindMemory is the sidecar's limit. It is unused when dind_mode is "none".
	DindMemory string `toml:"dind_memory"`

	// RunnerCPUs is the runner container's hard CPU limit, a number of CPUs such as
	// "1.5" (see ParseCPUs). Empty means unlimited.
	RunnerCPUs string `toml:"runner_cpus"`

	// DindCPUs is the sidecar's limit, shared by every container a job starts in it.
	// It is unused when dind_mode is "none".
	DindCPUs string `toml:"dind_cpus"`
}

// validate checks that the values that are set parse. Empty is valid.
func (r Resources) validate() error {
	if r.RunnerMemory != "" {
		if _, err := ParseByteSize(r.RunnerMemory); err != nil {
			return fmt.Errorf("runner_memory %q: %w", r.RunnerMemory, err)
		}
	}
	if r.DindMemory != "" {
		if _, err := ParseByteSize(r.DindMemory); err != nil {
			return fmt.Errorf("dind_memory %q: %w", r.DindMemory, err)
		}
	}
	if r.RunnerCPUs != "" {
		if _, err := ParseCPUs(r.RunnerCPUs); err != nil {
			return fmt.Errorf("runner_cpus %q: %w", r.RunnerCPUs, err)
		}
	}
	if r.DindCPUs != "" {
		if _, err := ParseCPUs(r.DindCPUs); err != nil {
			return fmt.Errorf("dind_cpus %q: %w", r.DindCPUs, err)
		}
	}
	return nil
}

// runnerMemoryBytes returns RunnerMemory in bytes, or 0 (unlimited) when unset.
// It can fail only for a Resources that skipped validate.
func (r Resources) runnerMemoryBytes() (int64, error) {
	if r.RunnerMemory == "" {
		return 0, nil
	}
	return ParseByteSize(r.RunnerMemory)
}

func (r Resources) dindMemoryBytes() (int64, error) {
	if r.DindMemory == "" {
		return 0, nil
	}
	return ParseByteSize(r.DindMemory)
}

// EffectiveRunnerMemoryBytes returns the flavor's runner_memory in bytes, else
// [resources].runner_memory; 0 means unlimited. An empty or unknown flavorName
// uses the config-wide value: checking the name is internal/extraspecs' job.
func (c Config) EffectiveRunnerMemoryBytes(flavorName string) (int64, error) {
	if fl, ok := c.Flavors[flavorName]; ok && fl.RunnerMemory != "" {
		return ParseByteSize(fl.RunnerMemory)
	}
	return c.Resources.runnerMemoryBytes()
}

// EffectiveDindMemoryBytes is EffectiveRunnerMemoryBytes for the sidecar's limit.
func (c Config) EffectiveDindMemoryBytes(flavorName string) (int64, error) {
	if fl, ok := c.Flavors[flavorName]; ok && fl.DindMemory != "" {
		return ParseByteSize(fl.DindMemory)
	}
	return c.Resources.dindMemoryBytes()
}

// runnerNanoCPUs returns RunnerCPUs in Docker's NanoCPUs, or 0 (unlimited) when unset.
func (r Resources) runnerNanoCPUs() (int64, error) {
	if r.RunnerCPUs == "" {
		return 0, nil
	}
	return ParseCPUs(r.RunnerCPUs)
}

func (r Resources) dindNanoCPUs() (int64, error) {
	if r.DindCPUs == "" {
		return 0, nil
	}
	return ParseCPUs(r.DindCPUs)
}

// EffectiveRunnerNanoCPUs is EffectiveRunnerMemoryBytes for the runner's CPU limit,
// in Docker's NanoCPUs.
func (c Config) EffectiveRunnerNanoCPUs(flavorName string) (int64, error) {
	if fl, ok := c.Flavors[flavorName]; ok && fl.RunnerCPUs != "" {
		return ParseCPUs(fl.RunnerCPUs)
	}
	return c.Resources.runnerNanoCPUs()
}

// EffectiveDindNanoCPUs is EffectiveRunnerNanoCPUs for the sidecar's limit.
func (c Config) EffectiveDindNanoCPUs(flavorName string) (int64, error) {
	if fl, ok := c.Flavors[flavorName]; ok && fl.DindCPUs != "" {
		return ParseCPUs(fl.DindCPUs)
	}
	return c.Resources.dindNanoCPUs()
}
