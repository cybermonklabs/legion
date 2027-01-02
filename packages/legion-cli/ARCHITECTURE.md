# Legion CLI architecture

`packages/legion-cli` ships Legion's native Go commands to the hosts that run agents.
`.github/legion-cli.json` lists the commands; each command's Go code lives in its own module, such as `packages/envoy`.
This package holds the launcher that the Envoy plugins carry and the guide; the release steps, including the carry that adds the launcher at pack time, are subcommands of `legion-cli-release` in `tools/legion-cli-release`.
[README.md](README.md) says what each switch of the list does and how to publish the packages.

## Parts

- The release list, `.github/legion-cli.json`: the commands under `binaries` and the GitHub-hosted runner of each target under `targets`.
  The root build graph declares the programs in `_RELEASE_PROGRAMS`, and a test compares those names with the release list.
  Another test runs `legion-cli-release build` over the listed targets and compares the names of the platform packages it builds with `legion_cli.npm` in `.github/release-version-args.json`, the names that the release planner and the publisher read.
  A third, `//:legion_cli_list_test`, runs `legion-cli-release check-list` on the committed list.

- `legion-cli-release build` produces one platform package and one archive for each target, and a `SHA256SUMS` file for all assets.
  The release builds them in `.github/workflows/release-legion-cli.yaml`, a job with no write scope, and runs both copies of each command on a native runner of its target before any publish step can use them.

- The launcher, `launcher.js`: the file a plugin carries as `bin/<command>`.
  It runs the command from the platform package of the host's platform, or from a release archive that it downloads and checks against the checksum that the plugin was packed with.

- `legion-cli-release release-carry` gives each listed plugin the launcher, the optional dependencies that pin the platform packages, and `bin/legion-cli.json`.
  `legion-cli-release check-packed` verifies the packed launchers, pins and release asset map against that plan.
  Claude Envoy and Codex Envoy have separate plans and build jobs, so a failed CLI build withholds the plugin that carries the command.

- The worker image uses `legion-cli-release image-install` to verify and install the released platform package for the image's architecture.
  The README's "The worker image" section describes how the package reaches the image build.

## Invariants

- The publisher takes the artifact that passed the ship check and compares its files with the build's `SHA256SUMS` before publication.

- No version is assigned to new bytes twice: the plan bumps past every published npm release version of the platform packages (prereleases excluded) and every tag `legion-cli-v<version>`.

- An empty list changes nothing outside this family: no build, no publish, no plugin change and no image change.

- A plugin that carries a command marked `floating: false` never publishes under `latest`.

- Every reader of the list reads the same values: the `jq` steps in the workflows and the worker Dockerfile read only a list that `legion-cli-release check-list` accepted in its pull request.
