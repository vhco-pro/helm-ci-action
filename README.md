# Helm CI

Package a Helm chart and check the exact archive a release job will receive.
The [action](action.yml) accepts a checkout-relative chart path and optional
chart and application versions. It uses Helm to package, lint and render the
archive. The runner parses the rendered YAML and writes checksums for the
archive and manifests.

The bundle contains the chart archive, `manifest.yaml` and `checksums.txt`.
The action runs with repository read access and needs no registry credentials.
Supply test values that are safe to store in CI artifacts. A library chart
produces an empty manifest file.

Commit `Chart.lock` and set `build-dependencies: 'true'` if CI should build
the dependencies. The dependency build uses a temporary copy. Otherwise supply
the vendored dependencies in the checkout. The [test workflow](.github/workflows/test.yml)
shows a caller and verifies the returned bundle using a small chart.

Run `./scripts/check` with Go, Helm, Gitleaks and actionlint available.
The Go tests use the native Helm CLI.
