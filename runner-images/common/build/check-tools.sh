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
