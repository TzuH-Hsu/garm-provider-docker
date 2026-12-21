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
Before `v1.0.0`, a minor release may include breaking changes. A tag with a
hyphen, such as `v0.3.0-rc.1`, becomes a pre-release: it builds and publishes
everything except `:latest`, so it rehearses the whole path.

## Before the tag

1. **Changelog.** Open a `docs:` pull request that moves the entries under
   `[Unreleased]` in [`CHANGELOG.md`](CHANGELOG.md) to a new
   `## [X.Y.Z] - YYYY-MM-DD` section, and adds the compare link at the bottom
   (`[X.Y.Z]: .../compare/vPREV...vX.Y.Z`, with `[Unreleased]` now comparing
   from `vX.Y.Z`). Call out breaking changes, config keys that changed, and
   anything an operator must do when upgrading.
2. **CI on `main`.** The commit you will tag must have passed the
   `build, vet, fmt, unit tests, shellcheck` check and the `govulncheck`
   check. A repository ruleset requires both for any `v*` tag, so a tag on a
   commit without them is refused.
3. **Live gate.** For a change that touches the runner lifecycle, the runner
   images or GARM compatibility, run the [live gate](docs/live-gate.md) on the
   commit you will tag, with a binary built from it (see
   [Release mode with a locally built binary](docs/live-gate.md#release-mode-with-a-locally-built-binary)
   or source mode). Record the result as described in
   [Recording a result](docs/live-gate.md#recording-a-result). A result from a
   local build proves that commit, not the release assets, which do not
   exist yet.
4. **Dry runs (optional).** Both workflows have a `workflow_dispatch` dry run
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
   the `.sigstore.json` bundle.
2. Check the generated notes. They list the pull requests merged since the
   previous tag and link the full diff, and that is enough: the release's
   narrative record, including upgrade and downgrade notes, is its section of
   [`CHANGELOG.md`](CHANGELOG.md). If readers of the release page need those
   notes in front of them, paste the section, and write its links as absolute
   URLs on the tag, because relative links do not resolve there.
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
