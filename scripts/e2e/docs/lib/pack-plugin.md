# lib/pack-plugin.sh

Packs one of this checkout's two plugins, `@sjawhar/pi-envoy` (`packages/pi-envoy`) or `@sjawhar/pi-legion` (`packages/pi-legion`), the way the release packs it, and prints the tarball's path:
what `npm pack` ships (`package.json` `files`:
`dist/` with the one bundle and the prepack's `dist/skills`, the Legion plugin's `agents/`, and the packed manifest).
Every script that installs a branch-built plugin packs through it:
[`lib/install-plugin-profile.sh`](./install-plugin-profile.md#libinstall-plugin-profilesh), which `claude-backend-tmux.sh`, the operator walkthrough's `record-casts.sh` and the skill-scenario rig (`packages/pi-legion/scripts/skill-scenarios/rig.sh`) call.
The worker image packs on its own, as the release does:
`packages/daemon/docker/worker.Dockerfile`'s two plugin `RUN`s each rewrite `omp.extensions` with `jq` and run `bun pm pack`, and the prepack (`scripts/pi-plugin-prepack.sh`) refuses to pack any other `omp.extensions`, which holds all of them to the same manifest.

`scripts/e2e/lib/plugin_pack.bzl` declares the Bazel action that packs both plugins for the skill-scenario rig.
The rig's `rig_plugins` and the daemon's `daemon_plugin_releases` use the same `plugin_sources(contracts)` inputs and `PLUGIN_PACK_SCRIPT`, with each caller's contracts source group.
Each output holds `pi-envoy.tgz` and `pi-legion.tgz`; Bazel packs the rig's archives before each controller test's 60-second deadline starts.
The rig installs the current checkout's archives with `install-plugin-profile.sh --tarball` only when `current_prebuilt` accepts its checkout and source-tree key.
With `SKILL_SCENARIOS_REQUIRE_PREBUILT=1`, a missing directory or archive, or a missing or mismatched tree key, refuses without a host pack.
Historical checkouts still pack their own plugins, and optional developer inputs with a stale or missing key use source packs.
Externally supplied prebuilt inputs keep their supplied source key and required-prebuilt setting.
The process-test caller derives a current key only for paths matching declared Bazel runfiles or programs and archives it builds itself.

```sh
bun install --frozen-lockfile     # once, at the workspace root: it writes each package's node_modules and the root's node_modules/.bun store they link into
envoy=$(scripts/e2e/lib/pack-plugin.sh pi-envoy "$work/pack/pi-envoy")
legion=$(scripts/e2e/lib/pack-plugin.sh pi-legion "$work/pack/pi-legion")
older=$(scripts/e2e/lib/pack-plugin.sh pi-legion "$work/pack/pi-legion-older" --daemon-contract "$(($(bash scripts/daemon-contract.sh) - 1))")
```

The first argument is the package's directory under `packages/`, `pi-envoy` or `pi-legion`;
any other is refused, since the other workspace packages are not plugins.
`<out dir>` is created when missing, and refused inside the checkout (jj would snapshot the tarball) or when it already holds a `.tgz`.
A checkout without the root's `node_modules` or the package's own, the two `bun install --frozen-lockfile` at the checkout's root writes, is refused with exit 2 before anything is staged, naming the missing directory and that install as the remedy:
the prepack's build would otherwise fail on each import it cannot resolve.
Stdout is exactly one line, the tarball's path; every step's own output goes to stderr.

`--daemon-contract <n>`, after the two arguments, makes the packed `pi-legion` declare `n` as its `legion.daemonApiVersion` in place of the tree's contract, so its bundle, which inlines that manifest, registers `n`: the plugin a worker image of another contract carries.
It is refused with exit 2 and a line that names the option, before anything is made, for `pi-envoy`, which speaks no contract, and for a value that is not a positive integer.
Without it the pack is the release's.

The steps are the release's, run in a staged copy of the checkout under the run's `mktemp -d` directory, never in the checkout itself:
a test of this checkout that reads the committed manifest while a pack runs beside it (`bun test --parallel`, where a skill-scenario rig row builds a profile from this checkout) would otherwise read the rewrite, as `packages/pi-legion/src/daemon-api-version.test.ts` did in two merge groups.
The run's directory is made under the closest directory at or above `TMPDIR`'s real path whose path holds no `?` and no `\`, never the filesystem root, else under `/tmp`:
the prepack's `bun build` runs in the stage, and Bun reads a `\` in a path as a separator and loads no module from a path holding a `?`.

1. stage the package: its own files copied with their modes (the prepack takes group and other write from what it ships), its `node_modules` linked, its `dist/` left out, and every other top-level entry of the checkout and every other package a symlink to the checkout's, so the prepack's `../../scripts`, its `skills/` and the bundle's `@legion/*` imports resolve as they do in the checkout (this script's own need: the checkout is read, never written);

2. rewrite the staged manifest's `omp.extensions` to `["dist/<entry>.js"]` with `jq`, where `extensions/<entry>.ts` is the committed manifest's one entry, and for `pi-legion` its `legion.daemonApiVersion` to the tree's contract (`scripts/daemon-contract.sh`), or to the `n` of `--daemon-contract` (`.github/workflows/release.yaml`'s `pi_envoy_build` and `pi_legion_build` jobs, "Point extensions at the packed bundle", and the `jq '.omp.extensions = …'` line of `packages/daemon/docker/worker.Dockerfile`'s plugin `RUN` for that package);

3. `bun pm pack` in the staged copy, into a directory of the run's own (`--destination`), whose `prepack` builds the copy's `dist/` (the release's "Pack extension" step, `scripts/pi-plugin-prepack.sh`);
   the bundle inlines `package.json`, so it is built while the staged manifest names the packed bundle, as the release builds it.
   The tarball then moves to `<out dir>`: `bun pm pack` reads a `\` in its destination as a separator too.

Each step cites its source by what it runs, never by line number: the lines move with every edit above them.
The release's version bump (its "Set release version" step) is not a step: the tarball carries the checkout's own version.

The tarball holds the files, modes, manifest, notices and skills an in-place pack makes, and the bundles' code is the same.
Only bun's source-path comments above each inlined module differ: bun writes them from the stage to the module's real path, so they name the checkout by its absolute path.
The stage is removed on every way out, `SIGHUP`/`SIGINT`/`SIGTERM` included (each routed through `exit`), and the script ignores SIGPIPE, so this holds when whoever read its stderr has gone too.
The run's exit status is the pack's own: a stage the script cannot remove leaves a message on stderr and does not change it.
A staging step that fails (the stage's `mkdir`, an `ln` or a `cp`) first lists the stage and its `packages/` on stderr with `ls -la`, or prints the error of an `ls` that cannot list one;
the run still ends with that step's own status, and the stage is removed as on every other way out.
Nothing is written inside the checkout, so `jj status` is as it was before the run, and two runs in one checkout need no lock.
`packages/pi-legion/scripts/prepack.test.ts`'s row "packs from a copy" holds the checkout's manifest to its bytes and its change time across a pack.
Its row "refuses a checkout missing the root's or the package's node_modules" holds the refusal to its exit status and its words, and to nothing staged.
The row "packs from a copy" also packs with `--daemon-contract 7` and reads that contract out of the tarball's `package.json` and its bundle, and its rows "refuses --daemon-contract for …" hold `abc`, `0` and `pi-envoy` each to exit 2, a first line that names the option and no `<out dir>` made.
