# Claude Code Cipher

`@sjawhar/claude-code-cipher` is the Claude Code plugin for Cipher.
It ships the `agent-secrets` skill under the plugin name `cipher`.

## What it ships

- The skills at `skills/`: each skill of the repository's `skills/` whose front matter lists `claude-code-cipher` in `metadata.plugins`.
  `bun scripts/plugin-skills.ts claude-code-cipher`, run from the repository root, prints the front-matter members.

## Published package

`release.yaml` publishes it from a push to `main` that changes it, and gives each version a `claude-code-cipher-v<version>` tag and GitHub release, but it cannot publish the first version: npm adds a trusted publisher only to a package that exists, and the workflow publishes through one (`.github/scripts/release-npm-package-exists.sh`).

To publish the first version:

1. Download the `claude-code-cipher-tarball` and `claude-code-cipher-notes` artifacts of the newest release run whose "Publish Claude Code Cipher" notice names a version:
   `gh run download <run id> --repo cybermonklabs/legion --name claude-code-cipher-tarball --name claude-code-cipher-notes`.

2. Publish that tarball as it is: `npm publish --access public <tarball>`.

3. Create the public GitHub release, with the tarball attached, on the `claude-code-cipher-v<version>` tag that run reserved on its commit:

   ```sh
   GITHUB_SHA=<that run's full commit SHA> GITHUB_REPOSITORY=cybermonklabs/legion GH_TOKEN=… \
     .github/scripts/release-create.sh claude-code-cipher-v<version> <release-notes.md> <tarball>
   ```

4. On npmjs.com, add the package's trusted publisher: GitHub Actions, repository `cybermonklabs/legion`, workflow `release.yaml`, which calls `worker-image.yaml`, where the step publishes.

Enable the plugin via its marketplace entry:

```
claude-code settings set-plugin-registry "legion-plugins"
```

## Packing

To pack the tarball from this checkout, run from this directory:

```sh
bun pm pack --destination "$(mktemp -d)"
```

The prepack, `scripts/fronted-pack-skills.sh` (at the repository root), copies each skill whose front matter names `claude-code-cipher` into `skills/`; the postpack removes them.

## Local checks

From this directory:

```sh
bun test --timeout 50000 test/pack.test.ts
```
