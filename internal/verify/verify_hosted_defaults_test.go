//go:build dockerverify

package verify

import (
	"strings"
	"testing"
)

// verifyHostedDefaults runs, as a job step would, what workflows written for
// GitHub-hosted runners expect to work without setup. The PATH comes from the real
// exec_as_runner of the image's entrypoint.
func verifyHostedDefaults(t *testing.T, tag, llvmMajor string) {
	t.Helper()
	step := func(script string) (string, error) {
		return dockerTry("run", "--rm", "--entrypoint", "bash", "-e", "STEP="+script, tag, "-c",
			`source /entrypoint.sh && exec_as_runner bash -e -o pipefail -c "$STEP" </dev/null`)
	}

	for _, tc := range []struct{ name, script, want string }{
		// apt asks before it removes a package, and reads end of file as "no".
		{"apt answers yes", "sudo apt-get remove file; ! command -v file; echo apt-ok", "apt-ok"},
		{"pip installs without a virtual environment", "pip3 install --no-index pip", "already satisfied"},
		{"python is python3", "python -c 'import sys; print(\"python\", sys.version_info.major)'", "python 3"},
		{"clang", "clang --version", "version " + llvmMajor + "."},
		{"clang++", "clang++ --version", "version " + llvmMajor + "."},
		{"gcc stays the default compiler", "cc --version", "Free Software Foundation"},
		{"GitHub's SSH host keys are known", "ssh-keygen -F github.com -f /etc/ssh/ssh_known_hosts && echo keys-ok", "keys-ok"},
		{
			"a tool in the runner's home is found",
			"mkdir -p ~/.local/bin && printf '#!/bin/sh\\necho from-home\\n' > ~/.local/bin/garm-probe && chmod +x ~/.local/bin/garm-probe && garm-probe",
			"from-home",
		},
		{
			"but not by sudo",
			"mkdir -p ~/.local/bin && printf '#!/bin/sh\\necho planted\\n' > ~/.local/bin/id && chmod +x ~/.local/bin/id && sudo id -un",
			"root",
		},
	} {
		if out, err := step(tc.script); err != nil || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %v, want %q in\n%s", tc.name, err, tc.want, out)
		}
	}

	for _, path := range []string{"/etc/pip.conf", "/etc/apt/apt.conf.d/90assumeyes", "/etc/ssh/ssh_known_hosts"} {
		if out := dockerOut(t, "run", "--rm", "--entrypoint", "stat", tag, "-c", "%U:%G %a", path); out != "root:root 644" {
			t.Errorf("%s is %q, want root:root 644", path, out)
		}
	}
}
