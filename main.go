// Command garm-provider-docker is a GARM external provider that manages GitHub
// Actions runners as Docker containers on a single Docker host.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	execcommon "github.com/cloudbase/garm-provider-common/execution/common"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/garmenv"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/logging"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/provider"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/version"
)

// Version is empty unless the build stamps it with -X main.Version, as the
// GARM container image does for every provider it bundles. Release builds
// stamp internal/version.Version instead.
var Version string

func main() {
	version.UseMainStamp(Version)

	// The detached status watcher is this binary re-executed with a hidden
	// argument. It reads its request from stdin, not GARM's environment.
	if len(os.Args) == 2 && os.Args[1] == provider.StatusWatcherArg {
		slog.SetDefault(logging.New())
		os.Exit(provider.RunStatusWatcher(os.Stdin))
	}
	// A detached host GC round is the same kind of re-execution (ADR-007).
	if len(os.Args) == 2 && os.Args[1] == provider.HostGCRoundArg {
		slog.SetDefault(logging.New())
		os.Exit(provider.RunHostGCRound(os.Stdin))
	}
	// Operator subcommands: `host-gc status` and `host-gc run`. GARM itself never
	// passes arguments.
	if len(os.Args) >= 2 && os.Args[1] == provider.HostGCCommand {
		slog.SetDefault(logging.New())
		os.Exit(provider.RunHostGCCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	os.Exit(run())
}

func run() int {
	ctx := context.Background()

	slog.SetDefault(logging.New())

	command := os.Getenv("GARM_COMMAND")
	slog.InfoContext(ctx, "starting garm-provider-docker", "command", command)

	env, err := garmenv.GetEnvironment()
	if err != nil {
		slog.ErrorContext(ctx, "failed to read execution environment", "command", command, "error", err)
		return 1
	}

	cfg, err := config.Load(env.ProviderConfigFile)
	if err != nil {
		slog.ErrorContext(ctx, "failed to load provider config", "command", command, "error", err)
		return 1
	}

	// The log file path and the configured level live in the config, so
	// everything logged above went to stderr only, at the environment's level.
	logger, closer := logging.NewConfigured(cfg.Logging.File, logging.ResolveLevel(cfg.Logging.Level))
	defer closer.Close()
	slog.SetDefault(logger)

	cli, err := docker.NewMobyClient(cfg.DockerHost)
	if err != nil {
		slog.ErrorContext(ctx, "failed to create docker client", "command", command, "error", err)
		return 1
	}

	prov, err := provider.New(cli, cfg, env.ControllerID, providerOptions(ctx, env.ProviderConfigFile)...)
	if err != nil {
		slog.ErrorContext(ctx, "failed to construct provider", "command", command, "error", err)
		return 1
	}

	result, err := env.Run(ctx, prov)
	if err != nil {
		exitCode := execcommon.ResolveErrorToExitCode(err)
		// GARM treats not found on delete as success, so a normal reap must not
		// read as a failure (docs/garm-contract.md).
		if exitCode == execcommon.ExitCodeNotFound {
			slog.InfoContext(ctx, "command completed: instance already gone", "command", command, "exit_code", exitCode, "error", err)
		} else {
			slog.ErrorContext(ctx, "command failed", "command", command, "exit_code", exitCode, "error", err)
		}
		return exitCode
	}

	if result != "" {
		fmt.Fprintln(os.Stdout, result)
	}
	slog.InfoContext(ctx, "command completed", "command", command, "exit_code", 0)
	return 0
}

// providerOptions returns the options of a GARM call. Host GC needs the config file's
// absolute path; without it the call keeps its housekeeping inline.
func providerOptions(ctx context.Context, configFile string) []provider.Option {
	abs, err := filepath.Abs(configFile)
	if err != nil {
		slog.WarnContext(ctx, "cannot resolve the provider config path; host GC housekeeping runs inline", "error", err)
		return nil
	}
	return []provider.Option{provider.WithConfigPath(abs)}
}
