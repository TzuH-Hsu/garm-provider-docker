# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183

# Node.js for jobs. Only files are copied out of this image, further down. It is
# the Docker Official Image, whose build checks the release signatures of Node.js
# and Yarn, and the index digest pins those files for every architecture.
# Renovate updates the tag and the digest together, in both runner Dockerfiles
# (.github/renovate.json5). A new major is a decision of its own.
FROM node:24.24.0-trixie-slim@sha256:fc3d17e5f2086c620cceb5410af6a7b1e44e6e3079865fbd991101784c896fe6 AS node

# Runner image, Ubuntu 26.04 Resolute base.
#
# For repositories that need the 26.04 toolchain (GCC 15 as the default
# compiler, LLVM 22). It is published alongside the Noble image, not instead of
# it (runner-images/README.md).
#
# The build context is runner-images/, so the entrypoint shared with the Noble
# image can be copied from runner-images/common/:
#   docker build -f runner-images/resolute/Dockerfile runner-images
#
# The digest pin is the manifest-list (index) digest, not a single-platform
# manifest, so the multi-platform build in images.yml resolves the right image
# per architecture:
#   docker buildx imagetools inspect myoung34/github-runner:ubuntu-resolute
FROM myoung34/github-runner:ubuntu-resolute@sha256:a1fed35c601f04ca3fea86608c69043ec9c8d221c08f12ea259ededc3a3cc381

# garm.docker/os-release is read by the provider at create time and keys the
# persistent toolcache and pnpm store volumes: contents built on one Ubuntu
# release must never be reused on another. Change it only together with the
# FROM line's Ubuntu release. garm.docker/dep-cache=1 tells the provider that the
# image prepares a dependency cache (ADR-008): the /opt/dep-cache mount point, the
# entrypoint step and the job-started pre-check below. An image without it gets
# no dependency cache volume.
LABEL org.opencontainers.image.source="https://github.com/TzuH-Hsu/garm-provider-docker" \
      org.opencontainers.image.description="GARM external Docker provider runner image (Ubuntu 26.04 Resolute base, ADR-002 JIT-aware entrypoint)" \
      org.opencontainers.image.licenses="Apache-2.0" \
      garm.docker/os-release="ubuntu-26.04" \
      garm.docker/dep-cache="1"

# LLVM release for clang, clang-format and clang-tidy. The unversioned packages point at
# LLVM 21, but the archive also ships 22, and repositories that format against
# 22 would see spurious diffs from 21. 22 is installed by its versioned names
# and made the unversioned default below.
ARG LLVM_VERSION=22

# Commonly needed apt packages (see runner-images/README.md), so jobs do not
# apt-get install anything themselves. The base already ships the usual CLI
# tooling; only the gaps are added:
#   - shared libraries for a headless Chrome / Chromium for Testing
#     (Puppeteer, Playwright, Lighthouse CI download one at job time);
#   - fontconfig and a minimal font set, so pages render text and emoji;
#   - `file`, which build scripts call and the base lacks;
#   - pipx, for Python command-line tools;
#   - python-is-python3, for scripts that call `python`;
#   - clang, clang-format and clang-tidy, registered under their unversioned
#     names with update-alternatives as GitHub-hosted images do. clang-tidy
#     depends on clang, so naming it here adds nothing;
#   - cmake and ninja-build, which GitHub-hosted images carry.
# Keep this list in step with runner-images/noble/Dockerfile. Every package
# must exist for both amd64 and arm64.
RUN set -eux; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      "clang-${LLVM_VERSION}" \
      "clang-format-${LLVM_VERSION}" \
      "clang-tidy-${LLVM_VERSION}" \
      cmake \
      file \
      fontconfig \
      fonts-liberation \
      fonts-noto-color-emoji \
      libasound2t64 \
      libatk-bridge2.0-0t64 \
      libatk1.0-0t64 \
      libatspi2.0-0t64 \
      libcairo2 \
      libcups2t64 \
      libdbus-1-3 \
      libgbm1 \
      libnspr4 \
      libnss3 \
      libpango-1.0-0 \
      libx11-6 \
      libxcb1 \
      libxcomposite1 \
      libxdamage1 \
      libxext6 \
      libxfixes3 \
      libxkbcommon0 \
      libxrandr2 \
      ninja-build \
      pipx \
      python-is-python3; \
    for tool in clang clang++ clang-format clang-tidy; do \
      update-alternatives --install "/usr/bin/${tool}" "${tool}" "/usr/bin/${tool}-${LLVM_VERSION}" 100; \
    done; \
    rm -rf /var/lib/apt/lists/*; \
    clang-format --version; \
    clang-tidy --version

# Small command-line tools that workflows written for GitHub-hosted runners use
# without installing them (see runner-images/README.md). Ubuntu packages only, in
# step with runner-images/noble/Dockerfile, for both amd64 and arm64. No
# package here is a server. Two choices are about background services:
#   - dbus-bin and dbus-daemon give the commands (dbus-run-session), without the
#     system bus service of the dbus package;
#   - parallel depends on sysstat, whose units are switched off again.
RUN set -eux; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      7zip \
      acl \
      aria2 \
      autoconf \
      automake \
      bc \
      bind9-dnsutils \
      bison \
      brotli \
      dbus-bin \
      dbus-daemon \
      fakeroot \
      flex \
      ftp \
      gnupg2 \
      iproute2 \
      iputils-ping \
      less \
      libnss3-tools \
      libtool \
      lsof \
      lz4 \
      m4 \
      net-tools \
      netcat-openbsd \
      parallel \
      patchelf \
      pigz \
      rpm \
      shellcheck \
      sqlite3 \
      sshpass \
      swig \
      telnet \
      texinfo \
      time \
      tree \
      upx-ucl \
      xauth \
      xvfb \
      xxd \
      yamllint \
      zsync; \
    rm -rf /var/lib/apt/lists/*; \
    find /etc/systemd/system /etc/rc?.d -name '*sysstat*' -type l -delete

# Headers and libraries that native Python, Node.js and Ruby extensions build
# against, and the PostgreSQL and MySQL command-line clients. No database server.
# A layer of its own, after the tools, so that a change here leaves theirs alone.
RUN set -eux; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      default-libmysqlclient-dev \
      default-mysql-client \
      libbz2-dev \
      libexpat1-dev \
      libffi-dev \
      libgdbm-dev \
      libgmp-dev \
      libicu-dev \
      liblzma-dev \
      libncurses-dev \
      libreadline-dev \
      libsqlite3-dev \
      libxml2-dev \
      libxslt1-dev \
      postgresql-client \
      python3-dev \
      uuid-dev; \
    rm -rf /var/lib/apt/lists/*

# Node.js with npm, npx and corepack, and Yarn 1, for jobs without a setup step.
# In /usr/local, as on GitHub-hosted runners, and not in the toolcache, where a
# repository's volume would hide it. It is found before the base image's own
# Node in /usr/bin. actions/setup-node still wins: it puts its Node first on PATH.
#
# The runner user owns the packages and the man pages next to them, so
# `npm install -g` can add and replace packages without sudo. Yarn is laid out as
# npm would install it, because npm refuses to overwrite a command that no
# package of its own provides.
RUN --mount=type=bind,from=node,target=/mnt/node \
    set -eux; \
    modules=/usr/local/lib/node_modules; \
    mkdir -p "${modules}/yarn" /usr/local/include /usr/local/share/man /usr/local/share/doc/node; \
    cp /mnt/node/usr/local/bin/node /usr/local/bin/node; \
    cp /mnt/node/usr/local/LICENSE /usr/local/share/doc/node/LICENSE; \
    cp -R /mnt/node/usr/local/include/node /usr/local/include/node; \
    cp -R /mnt/node/usr/local/lib/node_modules/. "${modules}/"; \
    cp -R /mnt/node/opt/yarn-v1.*/. "${modules}/yarn/"; \
    chown -R runner:runner "${modules}" /usr/local/share/man; \
    ln -s node /usr/local/bin/nodejs; \
    ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm; \
    ln -s ../lib/node_modules/npm/bin/npx-cli.js /usr/local/bin/npx; \
    ln -s ../lib/node_modules/corepack/dist/corepack.js /usr/local/bin/corepack; \
    ln -s ../lib/node_modules/yarn/bin/yarn.js /usr/local/bin/yarn; \
    ln -s ../lib/node_modules/yarn/bin/yarn.js /usr/local/bin/yarnpkg; \
    node --version

# pnpm. PNPM_VERSION's major must match the provider's [cache].pnpm_major
# (default "9"), because the pnpm store layout is tied to the major. Same pin as
# the Noble image. Installed lean: the registry tarball is extracted to
# /opt/pnpm. The wrapper always runs it with the Node installed above, also when
# a job sets up an older one that this pnpm does not support. It is linked as npm
# links a package, so that a job can replace it with `npm install -g pnpm`.
#
# PNPM_INTEGRITY is the registry's hash of that tarball, in the registry's own
# format. Change the two together, in both runner Dockerfiles
# (runner-images/README.md says how); a mismatch fails the build.
ARG PNPM_VERSION=9.15.9
ARG PNPM_INTEGRITY=sha512-aARhQYk8ZvrQHAeSMRKOmvuJ74fiaR1p5NQO7iKJiClf1GghgbrlW1hBjDolO95lpQXsfF+UA+zlzDzTfc8lMQ==
RUN set -eux; \
    arch="$(dpkg --print-architecture)"; \
    case "${arch}" in \
      amd64|arm64) : ;; \
      *) echo "unsupported architecture ${arch} for the pnpm install" >&2; exit 1 ;; \
    esac; \
    mkdir -p /opt/pnpm; \
    curl -fsSL -o /tmp/pnpm.tgz "https://registry.npmjs.org/pnpm/-/pnpm-${PNPM_VERSION}.tgz"; \
    integrity="sha512-$(openssl dgst -sha512 -binary /tmp/pnpm.tgz | base64 -w0)"; \
    if [ "${integrity}" != "${PNPM_INTEGRITY}" ]; then \
      echo "pnpm ${PNPM_VERSION}: expected ${PNPM_INTEGRITY}, got ${integrity}" >&2; exit 1; \
    fi; \
    tar -xzf /tmp/pnpm.tgz -C /opt/pnpm --strip-components=1; \
    rm /tmp/pnpm.tgz; \
    printf '#!/bin/sh\nexec /usr/local/bin/node /opt/pnpm/dist/pnpm.cjs "$@"\n' > /opt/pnpm/bin/pnpm; \
    chmod 0755 /opt/pnpm/bin/pnpm; \
    ln -s /opt/pnpm /usr/local/lib/node_modules/pnpm; \
    ln -s ../lib/node_modules/pnpm/bin/pnpm /usr/local/bin/pnpm; \
    pnpm --version

# The actions/runner release bundles npm with its own Node, and actions such as
# pnpm/action-setup call it. The base deletes npm, npx and corepack there, so
# put npm and npx back: the version that Node release ships. NPM_INTEGRITY is
# the registry's hash, as for pnpm above; change the two together, in both
# runner Dockerfiles. The script is mounted, not copied into the image.
ARG NPM_VERSION=11.21.3
ARG NPM_INTEGRITY=sha512-5Cf+jE+XctbhH/zjOOqXC+ity7eec/Tkk4Ql38tf6w+1htp2wYPHmE4c1R1Es3DY227Ac14+SLrlYJwkBicbTg==
RUN --mount=type=bind,source=common/build,target=/mnt/build \
    NPM_VERSION="${NPM_VERSION}" NPM_INTEGRITY="${NPM_INTEGRITY}" \
    /mnt/build/install-runner-npm.sh /actions-runner/externals

# Create the pnpm store mount point owned by the runner user (uid/gid 1001).
# Docker copies an image directory's ownership onto an empty volume only when
# the path already exists in the image; otherwise the volume mounts root-owned
# and `pnpm install` fails with EACCES. The entrypoint also chowns a custom
# [cache].pnpm_store_path.
RUN mkdir -p /opt/pnpm-store && chown 1001:1001 /opt/pnpm-store

# The dependency cache mount point (ADR-008), owned by the runner user for the
# same reason. It stays empty, so a wiped volume's copy-up copies nothing.
RUN mkdir -p /opt/dep-cache && chown 1001:1001 /opt/dep-cache

# Let the runner user install tools into /usr/local/bin and /usr/local/lib
# without sudo, as CI scripts written for GitHub-hosted runners expect. Only
# the two directories change owner, not their contents.
RUN chown runner:runner /usr/local/bin /usr/local/lib

# Register the Git LFS filters system-wide, as GitHub-hosted images do. The base
# ships git-lfs but leaves the filters unregistered, so a plain `git lfs pull`
# would skip the checkout and leave pointer files. --skip-repo keeps it from
# touching the build's working directory.
RUN git lfs install --system --skip-repo

# Settings of GitHub's Ubuntu images that common workflows rely on
# (runner-images/README.md): pip may install outside a virtual environment, apt
# does not ask, and SSH knows GitHub's host keys. The directories that
# GitHub-hosted runners add to PATH are in the entrypoint, not in an ENV line:
# they are in the runner's home, and root must not look for commands there.
COPY --chmod=0644 common/etc/pip.conf /etc/pip.conf
COPY --chmod=0644 common/etc/apt-assume-yes.conf /etc/apt/apt.conf.d/90assumeyes
COPY --chmod=0644 common/etc/ssh_known_hosts /etc/ssh/ssh_known_hosts

# Bypass the base image's config.sh-based entrypoint. The shared entrypoint
# (runner-images/common/entrypoint.sh) never fetches JIT config itself; it
# waits for provider-delivered credential files (and Docker readiness in DinD
# modes) before execing the runner.
COPY --chmod=0755 common/entrypoint.sh /entrypoint.sh

# Job-started hook (ADR-002): the runner runs ACTIONS_RUNNER_HOOK_JOB_STARTED
# before the first step of every job. The dispatcher runs each check in
# job-started.d, and the shipped check fails a job whose pnpm store holds a
# 0-byte pnpm binary instead of letting it pass green without running
# anything. Root-owned and not writable by the runner user, so a job cannot
# replace a hook. The path must end in .sh. A value set in the container's
# environment replaces this one. The provider sets GARM_JOB_HOOKS (fail, warn or
# off) from its job_hooks setting (runner-images/README.md).
COPY --chmod=0755 common/hooks/job-started.sh /opt/garm/hooks/job-started.sh
COPY --chmod=0755 common/hooks/job-started.d/ /opt/garm/hooks/job-started.d/
# The DinD image cache's trust attestation (ADR-006), run by the dispatcher on a
# runner whose sidecar uses a cached slot. It writes /var/tmp/garm-slot-trust.
COPY --chmod=0755 common/hooks/slot-trust.sh /opt/garm/hooks/slot-trust.sh
# The dependency cache trust gate and pre-check (ADR-008), run by the dispatcher on a
# runner with a dependency cache volume. The only hook allowed to write $GITHUB_ENV.
COPY --chmod=0755 common/hooks/dep-cache.sh /opt/garm/hooks/dep-cache.sh
ENV ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/garm/hooks/job-started.sh

# Fail the build if a documented tool is missing, as the runner user, because a
# base image update can drop one without any other sign. The X server it starts
# leaves files in /tmp, which must not end up in the image.
RUN --mount=type=bind,source=common/build,target=/mnt/build \
    --mount=type=tmpfs,target=/tmp \
    gosu runner /mnt/build/check-tools.sh /actions-runner/externals

ENTRYPOINT ["/entrypoint.sh"]
# CMD is documentation only: the entrypoint always execs ./run.sh.
CMD ["./run.sh"]
