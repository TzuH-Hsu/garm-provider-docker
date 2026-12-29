#!/usr/bin/env bash
#
# scripts/check-runner-version.sh - warn before GitHub retires the runner
# version in the runner images.
#
# GitHub stops sending jobs to a runner that is not updated within 63 days of a
# newer version becoming available:
# https://docs.github.com/en/actions/reference/runners/self-hosted-runners#runner-software-updates-on-self-hosted-runners
# The documentation makes no exception for ephemeral or just-in-time runners.
# The image is the unit of update here: the entrypoint registers with
# --disableupdate, and an update inside a container would end with its one job.
#
# The version comes from the base image that each runner Dockerfile pins, whose
# build history records its GH_RUNNER_VERSION argument. An image built on that
# base keeps this history, so the published runner images can be checked the
# same way. Only registry metadata is read; no image is pulled.
#
# The deadline printed here is an estimate on the safe side: the release date
# of the first newer version plus 63 days. GitHub counts from when it offers
# that version to runners, which has been up to 17 days later. Its own date
# needs admin access to a repository, which a workflow token cannot have:
#   gh api repos/OWNER/REPO/actions/runners/deprecations/VERSION
# GitHub can also retire a version at once for a critical security fix. This
# script cannot see that; it only prints a notice for every newer version.
#
# Usage:
#   check-runner-version.sh [image...]
#
#   image  Check these images instead of the pinned bases. CI also runs the
#          script with the published :latest runner images.
#
# Needs docker buildx, jq, and gh with a token.
#
# Exit status: 0 no deadline is near, 1 update the images now, 2 a version or
# the release list could not be read.

set -euo pipefail

readonly SUPPORT_DAYS=63
# Dependabot proposes a new base once a month, so a pull request exists at most
# 31 days after a runner release. Failing with 28 days left, 35 days after the
# release, means that pull request is missing or still open. For a published
# image it means that no release followed, and leaves 28 days to make one and for
# users to pin it.
readonly WARN_DAYS=28

die() {
  echo "check-runner-version.sh: $*" >&2
  exit 2
}

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${repo_root}"

images=("$@")
if [ "${#images[@]}" -eq 0 ]; then
  for dockerfile in runner-images/*/Dockerfile; do
    image="$(sed -n -E 's/^FROM (myoung34\/github-runner:[^ @]+@sha256:[0-9a-f]{64})$/\1/p' "${dockerfile}")"
    if [ -z "${image}" ] || [ "$(wc -l <<<"${image}")" -ne 1 ]; then
      die "expected exactly one digest-pinned 'FROM myoung34/github-runner' line in ${dockerfile} (got '${image}')"
    fi
    images+=("${image}")
  done
fi

releases="$(gh api 'repos/actions/runner/releases?per_page=100')" \
  || die "could not list the actions/runner releases"

status=0
for image in "${images[@]}"; do
  config="$(docker buildx imagetools inspect "${image}" --format '{{json .Image}}')" \
    || die "could not read ${image}"
  # Every platform has its own history; all must name the same version.
  version="$(jq -r '
    [.. | .history? // empty | .[].created_by // empty
     | capture("^ARG GH_RUNNER_VERSION=(?<v>[0-9]+\\.[0-9]+\\.[0-9]+)$").v]
    | unique | join(" ")' <<<"${config}")" \
    || die "could not parse the build history of ${image}"
  [[ "${version}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] \
    || die "expected one GH_RUNNER_VERSION in the build history of ${image} (got '${version}')"

  # Prints: latest version, first newer version, its deadline, days left. The
  # last three are "-" when the image has the latest version.
  result="$(jq -r --arg version "${version}" --argjson support "${SUPPORT_DAYS}" '
    def parts: ltrimstr("v") | split(".") | map(tonumber);
    [.[] | select((.draft or .prerelease) | not)
     | {name: (.tag_name | ltrimstr("v")), parts: (.tag_name | parts), at: (.published_at | fromdate)}]
    | if length == 0 then error("no releases") else . end
    | max_by(.parts).name as $latest
    | [.[] | select(.parts > ($version | parts))]
    | if length == 0 then [$latest, "-", "-", "-"]
      else min_by(.at) | (.at + $support * 86400) as $deadline
        | [$latest, .name, ($deadline | todate | .[:10]), (($deadline - now) / 86400 | floor)]
      end
    | join(" ")' <<<"${releases}")" \
    || die "could not parse the actions/runner releases"
  read -r latest newer deadline days <<<"${result}"

  if [ "${newer}" = "-" ]; then
    echo "${image}: actions/runner ${version} is the latest release"
    continue
  fi
  message="${image}: actions/runner ${version} is behind ${latest}. GitHub may stop sending it jobs from ${deadline} (${days} days left), ${SUPPORT_DAYS} days after the release of ${newer}."
  if [ "${days}" -lt "${WARN_DAYS}" ]; then
    echo "::error title=Outdated runner image::${message} Update the base image if it is still old, then release (CONTRIBUTING.md, Updating the runner)."
    status=1
  else
    echo "::notice title=Newer runner available::${message}"
  fi
done
exit "${status}"
