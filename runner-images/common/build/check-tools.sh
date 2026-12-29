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
  clang clang++ clang-format clang-tidy cmake fc-list file ninja pipx pnpm python
  # Node.js, which hides the base image's own Node in /usr/bin.
  corepack nodejs npm npx yarn
  # The common tools layer.
  7z aclocal aria2c autoconf automake bc bison brotli certutil dbus-run-session dig
  fakeroot flex ftp getfacl ifconfig ip less libtoolize lsof lz4 m4 makeinfo nc
  netstat nslookup parallel patchelf pigz ping rpm rpmbuild shellcheck sqlite3 ss
  sshpass swig telnet time tree upx xauth xvfb-run xxd yamllint zsync
  # The development packages and database clients layer.
  mysql mysqldump pg_config pg_dump psql python3-config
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

# The settings copied from GitHub's Ubuntu images. A job gets its PATH from the
# entrypoint, so take it from there, with a home directory of our own.
export HOME="${work}/home"
mkdir -p "${HOME}"
job_path=$(bash -c 'source /entrypoint.sh && job_path "${HOME}"')

# pip installs without a virtual environment, and the command it installs is
# found by name, but not by root. The wheel is made here, so this is offline.
python3 - "${work}" <<'PY'
import sys, zipfile
info = "garm_probe-1.0.dist-info"
with zipfile.ZipFile(f"{sys.argv[1]}/garm_probe-1.0-py3-none-any.whl", "w") as wheel:
    wheel.writestr("garm_probe.py", "def main():\n    print('garm-probe runs')\n")
    wheel.writestr(f"{info}/METADATA", "Metadata-Version: 2.1\nName: garm-probe\nVersion: 1.0\n")
    wheel.writestr(f"{info}/WHEEL", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n")
    wheel.writestr(f"{info}/entry_points.txt", "[console_scripts]\ngarm-probe = garm_probe:main\n")
    wheel.writestr(f"{info}/RECORD", "")
PY
pip3 install --quiet --no-index --no-warn-script-location "${work}"/*.whl \
  || fail "pip3 install does not work outside a virtual environment"
[[ "$(PATH="${job_path}" bash -c garm-probe)" == "garm-probe runs" ]] \
  || fail "a command that pip installed is not on a job's PATH (${job_path})"
if PATH="${job_path}" sudo sh -c 'command -v garm-probe' >/dev/null; then
  fail "sudo looks for commands in the runner's home"
fi

[[ "$(python -c 'import sys; print(sys.version_info.major)')" == 3 ]] || fail "python is not Python 3"
[[ "$(apt-config dump APT::Get::Assume-Yes)" == 'APT::Get::Assume-Yes "true";' ]] \
  || fail "apt asks before it installs a package"

printf 'int main() { return 0; }\n' > "${work}/probe.cc"
if ! clang -x c -o "${work}/probe-c" "${work}/probe.cc" || ! "${work}/probe-c"; then
  fail "clang does not compile a program"
fi
printf '#include <iostream>\nint main() { std::cout << "ok"; }\n' > "${work}/probe.cc"
if ! clang++ -o "${work}/probe-cc" "${work}/probe.cc" || [[ "$("${work}/probe-cc")" != ok ]]; then
  fail "clang++ does not compile a program"
fi

# The fingerprints that GitHub documents, written down a second time here so that
# a wrong key in common/etc/ssh_known_hosts fails the build:
# https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/githubs-ssh-key-fingerprints
github_keys=(
  SHA256:+DiY3wvvV6TuJJhbpZisF/zLDA0zPMSvHdkr4UvCOqU # Ed25519
  SHA256:p2QAMXNIC1TJYWeIOttrVc98/R1BUFWu3/LiyKgUfQM # ECDSA
  SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s # RSA
)
found=$(ssh-keygen -lf /etc/ssh/ssh_known_hosts | awk '$3 == "github.com" { print $2 }' | sort)
[[ "${found}" == "$(printf '%s\n' "${github_keys[@]}" | sort)" ]] \
  || fail "/etc/ssh/ssh_known_hosts does not hold exactly GitHub's documented keys: ${found:-none}"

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


# Development packages: header and linker flags, one library at a time.
libraries=(
  "bzlib.h -lbz2" "curl/curl.h -lcurl" "expat.h -lexpat" "ffi.h -lffi" "gdbm.h -lgdbm"
  "gmp.h -lgmp" "libpq-fe.h -I$(pg_config --includedir) -lpq" "lzma.h -llzma"
  "mysql/mysql.h -lmysqlclient" "ncurses.h -lncurses" "openssl/ssl.h -lssl"
  "readline/readline.h -lreadline" "sqlite3.h -lsqlite3" "unicode/ucnv.h -licuuc"
  "uuid/uuid.h -luuid" "libxml/parser.h -I/usr/include/libxml2 -lxml2"
  "libxslt/xslt.h -I/usr/include/libxml2 -lxslt" "zlib.h -lz"
  "Python.h $(python3-config --includes)"
)
for library in "${libraries[@]}"; do
  read -r header flags <<<"${library}"
  # shellcheck disable=SC2086 # the flags are separate words
  printf '#include <stdio.h>\n#include <%s>\nint main(void) { return 0; }\n' "${header}" \
    | gcc -x c - -x none -Wl,--no-as-needed ${flags} -o "${work}/linked" >/dev/null 2>&1 \
    || fail "cannot build against ${header}"
done

# A virtual display for the runner user, and a session bus on it.
xvfb-run -a dbus-run-session -- xauth list >/dev/null || fail "xvfb-run does not run as $(id -un)"

# The images bring clients, not servers, and packages must not switch on a service.
for server in mysqld postgres; do
  ! command -v "${server}" >/dev/null || fail "${server} is installed"
done
units=$(find /etc/systemd/system /etc/rc?.d -type l \
  \( -name '*sysstat*' -o -name '*dbus*' -o -name '*mysql*' -o -name '*postgresql*' \))
[[ -z "${units}" ]] || fail "enabled by a package: ${units}"

if [[ "${failed}" -eq 0 ]]; then
  echo "check-tools: ${#tools[@]} tools and npm in ${checked} bundled Node version(s) are fine"
fi
exit "${failed}"
