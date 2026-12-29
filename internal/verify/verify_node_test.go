//go:build dockerverify

// Node.js of the real runner images, used the way a job without a setup step does.

package verify

import (
	"regexp"
	"strings"
	"testing"
)

// verifyNode checks, offline and as the runner user, that a job gets Node 24, can
// install and replace global packages without sudo, and gets a Node that a setup
// action puts first on PATH instead of the image's own, and that the preinstalled
// pnpm works with either.
func verifyNode(t *testing.T, tag string) {
	t.Helper()
	const script = `set -euo pipefail
work=$(mktemp -d); cd "$work"
echo "node=$(node -p 'process.versions.node.split(".")[0]')"

# A package with a command and a man page: npm links both into the prefix.
mkdir -p fixture/man; printf '#!/bin/sh\necho from-npm\n' > fixture/run.sh; echo x > fixture/man/garm-fixture.7
printf '{"name":"garm-fixture","version":"1.0.0","bin":"run.sh","man":"man/garm-fixture.7"}' > fixture/package.json
npm install -g --offline --install-links --no-audit --no-fund ./fixture >/dev/null
echo "global=$(garm-fixture)"

# corepack takes over the yarn and pnpm commands.
corepack enable
echo "corepack=$(readlink /usr/local/bin/yarn) $(readlink /usr/local/bin/pnpm)"

# A setup action puts its directory first on PATH.
mkdir setup; printf '#!/bin/sh\necho from-setup-node\n' > setup/node; chmod +x setup/node
echo "setup=$(PATH="$work/setup:$PATH" node)"
`
	out, err := dockerTry("run", "--rm", "--network", "none", "--user", "runner", "-e", "HOME=/home/runner",
		"--entrypoint", "bash", tag, "-c", script)
	if err != nil {
		t.Errorf("Node.js does not work for the runner user: %v\n%s", err, out)
		return
	}
	for _, want := range []string{
		"node=24",
		"global=from-npm",
		"corepack=../lib/node_modules/corepack/dist/yarn.js ../lib/node_modules/corepack/dist/pnpm.js",
		"setup=from-setup-node",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("Node.js probe lacks %q:\n%s", want, out)
		}
	}

	out, err = dockerTry("run", "--rm", "--network", "none", "--user", "runner", "-e", "HOME=/home/runner",
		"--entrypoint", "bash", tag, "-c",
		`mkdir /tmp/bin && printf '#!/bin/sh\nexit 9\n' > /tmp/bin/node && chmod +x /tmp/bin/node && PATH="/tmp/bin:$PATH" pnpm --version`)
	if err != nil {
		t.Errorf("the preinstalled pnpm does not fall back from a node that it cannot run with: %v\n%s", err, out)
	}

	verifyPnpmAddons(t, tag)
}

// verifyPnpmAddons checks that jobs which share a pnpm store but not a Node.js version
// each get what an install script built with their own Node.js. The base image's Node.js
// stands in for the one of a setup action. A wrapper makes it report a version that pnpm
// does not support.
func verifyPnpmAddons(t *testing.T, tag string) {
	t.Helper()
	const script = `set -euo pipefail
work=$(mktemp -d); cd "$work"
mkdir -p package other old
printf '{"name":"probe","version":"1.0.0","scripts":{"install":"node build.js"}}' > package/package.json
echo 'require("fs").writeFileSync("abi", process.versions.modules)' > package/build.js
tar -czf probe.tgz package
ln -s /usr/bin/node other/node
printf '#!/bin/sh\n[ "$1" = --version ] && { echo v16.20.2; exit; }\nexec /usr/bin/node "$@"\n' > old/node; chmod +x old/node

job() {
  mkdir "$1"; cd "$1"
  printf '{"name":"job","version":"1.0.0","dependencies":{"probe":"file:../probe.tgz"}}' > package.json
  pnpm install --offline --store-dir "$work/store" >log 2>&1 || { cat log; exit 1; }
  echo "$1: built=$(cat node_modules/probe/abi) own=$(node -p process.versions.modules)"
  cd ..
}
job image1
(PATH="$work/other:$PATH"; job other1)
(PATH="$work/old:$PATH"; job old1)
job image2
(PATH="$work/other:$PATH"; job other2)
`
	out, err := dockerTry("run", "--rm", "--network", "none", "--user", "runner", "-e", "HOME=/home/runner",
		"--entrypoint", "bash", tag, "-c", script)
	if err != nil {
		t.Errorf("pnpm install with an install script failed: %v\n%s", err, out)
		return
	}
	jobs := regexp.MustCompile(`(?m)^(\w+): built=(\d+) own=(\d+)$`).FindAllStringSubmatch(out, -1)
	if len(jobs) != 5 || jobs[0][3] == jobs[1][3] {
		t.Fatalf("want five jobs with two Node.js versions:\n%s", out)
	}
	for _, job := range jobs {
		if job[2] != job[3] {
			t.Errorf("job %s got an addon for ABI %s, but its Node.js has ABI %s:\n%s", job[1], job[2], job[3], out)
		}
	}
}
