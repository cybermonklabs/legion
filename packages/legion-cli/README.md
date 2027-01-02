# Legion CLI packages

The Legion CLI release contains the native Go commands in [.github/legion-cli.json](../../.github/legion-cli.json).
GitHub release `legion-cli-v<version>` holds an archive and a platform package for each combination of Linux or macOS with x64 or arm64, plus `SHA256SUMS`.

## The release list

`.github/legion-cli.json` names each command the release ships under `binaries`, and the GitHub-hosted runner that checks each target under `targets`.
Each command has five fields:

- `package`: the Go main package, from the repository root.

- `stamp`: the `-X` variable that takes the release version, so that `<command> --version` prints `<command> <version>`.

- `plugins`: the plugins that carry the command as `bin/<command>`.
  Each must be a plugin that a release step carries: `claude-envoy`, `codex-envoy` or `pi-envoy`.
  An empty list ships the command in the release without adding a launcher to any plugin.

- `image`: `true` puts the command at `/opt/legion/bin/<command>` on the worker image's `PATH`.
  The image holds the platform package of every listed command, which the launchers of the image's plugins use, whatever this field says.

- `floating`: `false` holds every plugin that carries the command from floating updates, as [Floating updates](#floating-updates) says.

With no command listed, the workflow skips this release family, the plugins omit its launchers, and the worker image omits the platform package.

`legion-cli-release check-list` reads the list as every other subcommand does.
It refuses a key that no subcommand reads, a key given twice or in another case, and a string with a character outside printable ASCII.
The root test `//:legion_cli_list_test` runs it on the committed list, so a pull request that changes the list runs it.
The workflow and worker Dockerfile steps that read the list with `jq` have no check of their own: on a list that passes, they read the same values as `legion-cli-release`.

## The launcher

When the release list names a plugin for a command, packing gives that plugin a Bun launcher at `bin/<command>`.
In npm mode the plugin also pins the platform packages as optional dependencies.
Claude Envoy and Codex Envoy release independently, so list both names for a command that both plugins should carry.
The launcher follows its own real path to find the command name, then looks for the platform package's `package.json` in each `node_modules` directory from there up, the way Node resolves a module.
It can find a package nested inside the plugin or installed above it in `node_modules`.
It never asks Bun to resolve the package: where no `node_modules` directory is above the session's directory, as with Claude Code and Codex plugins, Bun would install the package from the npm registry at first launch, which bypasses the pinned checksum.
The archive URLs and checksums come from the `SHA256SUMS` of the same release run, or, when the command did not change, from the published release's `SHA256SUMS`, which the release plan reads.
After packing, `legion-cli-release check-packed` verifies the launchers, version, asset URLs and checksums, the platform pins required by the publishing mode, the plugin's npm dist-tag, and any `bin` entries for the listed commands.

If the matching platform package is absent, the launcher reads `bin/legion-cli.json` for the version, release archive URL and SHA-256 checksum.
It verifies the download before extracting it with `tar`, then installs it in the cache.
Later runs use the cached command at `$XDG_CACHE_HOME/legion-cli/<version>/<os>-<cpu>/bin/<command>`, with `$HOME/.cache` as the default cache root.
A checksum mismatch exits with status 1 and discards the download.
If neither the package nor a usable archive entry is available, the launcher prints the package to install and exits with status 127.

## The worker image

The worker image installs the platform package for its architecture at `/opt/legion/node_modules/@sjawhar/legion-cli-linux-<cpu>/`, where the launchers of the image's plugins find it, and copies each command marked `image: true` to `/opt/legion/bin/<command>`.
A release image takes the package the release publishes; it does not build the commands again.
When the family releases in the same run, the image jobs take the build's `legion-cli-assets` artifact with the `SHA256SUMS` the build job reported.
When the family did not change, the image jobs download the published release's Linux packages, verify each attestation against `worker-image.yaml` on `refs/heads/main`, and take the `SHA256SUMS` the release plan read.
`legion-cli-release image-assets` stages them as the build context `legion-cli-assets`.
In the image build, `legion-cli-release image-install` checks the package against that `SHA256SUMS` and its `package.json` against the expected name and version before installing it.
A build without that context, such as a manual test image, builds the listed commands from source without a version stamp, and gives the platform package version `0.0.0-dev`.
Such a build fails if `LEGION_CLI_VERSION` is set.

## Floating updates

A plugin that carries a command with `"floating": false` publishes to npm under the dist-tag `held`, and npm's `latest` stays on the version before it.
`legion-cli-release carry` writes `publishConfig.tag` into the plugin's `package.json`, and `.github/scripts/release-publish-npm.sh` publishes under that tag.
After it publishes, the script reads the package's dist-tags until `held` names the new version, and fails if `latest` names it.

The floating channels follow `latest`: `omp plugin install` without a version, `omp plugin upgrade <plugin>`, and the npm sources of the Claude Code and Codex marketplaces, whose range `>=1.0.0` npm resolves to `latest` while `latest` is in the range.
None of them takes a higher version under another tag.
After `latest` moves, a host updates only on a fresh install or an explicit update command; a session start does not update.
A host takes a held version only by naming it, for example `omp plugin install @sjawhar/pi-envoy@<version>`, or through a pin it moves.

To release the command to floating channels, set `"floating": true`.
The next release run publishes a new version of the command and of each plugin that carries it, under `latest`.

## Build locally

From the repository root, build the release command with Go and use it with the pinned Go and Bun tools.
The list must contain at least one command.

```sh
work="$(mktemp -d)"
go -C tools build -o "$work/legion-cli-release" ./legion-cli-release/cmd/legion-cli-release
"$work/legion-cli-release" build --version 0.0.0-test --out "$work"
```

The output directory contains unpacked packages in `npm/` and tarballs and checksums in `assets/`.
Repeat `--target <goos>/<goarch>` to select specific targets, such as `--target linux/amd64`.
Pass `--version ''` to leave the binaries unstamped and give the npm packages version `0.0.0-dev`.
`--no-notices` skips third-party notice generation, and `--no-pack` writes only the unpacked packages.

On a runner for a release target, `legion-cli-release ship-check --target <goos>/<goarch> <assets dir> <version>` verifies the runner's platform and `SHA256SUMS`, compares the archive binary with the one in the npm package, and runs each copy with `--version` and `--help`.
When the list includes `envoy`, the ship check also runs each packed copy with `session view --self --json` from a shell named `omp` and from a plain shell, with the session variables removed, and requires exit 1 with `UNKNOWN_IDENTITY` from the first and `NO_SESSION` from the second.
`legion-cli-release notes <assets dir>` prints the names of the shipped commands after verifying that every release archive holds the binaries named in the list.

## Publishing

`release.yaml` builds the Legion CLI after a push to `main` changes the family's release paths.
The publisher in `worker-image.yaml` verifies and attests the archives, platform `.tgz` files and `SHA256SUMS`, then publishes them on GitHub before publishing any plugin that carries the CLI.

The `legion_cli.npm` array in [`.github/release-version-args.json`](../../.github/release-version-args.json) sets the publishing mode.
The current setting, `"npm": [],`, uses GitHub release history for CLI versions and ships plugins without optional platform package pins.
After the npm setup below, replace that line with the following to publish the platform packages to npm as well and pin them in the carried plugins.

```json
"npm": ["@sjawhar/legion-cli-linux-x64", "@sjawhar/legion-cli-linux-arm64", "@sjawhar/legion-cli-darwin-x64", "@sjawhar/legion-cli-darwin-arm64"],
```

npm trusted publishing uses the release workflow's identity.
Before enabling npm mode, create the four package names and authorize that workflow.

1. Publish a placeholder `0.0.0` of each of the four packages, with a `package.json` and a README that points to the GitHub releases, from an account that can publish to the `@sjawhar` scope:

   ```sh
   for target in linux-x64 linux-arm64 darwin-x64 darwin-arm64; do
     dir="$(mktemp -d)"
     printf '{"name":"@sjawhar/legion-cli-%s","version":"0.0.0","description":"Placeholder for the Legion command-line binaries","license":"Apache-2.0","repository":{"type":"git","url":"https://github.com/cybermonklabs/legion"}}\n' "$target" > "$dir/package.json"
     printf '# @sjawhar/legion-cli-%s\n\nPlaceholder. The Legion command-line binaries are released at https://github.com/cybermonklabs/legion/releases?q=legion-cli-v (tags `legion-cli-v<version>`).\n' "$target" > "$dir/README.md"
     (cd "$dir" && npm publish --access public)
   done
   ```

2. Add a trusted publisher to each of the four packages: GitHub Actions, organization `cybermonklabs`, repository `legion`, workflow `release.yaml` (it calls `worker-image.yaml`, where the step publishes), environment `release`.
   Either do it on npmjs.com, or with npm 11 from an account with two-factor authentication, which asks for a second factor once:

   ```sh
   for target in linux-x64 linux-arm64 darwin-x64 darwin-arm64; do
     npm trust github "@sjawhar/legion-cli-$target" --file release.yaml --repo cybermonklabs/legion --env release --allow-publish --yes
   done
   ```

   npm drops a trusted publisher that has published nothing 48 hours after it was added: add it at most 48 hours before that push, or add it again.

In npm mode, "Check the Legion CLI release inputs" fails if a package is missing on npm.
The CLI release, carrying plugin releases, worker image publication and `legion` release then wait for a successful run.
