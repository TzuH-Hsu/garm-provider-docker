# Releasing

[Release Please](https://github.com/googleapis/release-please) proposes each
release as a pull request. A maintainer decides twice: by merging that pull
request, and by publishing the draft release that follows.

1. Pull requests are merged into `main`. After each one, Release Please updates
   the release pull request with the next version and the changelog.
2. The maintainer merges the release pull request.
3. Once CI has passed on `main`, the commit is tagged, a draft release is
   created, and the binaries and images are built.
4. The maintainer tests the files of the draft, completes the text and
   publishes it.

The workflows are
[`release-please.yml`](.github/workflows/release-please.yml),
[`release.yml`](.github/workflows/release.yml) and
[`images.yml`](.github/workflows/images.yml). If they and this file disagree, the
workflows are right; fix this file.

A release has three parts, all from the same tag:

- the provider binaries for `linux/amd64` and `linux/arm64`, with
  `SHA256SUMS` and a signed build provenance attestation, on the GitHub
  release;
- the container images `ghcr.io/tzuh-hsu/garm-runner-noble`,
  `ghcr.io/tzuh-hsu/garm-runner-resolute` and
  `ghcr.io/tzuh-hsu/garm-provider-docker`, each tagged `:<tag>` and with a
  signed build provenance attestation;
- `:latest` on those three images, moved only when the release is published.

## Versions

Tags are `vMAJOR.MINOR.PATCH`, following [Semantic Versioning](https://semver.org/).
The largest change in the release decides the number, and Release Please works it
out from the pull request titles:

| Release | Contains |
|---|---|
| Patch | Fixes only |
| Minor | Features and behaviour changes. Before `v1.0.0`, also anything breaking, including a fix that rejects input accepted before |
| Major | Breaking changes from `v1.0.0` on. Only the maintainer decides on a major release, including `v1.0.0` itself |

Replacing the binary and re-pinning the runner images is the normal upgrade, not
a breaking change.

Security fixes are not backported. They go into the next release, so a user may
have to take a minor release to get one.

To choose another version, merge a pull request with a line `Release-As: X.Y.Z`
at the end of its description.

### Release candidates

Most releases need none, because the files of the draft are tested before they
are published. Use one, such as `v0.5.0-rc.1`, when other people should try a
version first. Push an annotated tag on a commit of `main` by hand:

```sh
git tag -a vX.Y.Z-rc.1 -m "vX.Y.Z-rc.1" <commit>
git push origin vX.Y.Z-rc.1
```

It builds the same files and images and makes a draft pre-release. Publish it as
a pre-release, which does not move `:latest`. Never clear its pre-release flag:
that would move `:latest` to the candidate's images.

### Deprecation

Before a config key, an `extra_specs` field or an accepted value is removed or
rejected, at least one minor release accepts it, logs a warning and lists it
on its release page. A value that never worked, or that fails
later anyway, may be rejected in the next minor release without this step. A
security fix may skip it too; its release page then says so at the top.

### Towards v1.0.0

There is no date. `v1.0.0` needs all of these:

- The live gate has passed with GARM's provider interface `v0.1.1`.
- Two minor releases in a row had no breaking change to the config or
  `extra_specs`.
- Every feature labelled experimental is either stable or named as not covered
  by the compatibility promise.

## Merge the release pull request

1. Read its changelog. If an entry is unclear, edit the description of the merged
   pull request it came from and add the text between
   `BEGIN_COMMIT_OVERRIDE` and `END_COMMIT_OVERRIDE`, as the
   [Release Please README](https://github.com/googleapis/release-please#how-can-i-fix-release-notes)
   shows. Do not edit the release branch: the next update overwrites it.
2. For each vulnerability the release fixes, draft a
   [security advisory](https://github.com/TzuH-Hsu/garm-provider-docker/security/advisories)
   with the affected and fixed versions. Keep it private until the release is
   out. Until then, public text describes the change without the vulnerability.
3. Approve the workflow run on the pull request. GitHub holds it back because a
   workflow opened the pull request.
4. Merge it.

A tag can neither be moved nor deleted, and a ruleset refuses a `v*` tag on a
commit without passing checks. If CI fails on the merge commit, re-run it; the
tag follows once it passes.

To rehearse a build, start `release.yml` or `images.yml` by hand and leave
`publish` off. That builds everything and publishes nothing.

## Test the draft

Wait for the **Release** and **Container Images** runs on the tag. The draft must
have both binaries, `SHA256SUMS` and the `.sigstore.json` bundle, and all three
images must exist and pass the signature check:

```sh
VERSION=vX.Y.Z
for image in garm-runner-noble garm-runner-resolute garm-provider-docker; do
  gh attestation verify "oci://ghcr.io/tzuh-hsu/${image}:${VERSION}" \
    --repo TzuH-Hsu/garm-provider-docker \
    --signer-workflow TzuH-Hsu/garm-provider-docker/.github/workflows/images.yml \
    --source-ref "refs/tags/${VERSION}" || echo "FAILED: ${image}"
done
```

A pull request or a dry run cannot test the signing, because neither signs
anything. If you change the signing steps, this is the first real test of them.

If the release touches the runner lifecycle, the runner images or GARM
compatibility, run the [live gate](docs/live-gate.md) on the draft's binary and
these images. Download the binary with `gh release download`, which needs write
access while the release is a draft. Record the result as described in
[Recording a result](docs/live-gate.md#recording-a-result).

If a test fails, delete the draft but leave the tag, fix the problem and release
the next version. Say on its release page that `vX.Y.Z` was never published.

## Publish

1. Write the top of the release page, above the generated list. Leave out a
   section that has nothing to say; a patch release may need only the first
   sentence.

   ```markdown
   One or two sentences on what the release is for.

   ## ⚠️ Before you upgrade

   What to do or check, most important first.

   ## ✨ Highlights

   - **Name.** What a user gains. [Docs](https://...) · #123

   ## 🔒 Security

   - What was wrong, how severe it is and who is affected. #123
   ```

   Use absolute URLs, because relative links do not resolve there.
2. Publish the draft. For a full release, `promote-latest` in `images.yml` then
   moves `:latest` on all three images to `:vX.Y.Z`. It moves none of them if one
   is missing. Do not replace a file after publishing; a broken one means a new
   version.
3. If the release fixes a vulnerability, publish its advisory right away and link
   it from the release page.

A person has to publish the draft: a release published with the workflow's own
token does not start `promote-latest`.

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

## Repository settings

The automation needs two settings under **Settings > Actions > General**:

- **Allow GitHub Actions to create and approve pull requests** is on. Without it,
  Release Please cannot open the release pull request.
- `googleapis/release-please-action` is allowed to run.
