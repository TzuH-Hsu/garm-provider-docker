# Releasing

This is how a maintainer cuts a release. It follows what
[`.github/workflows/release.yml`](.github/workflows/release.yml) and
[`.github/workflows/images.yml`](.github/workflows/images.yml) do, so read
those when the two disagree and fix this file.

A release has three parts, all from the same tag:

- the provider binaries for `linux/amd64` and `linux/arm64`, with
  `SHA256SUMS` and a signed build provenance attestation, on the GitHub
  release;
- the container images `ghcr.io/tzuh-hsu/garm-runner-noble`,
  `ghcr.io/tzuh-hsu/garm-runner-resolute` and
  `ghcr.io/tzuh-hsu/garm-provider-docker`, each tagged `:<tag>`;
- `:latest` on those three images, moved only when the release is published.

## Versions

Tags are `vMAJOR.MINOR.PATCH`, following [Semantic Versioning](https://semver.org/).
The largest change in the release decides the number:

| Release | Contains |
|---|---|
| Patch | Fixes only |
| Minor | Features and behaviour changes. Before `v1.0.0`, also anything breaking, including a fix that rejects input accepted before |
| Major | Breaking changes from `v1.0.0` on. Only the maintainer decides on a major release, including `v1.0.0` itself |

Replacing the binary and re-pinning the runner images is the normal upgrade, not
a breaking change.

Security fixes are not backported. They go into the next release, so a user may
have to take a minor release to get one.

### Release candidates

A tag with a hyphen, such as `v0.3.0-rc.1`, builds the same set of files and
images as a full release. Use one when the release files need a test before the
full release. Check its draft as in [Publish](#publish), and publish it as a
pre-release before you run the
[end-to-end test with a real GARM (live gate)](docs/live-gate.md) on it, so that
anyone can download the files a result refers to.

The full release is built again from its own tag. A result on the candidate
proves the commit and the candidate's files, not the final files.

Publishing a candidate as a pre-release does not move `:latest`. Do not turn it
into a full release by clearing its pre-release flag: that would move `:latest`
to the candidate's images. Tag the same commit as `vX.Y.Z` instead.

### Deprecation

Before a config key, an `extra_specs` field or an accepted value is removed or
rejected, at least one minor release accepts it, logs a warning and lists it
under `Deprecated` in the changelog. A value that never worked, or that fails
later anyway, may be rejected in the next minor release without this step. A
security fix may skip it too; its release page then says so at the top.

### Towards v1.0.0

There is no date. `v1.0.0` needs all of these:

- The live gate has passed with GARM's provider interface `v0.1.1`.
- Two minor releases in a row had no breaking change to the config or
  `extra_specs`.
- Every feature labelled experimental is either stable or named as not covered
  by the compatibility promise.

## Before the tag

1. **Changelog.** Open a `docs:` pull request that moves the entries under
   `[Unreleased]` in [`CHANGELOG.md`](CHANGELOG.md) to a new
   `## [X.Y.Z] - YYYY-MM-DD` section, and adds the compare link at the bottom
   (`[X.Y.Z]: .../compare/vPREV...vX.Y.Z`, with `[Unreleased]` now comparing
   from `vX.Y.Z`). Call out breaking changes, config keys that changed, and
   anything an operator must do when upgrading.
2. **Security advisory.** For each vulnerability the release fixes, draft a
   [security advisory](https://github.com/TzuH-Hsu/garm-provider-docker/security/advisories)
   with the affected and fixed versions, and keep it private until the release
   is out. Until then, public text such as the pull request and the changelog
   describes the change without the vulnerability.
3. **CI on `main`.** The commit you will tag must have passed the
   `build, vet, fmt, unit tests, shellcheck` check and the `govulncheck`
   check. A repository ruleset requires both for any `v*` tag, so a tag on a
   commit without them is refused.
4. **Live gate.** For a change that touches the runner lifecycle, the runner
   images or GARM compatibility, run the [live gate](docs/live-gate.md) on the
   commit you will tag: with a published
   [release candidate](#release-candidates) of that commit, or with a binary
   built from it (see
   [Release mode with a locally built binary](docs/live-gate.md#release-mode-with-a-locally-built-binary)
   or source mode). Record the result as described in
   [Recording a result](docs/live-gate.md#recording-a-result). A result from a
   local build proves that commit, not the release assets, which do not
   exist yet.
5. **Dry runs (optional).** Both workflows have a `workflow_dispatch` dry run
   that builds everything and publishes nothing:

   ```sh
   gh workflow run release.yml --ref main
   gh workflow run images.yml --ref main
   ```

   A dry run aimed at a tag (`--ref vX.Y.Z`) is still a dry run: publishing
   needs a pushed tag. A dry run may use any branch; it only prints a notice
   when the commit is not on `main`.

## Tag

Tag the reviewed commit on `main` and push the tag:

```sh
git switch main
git pull --ff-only
git tag -a vX.Y.Z -m "vX.Y.Z"
git push origin vX.Y.Z
```

Tags are protected: once pushed, a `v*` tag cannot be moved or deleted. If a
release turns out to be broken, fix it in a new patch release.

The push starts both workflows. Each first runs
[`scripts/check-tag-on-main.sh`](scripts/check-tag-on-main.sh) and stops
before it builds or publishes anything if the tagged commit is not on `main`.
This applies to pre-release tags too. Because the tag cannot be deleted, that
version number is then used up: tag a commit on `main` with the next one.

- **Release** builds static binaries (`CGO_ENABLED=0`, `-trimpath`) with the
  Go release that the `toolchain` line in `go.mod` names, and stamps the tag
  into them as the version. The `publish` job writes `SHA256SUMS`, signs one
  SLSA build provenance attestation over those hashes, attaches it as
  `garm-provider-docker_vX.Y.Z.sigstore.json`, and creates a **draft** GitHub
  release with generated notes. A tag with a hyphen makes a draft
  pre-release.
- **Container Images** builds the three images for `linux/amd64` and
  `linux/arm64`, with BuildKit provenance and an SBOM, and pushes each by
  digest. Only when every build has succeeded does `publish-tag` tag all
  three as `:vX.Y.Z`, so a failed build never leaves the images on different
  versions. `:latest` does not move yet.

## Publish

1. Open the draft release. Check that it has both binaries, `SHA256SUMS` and
   the `.sigstore.json` bundle. Do not replace a file after publishing; a broken
   one means a new patch release or a new release candidate.
2. Write the top of the release page by hand, above the generated notes:

   - one sentence on what the release is for; a patch release or a release
     candidate may stop there;
   - **Before you upgrade**, if there is anything to do or check;
   - three to six highlights for a minor release, each saying what a user gains;
   - each security fix, with its severity and who is affected. Its advisory link
     is added in step 5;
   - a link to the version's section of `CHANGELOG.md` at the tag, which is the
     full record. If the release fixes a vulnerability, link the section on
     `main` instead, because step 5 adds the security entry after the tag.

   Use absolute URLs, because relative links do not resolve there. Check that the
   generated list starts at the previous full release, not at a release
   candidate. If it does not, choose that release as the previous tag in the
   draft and generate the notes again before you write the top. Fold the list in
   a `<details>` block.
3. Check that the images exist:

   ```sh
   for image in garm-runner-noble garm-runner-resolute garm-provider-docker; do
     docker buildx imagetools inspect "ghcr.io/tzuh-hsu/${image}:vX.Y.Z"
   done
   ```

4. Publish the draft. For a full release this fires the `release: released`
   event, and `promote-latest` in images.yml moves `:latest` on all three
   images to `:vX.Y.Z`. It first checks that every `:vX.Y.Z` exists and moves
   none of them if one is missing. Publishing a pre-release does not move
   `:latest`.
5. If the release fixes a vulnerability, publish its advisory right after the
   release. Link it from the release page, and open a pull request that adds an
   entry with the link under `Security` in that version's changelog section.

The draft has to be published by a person: a release created by the
workflow's own token does not start other workflows, so `promote-latest`
only runs from that manual step.

## After publishing

Check the release the way a user would, as described in
[Install](docs/install.md):

```sh
VERSION=vX.Y.Z
gh release download "$VERSION" --repo TzuH-Hsu/garm-provider-docker \
  --pattern "garm-provider-docker_${VERSION}_linux_amd64" --pattern SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
gh attestation verify "garm-provider-docker_${VERSION}_linux_amd64" \
  --repo TzuH-Hsu/garm-provider-docker \
  --signer-workflow TzuH-Hsu/garm-provider-docker/.github/workflows/release.yml \
  --source-ref "refs/tags/${VERSION}"
docker buildx imagetools inspect ghcr.io/tzuh-hsu/garm-runner-noble:latest \
  --format '{{.Manifest.Digest}}'
```

The `:latest` digest should equal the `:vX.Y.Z` digest. If the change needs
it, run the live gate again in release mode against the published assets and
record it.

Then open the next cycle: new entries go under `[Unreleased]` in the
changelog.
