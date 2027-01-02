# Pi Dispatch

`@sjawhar/pi-dispatch` is the Oh My Pi plugin for Dispatch.
It ships the `dispatch` command and the Dispatch skills.
It is not on npm, and no installer installs it.
The worker image carries it at `/opt/legion/pi-dispatch`, and no pod loads it.
`@sjawhar/pi-envoy` ships its own `dispatch` command and the same skills.

## What it ships

- `bin/dispatch`: a shim that runs the bundled `dist/dispatch.js` with `bun`.
  The bundle is `packages/envoy-client/bin/dispatch.ts` with every dependency inlined; `dist/THIRD_PARTY_NOTICES` names each inlined package.
  `dispatch --help` lists the commands, and the `using-dispatch` skill says when to use each.

- The extension, `dist/extension.js` in the tarball (`src/extension.ts` in a checkout).
  When Oh My Pi binds the plugin, it puts the plugin's `bin/` first on the session's `PATH`, so the session's shell runs this plugin's `dispatch`.
  It does nothing else.
  The manifest also names `bin/` in `omp.bin`, for an Oh My Pi that reads the field.

- The skills at `dist/skills`: each skill of the repository's `skills/` whose front matter lists `pi-dispatch` in `metadata.plugins` (`skills/AGENTS.md`).
  `bun scripts/plugin-skills.ts pi-dispatch`, run from the repository root, prints them.

## Published package

`release.yaml` publishes it from a push to `main` that changes it, and gives each version a `pi-dispatch-v<version>` tag and GitHub release, but it cannot publish the first version: npm adds a trusted publisher only to a package that exists, and the workflow publishes through one (`.github/scripts/release-npm-package-exists.sh`).
Until npm holds the package, each release run that plans a Pi Dispatch version reserves its `pi-dispatch-v<version>` tag on the run's commit and builds the tarball, and its "Publish Pi Dispatch to npm" step publishes nothing, so the tag stays bare; the step's notice names the version.
With no public `pi-dispatch-v*` release to count from, the planner plans a version on every release run of a push to `main`, whether or not the push changes Pi Dispatch, each one patch past the tags before it.

To publish the first version:

1. Download the `pi-dispatch-tarball` and `pi-dispatch-notes` artifacts of the newest release run whose "Publish Pi Dispatch to npm" notice names a version:
   `gh run download <run id> --repo cybermonklabs/legion --name pi-dispatch-tarball --name pi-dispatch-notes`.

2. Publish that tarball as it is: `npm publish --access public <tarball>`.

3. Wait until npm serves that version with the tarball's bytes, because npm can take minutes after it accepts an upload:
   `.github/scripts/release-publish-npm.sh --await @sjawhar/pi-dispatch <version> <tarball>` asks npm again and again for about ten minutes and exits 0 only when npm serves those bytes.
   Only after it exits 0, create the public GitHub release, with the tarball attached, on the `pi-dispatch-v<version>` tag that run reserved on its commit:

   ```sh
   GITHUB_SHA=<that run's full commit SHA> GITHUB_REPOSITORY=cybermonklabs/legion GH_TOKEN=… \
     .github/scripts/release-create.sh pi-dispatch-v<version> <release-notes.md> <tarball>
   ```

   Run it from a clone whose `origin` is this repository.
   It refuses a tag that is missing from `origin` or names another commit.
   A release run counts the changes since the newest public `pi-dispatch-v*` release in its commit's history, and plans past npm's latest version (`.github/scripts/release-plan.sh`).
   Without this release, the next run counts the first version's changes again and publishes the same contents as the next patch, with the first version's notes.
   Do steps 2 to 4 one right after another.

4. On npmjs.com, add the package's trusted publisher: GitHub Actions, repository `cybermonklabs/legion`, workflow `release.yaml`, which calls `worker-image.yaml`, where the step publishes.
   The step holds no npm token, so a run that plans a version before the trusted publisher exists fails it.
   npm drops a trusted publisher that has published nothing 48 hours after it was added: if no run has published by then, add it again before the next run that plans a version.

Install a released version with the `@sjawhar/pi-envoy` release built from the same commit, or one that ships no Dispatch skills:

```sh
omp plugin install @sjawhar/pi-dispatch
```

Beside an older pi-envoy, whose Dispatch skills differ by their front matter, Oh My Pi loads each Dispatch skill twice, once under a name its plugin namespaces (`<plugin>/<name>`).

To pack the tarball from this checkout, as the release packs it, run from the repository root:

```sh
bun install --frozen-lockfile
scripts/e2e/lib/pack-plugin.sh pi-dispatch "$(mktemp -d)"
```

The script packs a staged copy whose manifest names `dist/extension.js` in `omp.extensions`, and prints the tarball's path.
The prepack, `scripts/pi-plugin-prepack.sh`, refuses a manifest that names the source entry, builds both bundles and the notices, stages the skills and takes group and other write from what the pack ships.

## Development install

From this directory, build the bundles, stage the skills and link the plugin:

```sh
bun run build
bash ../../scripts/pi-plugin-prepack.sh --stage-skills @sjawhar/pi-dispatch dist/skills
omp plugin link "$PWD"
```

The linked plugin loads `src/extension.ts`; `bin/dispatch` exits 2 naming the missing file until `bun run build` has written `dist/dispatch.js`.
The staging refuses a `dist/skills` that is not empty: remove it to stage the skills again.

## Local checks

From this directory:

```sh
bun test src/extension.test.ts
bun test --timeout 50000 test/pack.test.ts
bun run typecheck
```

The Bazel targets are `//plugins/pi-dispatch:bun_test`, `:bun_test_pack` and `:typecheck`.
