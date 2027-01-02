# Legion CLI architecture

`packages/legion-cli` ships Legion's native Go commands to the hosts that run agents.
`.github/legion-cli.json` lists the commands; each command's Go code lives in its own module, such as `packages/envoy`.
The release builds each command in its module with `GOWORK=off`, so the module's own `go.mod` and `go.sum` decide what it links.
`//bazel/go:check_go_work_sum` holds each used module's `go.mod` to the versions that `go work sync` writes, so that build links the versions the workspace's tests link.
This package holds the launcher that the Envoy plugins carry and the guide; the release steps, including the carry that adds the launcher at pack time, are subcommands of `legion-cli-release` in `tools/legion-cli-release`.
[README.md](README.md) says what each switch of the list does and how to publish the packages.

## Parts

- The release list, `.github/legion-cli.json`: the commands under `binaries` and the GitHub-hosted runner of each target under `targets`.
  The root build graph declares the programs in `_RELEASE_PROGRAMS`, and a test compares those names with the release list.
  `legion_cli.npm` in `.github/release-version-args.json` selects which platform packages go to npm.
  The package list is empty for a GitHub-only release or matches the complete set the build produces.
  `//:legion_cli_list_test` runs `legion-cli-release check-list` on the committed command list.

- `legion-cli-release build` produces one platform package and one archive for each target, and a `SHA256SUMS` file for all assets.
  The release builds them in `.github/workflows/release-legion-cli.yaml`, a job with no write scope, and runs both copies of each command on a native runner of its target before any publish step can use them.

- The launcher, `launcher.js`: the file a plugin carries as `bin/<command>`.
  It runs the command from the platform package of the host's platform, or from a release archive that it downloads and checks against the checksum that the plugin was packed with.

- `legion-cli-release release-carry` gives each listed plugin the launcher and `bin/legion-cli.json`.
  It adds the optional dependencies that pin the platform packages when those packages publish to npm.
  `legion-cli-release check-packed` verifies the packed launchers, release asset map and the pins for the selected publishing mode.
  Claude Envoy and Codex Envoy have separate plans and build jobs, so a failed CLI build withholds the plugin that carries the command.

- The worker image uses `legion-cli-release image-install` to verify and install the released platform package for the image's architecture.
  The README's "The worker image" section describes how the package reaches the image build.

## Invariants

- The publisher takes the artifact that passed the ship check and compares its files with the build's `SHA256SUMS` before publication.

- No version is assigned to new bytes twice.
  The planner reads the GitHub release history and reserved tags in both modes, and also checks npm versions in npm mode.

- An empty list changes nothing outside this family: no build, no publish, no plugin change and no image change.

- A plugin that carries a command marked `floating: false` never publishes under `latest`.

- Every reader of the list reads the same values: the `jq` steps in the workflows and the worker Dockerfile read only a list that `legion-cli-release check-list` accepted in its pull request.
