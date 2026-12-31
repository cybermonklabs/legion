# Legion CLI architecture

`packages/legion-cli` ships Legion's native Go commands to the hosts that run agents.
`.github/legion-cli.json` lists the commands; each command's Go code lives in its own module, such as `packages/envoy`.
This package holds the launcher that the Envoy plugins carry, the pack step that adds it, and the guide.
[README.md](README.md) says what each switch of the list does and how to publish the packages.

## Parts

- The release list, `.github/legion-cli.json`: the commands under `binaries` and the GitHub-hosted runner of each target under `targets`.
  Every tool that needs the list reads this file.
  The one copy is `_RELEASE_PROGRAMS` in the root `BUILD.bazel`, since Starlark cannot read JSON; a test keeps the two equal.

- The build, `.github/scripts/release-build-legion-cli.sh`: one platform package and one archive for each target, and the `SHA256SUMS` of all of them.
  The release builds them in `.github/workflows/release-legion-cli.yaml`, a job with no write scope, and runs both copies of each command on a native runner of its target before any publish step can use them.

- The launcher, `launcher.js`: the file a plugin carries as `bin/<command>`.
  It runs the command from the platform package of the host's platform, or from a release archive that it downloads and checks against the checksum that the plugin was packed with.

- The pack step, `carry.ts`, run by `.github/scripts/release-carry-legion-cli.sh`: it gives each plugin that the list names the launcher, the optional dependencies that pin the platform packages, and `bin/legion-cli.json`.
  `.github/scripts/release-check-packed-legion-cli.sh` reads each packed tarball back and refuses any difference from the list.

- The worker image: `packages/daemon/docker/legion-cli.sh` installs the released platform package for the image's architecture, as the README's "The worker image" section says.

## Invariants

- The bytes that a release publishes are the bytes that its ship check ran: the publisher takes the build's artifact and its `SHA256SUMS`, and every later reader checks those checksums.

- No version is assigned to new bytes twice: the plan bumps past every published npm version of the platform packages and every tag `legion-cli-v<version>`.

- An empty list changes nothing outside this family: no build, no publish, no plugin change and no image change.

- A plugin that carries a command marked `floating: false` never publishes under `latest`.
