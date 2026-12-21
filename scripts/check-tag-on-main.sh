#!/usr/bin/env bash
#
# scripts/check-tag-on-main.sh - refuse to release a commit that is not on main.
#
# usage: check-tag-on-main.sh require|report <commit>
#
# The release and image workflows run this before they build anything. Releases
# are cut from main (RELEASING.md), and the tag ruleset only asks for passing
# checks, which an unmerged commit can have too. This catches a tag pushed on
# the wrong commit. It cannot stop someone who can push a tag on a commit that
# also changes the workflows or this script.
#
# `report` is for dry runs, which may run from any branch: a commit that is
# not on main is printed as a notice and passes.
#
# It reads the repository in the current directory and needs full history and
# origin/main, which actions/checkout provides with `fetch-depth: 0`.
#
# Exit status: 0 on main (or `report`), 1 not on main, 2 cannot tell. A dry run
# fails on 2 as well, so it shows a broken checkout before a real tag does.

set -euo pipefail

readonly MAIN_REF="refs/remotes/origin/main"

cannot_tell() {
  echo "::error::check-tag-on-main.sh: $1"
  exit 2
}

# A git hook sets GIT_DIR and related variables, which would point the commands
# below at another repository than the current directory's.
# shellcheck disable=SC2046 # one variable name per word
unset $(git rev-parse --local-env-vars)

mode="${1:-}"
rev="${2:-}"
if [[ "${mode}" != "require" && "${mode}" != "report" ]] || [ -z "${rev}" ]; then
  cannot_tell "usage: check-tag-on-main.sh require|report <commit>"
fi

shallow="$(git rev-parse --is-shallow-repository)" ||
  cannot_tell "the current directory is not a git repository"
# With truncated history an ancestor can look unrelated.
if [ "${shallow}" != "false" ]; then
  cannot_tell "this is a shallow clone; full history is needed"
fi

main="$(git rev-parse --verify --quiet "${MAIN_REF}^{commit}")" ||
  cannot_tell "origin/main is not in this clone"
commit="$(git rev-parse --verify --quiet "${rev}^{commit}")" ||
  cannot_tell "'${rev}' is not a commit in this clone"

rc=0
git merge-base --is-ancestor "${commit}" "${main}" || rc=$?
case "${rc}" in
  0)
    echo "check-tag-on-main.sh: ${commit} is on main (${main})"
    ;;
  1)
    if [ "${mode}" = "report" ]; then
      echo "::notice::${commit} is not on main; a tag on it would be refused"
      exit 0
    fi
    echo "::error::${commit} is not on main; nothing was built or published. Tag a commit on main with the next version number."
    exit 1
    ;;
  *)
    cannot_tell "git merge-base failed (exit ${rc})"
    ;;
esac
