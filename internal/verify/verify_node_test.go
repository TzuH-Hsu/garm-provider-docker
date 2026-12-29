//go:build dockerverify

// Node.js of the real runner images, used the way a job without a setup step does.

package verify

import (
	"strings"
	"testing"
)

// verifyNode checks, offline and as the runner user, that a job gets Node 24, can
// install and replace global packages without sudo, and gets a Node that a setup
// action puts first on PATH instead of the image's own, while the preinstalled
// pnpm keeps the Node it was tested with.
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
		t.Errorf("the preinstalled pnpm depends on the node that a job puts on PATH: %v\n%s", err, out)
	}
}
