# Contributing

Thanks for helping. This is a small project with one maintainer, so a short
conversation before a large change saves everyone time.

- **Small fixes:** open a pull request.
- **New features or behaviour changes:** open an issue first.
- **Questions:** use [Discussions](https://github.com/TzuH-Hsu/garm-provider-docker/discussions).
- **Security problems:** follow [SECURITY.md](SECURITY.md). Do not open a public issue.

Please follow the [Code of Conduct](CODE_OF_CONDUCT.md).

Scheduling policy, such as limits across a whole host or fleet, belongs in
GARM rather than in this provider.

## Set up

You need Go 1.26.0 or newer. The `toolchain` line in [`go.mod`](go.mod) names
the Go release that builds the published binaries, and the `go` command
downloads it on first use when your installed Go is older. Docker is needed
only for the live test suite (`dockerverify`).

```sh
git clone https://github.com/TzuH-Hsu/garm-provider-docker
cd garm-provider-docker
go build -o garm-provider-docker .
```

## Test

These are the checks CI runs on every pull request:

```sh
scripts/check-go-version.sh
scripts/check-wording.sh
go build ./...
go vet ./...
golangci-lint run ./...
gofmt -l .
go test ./... -race -count=1
shellcheck runner-images/common/entrypoint.sh runner-images/common/build/*.sh runner-images/common/commands/* \
  runner-images/common/hooks/*.sh runner-images/common/hooks/job-started.d/*.sh \
  scripts/*.sh
```

`scripts/check-go-version.sh` checks that the installed Go, the `toolchain`
line in `go.mod` and the `golang` image in the `Dockerfile` agree, and that the
`go` line has not moved (see [Updating Go](#updating-go)).

The parsers of input from outside, such as the config, `extra_specs` and the
output of helper containers, have fuzz tests. `go test` runs only their seed
inputs. After a change to one of them, let it search for a minute, for example:

```sh
go test ./internal/extraspecs -run '^$' -fuzz '^FuzzParseAndResolve$' -fuzztime 1m
```

CI also runs `scripts/govulncheck.sh` on every pull request and once a day.
It fails on a vulnerability that this module's code reaches and that has a
fixed version, and reports the rest. It is a separate check, not part of the
required one, because a new advisory can turn it red on a pull request that
did not cause it.

`scripts/check-wording.sh` rejects unexplained short codes, such as a letter and
a number standing for a work item, in any tracked file. Explain the reason in
words, or link an issue or ADR.

CI runs golangci-lint v2.15.0 with the settings in `.golangci.yml`. Install the
same version from its
[release binaries](https://golangci-lint.run/docs/welcome/install/local/).

The live suite creates real containers, networks and volumes, so it needs a
Docker daemon. Run it on a machine you can spare, not on a host that serves
production jobs:

```sh
go test -tags dockerverify -v -count=1 -timeout 5m -run '^TestLive' ./internal/provider/
go test -tags dockerverify -v -count=1 -timeout 25m ./internal/verify/...
```

Run the two commands one after the other: some tests in `internal/verify` fail
if other containers come and go meanwhile. Name a live test in
`internal/provider` `TestLive...`, or the first command skips it.

The [Live tests workflow](.github/workflows/live-tests.yml) runs both on `main`
once a week, and a maintainer can start it by hand. It does not run on pull
requests, so if you change what a live test covers, run that test yourself.

The [end-to-end test with a real GARM (live gate)](docs/live-gate.md) runs real
GitHub jobs. If your change affects the runner lifecycle, say whether you ran it.

## Project layout

| Path | What it holds |
|---|---|
| `main.go` | Entry point; dispatches GARM commands |
| `internal/garmenv` | Reads GARM's execution environment |
| `internal/config` | Provider config and its JSON Schema |
| `internal/extraspecs` | Per-pool `extra_specs` validation |
| `internal/provider` | Implements GARM's commands: create, delete, list, status |
| `internal/spec` | Builds container, network and volume specs |
| `internal/topology` | Creates and tears down each job's Docker resources |
| `internal/docker` | Narrow Docker client interface, with a fake for tests |
| `internal/metadata` | Calls GARM's metadata and status endpoints |
| `internal/hostgc` | Host GC decisions (ADR-007): resource names, protection records, disk pressure, notices; no Docker calls |
| `internal/timing` | Time windows that several packages derive from one constant |
| `internal/logging` | Logging and safe handling of runner log lines |
| `internal/verify` | Live tests of the built provider, behind the `dockerverify` build tag |
| `internal/entrypoint` | Tests of the runner image's entrypoint script (no production code) |
| `internal/jobhooks` | Tests of the runner image's job-started hook scripts (no production code) |
| `internal/releasecheck` | Tests of `scripts/check-tag-on-main.sh` and of the publishing jobs in `images.yml` (no production code) |
| `internal/version` | The version string that release builds stamp in |
| `internal/runnerversion` | Tests of `scripts/check-runner-version.sh` (no production code) |
| `runner-images/` | Runner images, their entrypoint and job-started hook |
| `scripts/` | CI checks (`check-go-version.sh`, `check-wording.sh`, `govulncheck.sh`, `check-runner-version.sh`), the release tag check (`check-tag-on-main.sh`) and the live gate (`live-gate.sh`) |
| `examples/` | Example provider configs; a test loads both |
| `docs/adr/` | Design decisions and their reasoning ([index](docs/adr/README.md)) |

## Updating Go

Renovate proposes Go toolchain updates, and Dependabot proposes module updates.
The `go` line in `go.mod` is the language version and is held on purpose, so
leave it alone; `scripts/check-go-version.sh` fails CI if it changes.

If the bot is unavailable, bump by hand in one pull request:

1. Set the `toolchain` line in `go.mod` to the new release.
2. Set the `golang` tag and digest on the `FROM` line of the `Dockerfile` to the
   same release. Get the multi-arch index digest with
   `docker buildx imagetools inspect golang:<version> --format '{{.Manifest.Digest}}'`.
3. Run `scripts/check-go-version.sh`.

## Updating the runner

GitHub stops sending jobs to a runner that is not updated within
[63 days](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#runner-software-updates-on-self-hosted-runners)
of a newer `actions/runner` version becoming available. The runner images get
their version from the `myoung34/github-runner` base, and Dependabot proposes a
new base digest once a month. CI runs `scripts/check-runner-version.sh` every
day for the pinned bases and for the published `:latest` runner images. It fails
when the runner in one of them has less than 28 days left. An update reaches
users only with a release, so the check of the published images stays red until
the release is published. When it fails:

1. Merge the Dependabot pull request, or set the digest on the `FROM` line of
   both `runner-images/*/Dockerfile` by hand. Get the multi-arch index digest
   with `docker buildx imagetools inspect myoung34/github-runner:ubuntu-noble`
   (and `:ubuntu-resolute`).
2. Run `scripts/check-runner-version.sh`.
3. [Cut a release](RELEASING.md) and tell users the date on its release page.

For a critical security update, GitHub stops sending jobs to older runners right
away, without the 63 days. The check cannot see that a release is critical, so
also [watch the releases](https://github.com/actions/runner/releases) of
`actions/runner`.

## Branches and commits

Name branches `<type>/<short-description>`, for example
`fix/runner-localhost-ipv4`. Write commits in the same form:

```text
<type>: <what changed, in the imperative>
```

| Type | Use for |
|---|---|
| `feat` | New behaviour |
| `fix` | Bug fixes |
| `docs` | Documentation only |
| `refactor` | Code changes with no behaviour change |
| `test` | Tests only |
| `perf` | Performance |
| `deps` | Go toolchain, module and base image updates |
| `build` | Build settings |
| `ci` | Workflows and repository automation |
| `chore` | Other maintenance |

A scope is optional, for example `fix(images): ...`.

Mark a breaking change with `!`, for example
`fix!: reject multi-line extra_env values`, and add a line to the pull request
description that starts with `BREAKING CHANGE:` and says what to do. A change is
breaking if a config, `extra_specs` or setup that worked before can stop
working, even when the change is a fix.

Please don't use tool-generated branch names such as `claude/...`, `codex/...`
or `copilot/...`.

## Pull requests

- Keep each pull request to one change.
- Fill in the template. 60 to 200 words are enough for most changes; put design
  reasoning in an issue or ADR and link it.
- Under Testing, give what CI does not run, and what you did not test. Leave out
  the checks that CI repeats.
- Add tests for behaviour changes. Update the docs when behaviour or
  configuration changes.
- CI must pass, and review threads must be resolved.
- Write the title in the commit form above and say what changes for the user,
  without ADR numbers or phases: `feat: remove old cache volumes automatically
  (opt-in)`, not `feat: host GC act mode (phase 2)`. Release Please builds
  the changelog and the release notes from the titles of `feat`, `fix`, `perf`,
  `revert` and `deps` changes and from `BREAKING CHANGE:` lines, so do not edit
  `CHANGELOG.md`.
- Pull requests are squash-merged. The title becomes the commit title. The
  description is the default commit message, which the maintainer may shorten
  when merging, keeping any `BREAKING CHANGE:` line.

## AI tools

AI tools are welcome. If one wrote a meaningful part of your change, say so in
the PR. Test it, understand it, and be ready to explain it in review. Please
check anything your own agent opens or posts before it goes out.

## License

By contributing, you agree that your contribution is licensed under
[Apache-2.0](LICENSE).
