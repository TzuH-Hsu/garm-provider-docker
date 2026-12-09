package provider

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/docker"
)

// HostGCCommand is the first argument of the operator subcommands
// `garm-provider-docker host-gc status|run`.
const HostGCCommand = "host-gc"

// hostGCStatusTimeout bounds `host-gc status`, which only lists containers.
const hostGCStatusTimeout = 30 * time.Second

// hostGCUsage is printed for a malformed `host-gc` command line.
const hostGCUsage = `usage:
  garm-provider-docker host-gc status [--config PATH] [--controller ID]
  garm-provider-docker host-gc run    [--config PATH]  --controller ID

  --config      the provider config file (default: $GARM_PROVIDER_CONFIG_FILE)
  --controller  the GARM controller ID (default: $GARM_CONTROLLER_ID); required by run.
                "garm-cli controller show" prints it.
`

// runHostGCOnceFn is RunHostGCOnce; a seam for tests.
var runHostGCOnceFn = RunHostGCOnce

// RunHostGCCommand runs `garm-provider-docker host-gc <sub> [flags]`; args excludes
// the program name and "host-gc". It returns the exit code: 0 when the command ran or
// skipped, non-zero on a usage, config or daemon error.
func RunHostGCCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, hostGCUsage)
		return hostGCExitRequest
	}
	sub := args[0]
	fs := flag.NewFlagSet("host-gc "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", os.Getenv("GARM_PROVIDER_CONFIG_FILE"), "provider config file")
	ctrl := fs.String("controller", os.Getenv("GARM_CONTROLLER_ID"), "GARM controller ID")
	if err := fs.Parse(args[1:]); err != nil || fs.NArg() != 0 {
		fmt.Fprint(stderr, hostGCUsage)
		return hostGCExitRequest
	}
	if *cfgPath == "" {
		fmt.Fprintln(stderr, "host-gc: no config file; pass --config or set GARM_PROVIDER_CONFIG_FILE")
		return hostGCExitRequest
	}
	switch sub {
	case "status":
		return hostGCStatusCommand(*cfgPath, *ctrl, stdout, stderr)
	case "run":
		if *ctrl == "" {
			fmt.Fprintln(stderr, "host-gc run: no controller ID; pass --controller or set GARM_CONTROLLER_ID")
			return hostGCExitRequest
		}
		return runHostGCOnceFn(*cfgPath, *ctrl, stdout)
	default:
		fmt.Fprint(stderr, hostGCUsage)
		return hostGCExitRequest
	}
}

// hostGCStatusCommand loads the config for its docker_host and prints the results.
func hostGCStatusCommand(cfgPath, controllerID string, stdout, stderr io.Writer) int {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(stderr, "host-gc status: failed to load the provider config: %v\n", err)
		return hostGCExitRequest
	}
	cli, err := newHostGCClient(cfg.DockerHost)
	if err != nil {
		fmt.Fprintf(stderr, "host-gc status: failed to create the docker client: %v\n", err)
		return hostGCExitDaemon
	}
	return printHostGCStatus(cli, controllerID, stdout, stderr)
}

// printHostGCStatus prints the status through cli and maps an error to an exit code.
func printHostGCStatus(cli docker.Client, controllerID string, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), hostGCStatusTimeout)
	defer cancel()
	if err := HostGCStatus(ctx, cli, controllerID, stdout); err != nil {
		fmt.Fprintf(stderr, "host-gc status: %v\n", err)
		if errors.Is(err, context.DeadlineExceeded) {
			return hostGCExitTimeout
		}
		return hostGCExitDaemon
	}
	return hostGCExitOK
}
