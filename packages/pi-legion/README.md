# Pi Legion Extension

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`
(`packages/pi-envoy`). It carries one extension entry, `extensions/legion.ts`: the Legion
lifecycle, which boots a root architect or a phase worker from the daemon's pane environment
(`LEGION_TREE`/`LEGION_ROLE`), registers the controller (`LEGION_CONTROLLER`), registers the
`legion` tool, whose operations mint their own daemon grants in-process, and holds the phase a
worker is in open until its `handoff_complete`. A session without that environment gets only
Legion's own skills from it. The Envoy messaging and Dispatch tools every session uses are
`@sjawhar/pi-envoy`'s, and this plugin reaches them through the in-process interface that package
publishes
(`packages/pi-shared/src/interface.ts`): in a Legion session the entry refuses to run, naming the
remedy, when no `@sjawhar/pi-envoy` is loaded, when the loaded one speaks another interface
version, or when the pre-split package is still installed beside it (`envoyPluginRefusal` in
`extensions/legion.ts`), and exits the process, which the daemon sees as a failed launch.

## Installing both into the daemon's profile

The Legion daemon's boot gate (`packages/daemon/internal/daemon/bootgate.go`) refuses to start
unless the Oh My Pi a pane will run loads this plugin at the daemon's contract (the
`legion.daemonApiVersion` its pack wrote into the installed `package.json`, which must be the
number on the first line of the daemon's `legion version --contracts`) and loads
`@sjawhar/pi-envoy` with it, so both go into the Oh My Pi profile the daemon's panes use:

```sh
omp plugin install @sjawhar/pi-envoy && omp plugin install @sjawhar/pi-legion
```

The two plugins have separate version lines, and the gate refuses a pair whose interface versions
differ, so upgrade them together. A daemon on the Kubernetes runtime needs no install on the daemon
host for its pods: the worker image carries both, packed from the same checkout as the `legion`
binary, at `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`, and a pod loads each by path as an
explicit extension, linked into no profile (`packages/daemon/docker/worker.Dockerfile`,
`docs/kubernetes/worker-image.md`). The operator's own machine, where `legion controller start` runs the
controller, installs both the same way as the daemon's profile.

## Published package

Released installs come from npm as `@sjawhar/pi-legion`. The tarball ships `dist/legion.js`, which
bundles every dependency except the Oh My Pi host packages (`@legion/pi-shared`, `@legion/contracts`
and `@legion/envoy-client` are inlined), `dist/THIRD_PARTY_NOTICES`, the Legion skills staged at
`dist/skills` (`legion-fast-feedback`, `legion-plan-review`, `legion-retro` and
`legion-stalled-work`), the community packages under `node_modules/` (below), and
the task agents in one canonical `agents/` directory.
Agents declare their model as a role the operator maps (`docs/kubernetes/operator-configuration.md`, "Model roles").
The Dispatch and Envoy skills ship in `@sjawhar/pi-envoy`.
`using-dispatch` covers work records, `asking-well` covers questions for a person, and `dispatch-writing-specs` covers specs and plans.
Cross-plugin links use names such as `skill://using-dispatch`, which resolve once both plugins are installed.

The manifest names no `omp.skills`, because Oh My Pi gives every session each skill such a
directory holds. The extension's `resources_discover` hook always gives the role its rebuilt row
from `packages/pi-shared/src/role-skills.json`; it reads no role-profile setting.
Every session uses the same canonical task-agent definitions.
Other sessions get the rebuilt Legion skills without a community row.
The hook adds links to selected skill directories and runs no community extension or start text.
A selected skill whose release keeps it for a person's command, which the shared policy names
(`MODEL_INVOKED` in `packages/pi-shared/src/role-skills.ts`: compound-engineering's `ce-dogfood`),
is a private directory instead: its `SKILL.md` drops the `disable-model-invocation: true` line, so
Oh My Pi lists the skill to the role, and its other entries link to the release's.
Skills from pi-envoy, the repository and the deployment remain visible.
`legion.skills: ["dist/skills"]` tells the boot gate where the rebuilt Legion skills ship.

The tarball also ships `preload/not-dumpable.ts`, which a microVM pod's `legion worker-shim` names
in its agent's `BUN_OPTIONS` (`--preload=/opt/legion/pi-legion/preload/not-dumpable.ts`) beside
its own pid in `LEGION_NOT_DUMPABLE_PARENT`: Bun runs it in Oh My Pi's process before Oh My Pi's
own code, it makes that process alone not dumpable (`prctl(PR_SET_DUMPABLE, 0)`), and every
process that loads it drops its own `--preload` word from `BUN_OPTIONS`, keeping the others, and
drops `LEGION_NOT_DUMPABLE_PARENT`, from `process.env` and the C environment alike. Its header
says why; `test/not-dumpable-preload.test.ts` runs it, on the pinned Oh My Pi too.

`scripts/pi-plugin-prepack.sh` at the repository root is both plugins' `prepack`: it builds the one
entry, writes the notices (for pi-legion, also the licence of each package the tarball bundles
whole, `scripts/bundled-dependencies.ts`), stages this package's partition of `skills/`, and takes
group and other write from every path the pack ships (each `files` entry, each bundled package,
the manifest and the root's README and licence files), so the tarball's modes do not depend on
the packer's umask. It refuses to pack
with the committed manifest, whose `omp.extensions` names `extensions/legion.ts`; the release
workflow's `pi_legion_build` job (`.github/workflows/release.yaml`) and the worker image rewrite it
to `["dist/legion.js"]` before `bun pm pack`, in a tree they then discard, and the e2e pack step
(`scripts/e2e/lib/pack-plugin.sh`) rewrites a staged copy of the package and never writes the
checkout's. Nothing commits a version — the committed manifest's `.version` stays where it last
was, and the `pi-legion-v` tag the release makes records the release. The same three steps write
the daemon API contract the plugin was built against into the manifest's `legion` key
(`daemonContract` in `packages/contracts/src/daemon-contract.ts`: the greatest number of
`released-contracts.json` plus the checkout's count of entry fixtures), and the
bundle inlines it. The committed manifest declares none, so a plugin linked from the checkout
declares no contract and the boot gate refuses it.

## The community packages

`superpowers` and `compound-engineering` install from tarballs committed beside `package.json`, each named by the commit it was packed from (`superpowers-<commit>.tgz`, `compound-engineering-<commit>.tgz`): this package's `dependencies` name them as `file:./…`, claude-envoy's `devDependencies` as `file:../pi-legion/…`, and `bun.lock` holds each one's digest, so a frozen install fetches neither from GitHub.
`packages/pi-shared/test/community-packages.test.ts` checks that both plugins name the same archives with full commit IDs. The offline install check (`//.github/scripts:proof_sdk_offline`) uses the committed lock and refuses a fetch from the old GitHub routes.
The prepack changes those specs only in the staged manifest to `file:./node_modules/<package>`:
the released tarball already carries the installed copies there, so neither Bun nor npm needs
the checkout's archives or a network fetch to install them.

`superpowers` is packed whole, as its own manifest's packing decides, from a checkout of its release tag's commit:

```sh
git clone --depth 1 --branch v<version> https://github.com/obra/superpowers "$dir"
(cd "$dir" && npm pack --ignore-scripts --pack-destination "$out")   # superpowers-<version>.tgz
mv "$out/superpowers-<version>.tgz" "superpowers-$(git -C "$dir" rev-parse HEAD).tgz"
```

`compound-engineering`'s manifest names no `files`, so its own packing ships its tests, docs and assets too, over 6 MB.
Its tarball holds the four paths Legion reads instead, a list that is ours: `skills/`, the role skills; `.claude-plugin/plugin.json`, whose version claude-envoy's build writes into each role's plugin; `LICENSE`, which both plugins' notices carry; and `package.json`.
Every relative path that a file under its `skills/` names resolves inside `skills/`.
From a checkout of the release tag's commit `$commit`:

```sh
git -C "$dir" archive --format=tar --prefix=package/ "$commit" package.json LICENSE .claude-plugin/plugin.json skills |
  gzip -n -9 > "compound-engineering-$commit.tgz"
```

To move a pin, cut the new tarball, delete the old one, change both manifests' specs, and run `bun install`, which rewrites `bun.lock`.

## Development install

The repository root `package.json` loads `../pi-envoy/extensions/envoy.ts` for dev sessions inside
this checkout and not this entry: `legion.ts` is inert outside a Legion pane, and a Legion pane runs
the installed packages. To run this entry from the checkout, link it into an Oh My Pi profile beside
the Envoy entry:

```sh
ln -sfn "$PWD/packages/pi-envoy/extensions/envoy.ts" ~/.omp/agent/extensions/envoy.ts
ln -sfn "$PWD/packages/pi-legion/extensions/legion.ts" ~/.omp/agent/extensions/legion.ts
```

The two cross-entry tests (`extensions/legion-role-claim.test.ts`,
`extensions/legion-phase-stall-omp.test.ts`) load both entries in one process; the second needs
the pinned Oh My Pi (`LEGION_TEST_OMP`). Each release's changelog entries are in its GitHub release
notes; `CHANGELOG.md` is the history before that, and the history before the split is in
`packages/pi-envoy/CHANGELOG.md`.

## Local checks

From this directory:

```sh
bun run test
bun test src/tools.test.ts   # one file
bun run typecheck   # renders the Dispatch API types from the documents first, then tsc --noEmit
bunx biome check extensions/ src/ preload/
```

The real-binary tests (`extensions/*-omp.test.ts`) skip unless `LEGION_TEST_OMP` names an Oh My Pi
binary and `LEGION_TEST_NATS_URL` a NATS server, except on GitHub Actions, where they never skip:

```sh
LEGION_TEST_OMP=<omp> LEGION_TEST_NATS_URL=<nats> bun test ./extensions/*-omp.test.ts
```
