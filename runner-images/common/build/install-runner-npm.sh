#!/usr/bin/env bash
#
# install-runner-npm.sh - put npm and npx back into the runner's bundled Node.
#
# Runs while the runner images are built and is not part of them. The
# actions/runner release bundles npm with its Node, and actions such as
# pnpm/action-setup call the npm next to the Node that runs them. The
# myoung34/github-runner base deletes it (runner-images/README.md).
#
# NPM_INTEGRITY is the npm registry's hash of the tarball, in the registry's
# own format. A mismatch fails the build.
set -euo pipefail

: "${NPM_VERSION:?}" "${NPM_INTEGRITY:?}"
externals=${1:?usage: install-runner-npm.sh <externals directory>}

tarball=$(mktemp)
trap 'rm -f "${tarball}"' EXIT
curl -fsSL -o "${tarball}" "https://registry.npmjs.org/npm/-/npm-${NPM_VERSION}.tgz"
integrity="sha512-$(openssl dgst -sha512 -binary "${tarball}" | base64 -w0)"
if [[ "${integrity}" != "${NPM_INTEGRITY}" ]]; then
  echo "npm ${NPM_VERSION}: expected ${NPM_INTEGRITY}, got ${integrity}" >&2
  exit 1
fi

installed=0
for node in "${externals}"/node*/bin/node; do
  prefix=${node%/bin/node}
  # The Alpine builds never carried npm: they only run actions in containers.
  [[ -x "${node}" && "${prefix}" != *_alpine ]] || continue
  npm_dir="${prefix}/lib/node_modules/npm"
  rm -rf "${npm_dir}"
  mkdir -p "${npm_dir}"
  tar -xzf "${tarball}" -C "${npm_dir}" --strip-components=1 --no-same-owner
  ln -sfn ../lib/node_modules/npm/bin/npm-cli.js "${prefix}/bin/npm"
  ln -sfn ../lib/node_modules/npm/bin/npx-cli.js "${prefix}/bin/npx"
  chmod 0755 "${npm_dir}/bin/npm-cli.js" "${npm_dir}/bin/npx-cli.js"
  chown -R --no-dereference --reference="${node}" "${npm_dir}" "${prefix}/bin/npm" "${prefix}/bin/npx"
  installed=$((installed + 1))
done
if [[ "${installed}" -eq 0 ]]; then
  echo "no bundled Node found in ${externals}" >&2
  exit 1
fi
