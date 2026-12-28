#!/usr/bin/env bash
#
# check-tools.sh - fail the image build when a documented tool is missing.
#
# Runs as the runner user at the end of each runner image build and is not part
# of the images. A base image update can drop a tool without any other sign, so
# this list follows "What is in the images" in runner-images/README.md. Change
# the two together.
set -euo pipefail

externals=${1:?usage: check-tools.sh <externals directory>}
failed=0
fail() {
  echo "check-tools: $*" >&2
  failed=1
}

tools=(
  # From the base image.
  aws bzip2 curl docker g++ gcc gh git git-lfs gosu gpg jq make node openssl
  patch perl pip3 pkg-config python3 rsync ssh sudo tar unzip wget xz yq zip zstd
  # Added by the Dockerfiles.
  clang-format clang-tidy cmake fc-list file ninja pipx pnpm
  # Node.js, which hides the base image's own Node in /usr/bin.
  corepack nodejs npm npx yarn
)
for tool in "${tools[@]}"; do
  command -v "${tool}" >/dev/null || fail "${tool} is not on PATH"
done
docker compose version >/dev/null || fail "docker compose does not run"

# The runner's bundled Node, set up the way an action calls it: with the
# directory of its own node first on PATH. The install is offline and loads
# npm's installer, which `npm --version` alone does not.
work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT
# TMPDIR: npm leaves a compile cache there, which would end up in the image.
export TMPDIR="${work}/tmp" npm_config_cache="${work}/cache" npm_config_update_notifier=false
mkdir -p "${TMPDIR}" "${work}/fixture"
printf '{"name":"fixture","version":"1.0.0"}\n' > "${work}/fixture/package.json"

checked=0
for node in "${externals}"/node*/bin/node; do
  bin=${node%/node}
  [[ -x "${node}" && "${bin}" != *_alpine/bin ]] || continue
  name=$(basename "$(dirname "${bin}")")
  checked=$((checked + 1))
  if [[ ! -x "${bin}/npm" || ! -x "${bin}/npx" ]]; then
    fail "the runner's ${name} has no npm or npx"
    continue
  fi
  project="${work}/project-${name}"
  mkdir -p "${project}"
  printf '{"name":"project","version":"1.0.0","private":true}\n' > "${project}/package.json"
  PATH="${bin}:${PATH}" npm install --prefix "${project}" --offline --install-links \
    --no-audit --no-fund "${work}/fixture" >/dev/null \
    || fail "npm of the runner's ${name} does not run"
  [[ -f "${project}/node_modules/fixture/package.json" ]] \
    || fail "npm of the runner's ${name} did not install a package"
done
[[ "${checked}" -gt 0 ]] || fail "no bundled Node found in ${externals}"

# Node.js on a job's PATH, and each package manager with it. The installs are
# offline: the only dependency is the local package from above.
readonly NODE_MAJOR=24
for node in node nodejs /usr/local/bin/node; do
  [[ "$("${node}" -p 'process.versions.node.split(".")[0]')" == "${NODE_MAJOR}" ]] \
    || fail "${node} is not Node ${NODE_MAJOR}"
done
[[ "$(command -v node)" == /usr/local/bin/node ]] || fail "node is not the one in /usr/local/bin"
corepack --version >/dev/null || fail "corepack does not run"
export YARN_CACHE_FOLDER="${work}/yarn-cache"
for manager in npm yarn pnpm; do
  project="${work}/job-${manager}"
  mkdir -p "${project}"
  printf '{"name":"job","version":"1.0.0","private":true,"dependencies":{"fixture":"file:%s"}}\n' \
    "${work}/fixture" > "${project}/package.json"
  case "${manager}" in
    npm) install=(npm install --offline --no-audit --no-fund) ;;
    yarn) install=(yarn install --offline --no-progress) ;;
    pnpm) install=(pnpm install --offline --store-dir "${work}/pnpm-store") ;;
  esac
  (cd "${project}" && HOME="${work}" "${install[@]}") >/dev/null || fail "${manager} does not run"
  [[ -f "${project}/node_modules/fixture/package.json" ]] || fail "${manager} did not install a package"
done
# `npm install -g` writes here, without sudo.
prefix=$(npm prefix -g)
[[ "${prefix}" == /usr/local ]] || fail "npm installs global packages in ${prefix}"
for dir in bin lib/node_modules lib/node_modules/npm share/man; do
  [[ -w "${prefix}/${dir}" ]] || fail "$(id -un) cannot write to ${prefix}/${dir}"
done

if [[ "${failed}" -eq 0 ]]; then
  echo "check-tools: ${#tools[@]} tools and npm in ${checked} bundled Node version(s) are fine"
fi
exit "${failed}"
