# Releases

Kontrol follows [Semantic Versioning](https://semver.org). Breaking changes are listed in the changelog and need a new major version, starting with version 1.0.

Releases are made when changes are ready. Security fixes are released as soon as possible.

## Steps

1. Move the entries under "Unreleased" in `CHANGELOG.md` to the new version and date, and merge that change.
2. On GitHub, open **Actions**, choose **release**, press **Run workflow**, and enter the version, such as `v0.0.2`. A version with a hyphen, such as `v0.0.2-alpha.1`, becomes a pre-release.

The workflow runs the tests, builds the program for Linux, macOS and Windows and the image `ghcr.io/vedadiyan/kontrol`, and publishes the release with an SBOM and checksums with a signed provenance attestation. GitHub creates the tag itself, so do not push one. After that, set the new version of the image in `examples/kubernetes/deployment.yaml`.

Published versions cannot be changed, because the Go module proxy keeps them. Fix mistakes in a new version, and add a `retract` directive to `go.mod` if needed.

## Verifying a release

    gh attestation verify kontrol_linux_amd64.tar.gz --repo vedadiyan/kontrol
