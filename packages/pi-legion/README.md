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
`dist/skills` from the role skill catalog, the pinned community packages under `node_modules/`, and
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
drops `LEGION_NOT_DUMPABLE_PARENT`, from `process.env` and the C environment alike.
`ARCHITECTURE.md` says why; `test/not-dumpable-preload.test.ts` runs it, on the pinned Oh My Pi too.

`scripts/pi-plugin-prepack.sh` at the repository root is the Oh My Pi plugins' `prepack`: it builds
the entry, writes the notices (for pi-legion, also the licence of each package the tarball bundles
whole, `scripts/bundled-dependencies.ts`), stages this package's skills of `skills/`, and takes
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
The packaging check executes the declared-contract bundle and reads both its registration body and contract header.

The prepack builds `extensions/legion.ts` with `bun run build`, so a local build and a pack use the
same flags: the bundle's whitespace is minified (`--minify-whitespace`) and no source map ships.
Every identifier, function name and literal stays, so a stack trace from the plugin still names
each function, but its line and column point into the minified `dist/legion.js`.

## Session history on resume

The extension registers its phase-stall, workspace-notice, trial-journal, vendor-base and first-task reducers synchronously at factory load on hosts whose `sessionReducerReads` is 1 or more, and registers none on any other host, also where `registerSessionReducer` is offered.
The first copy registers each id once per process and stores the registered object on interface version 13 in `@legion/pi-shared`.
Later factory bindings and same-interface copies, including independent bundles, hand the host the first copy's object instead of registering their own, add no carry rule, and read through the first copy's objects with their own session managers.
A copy that finds another interface version declares nothing; the existing interface refusal still decides whether a Legion pane may run.
Version-12 objects may lack the reducer contract; a version-12/version-13 pair is refused before a worker claims or exposes the `legion` tool.
The host's owner and digest checks remain unchanged: it registers the object again for a later binding of its owner and, where it has the join, for a copy at another path; an older host refuses that copy, which catches only that refusal and keeps full-history admission, having registered no reducer.
The stall reducer reads the branch's newest record this build understands, with legacy-state normalization and the existing report fields.
The notice reducer keeps notice ids on the active branch, so recovery that leaves a copy on an abandoned branch still resends the current process's notice.
The trial-journal reducer answers whether the active branch journals a prepared trial policy and whether it journals a given `experiments` record; it keeps the SHA-256 keys of the 16 records journaled last and a filter of the keys that window displaced.
A record whose key that filter may hold fences the read, so a false match in the filter never leaves a trial record unwritten.
The vendor-base reducer keeps the key of the branch's newest vendor base trial record, so a request journals an exposure only when it changed.
The first-task reducer answers whether the active branch holds a user message, a turn a person started or a first-task reflection, so a resumed session in the memory arm reflects on no later prompt.
These readers do not walk pre-cut entries on a partial resume.
A missing-history fence loads full history and retries only the pure read, before a claim or other effect.
Every other host uses the same reducers over full history.
Every Legion custom type but `experiments` declares the carry rule `none` on a host that takes the reducers, and on any other host with carry rules, where the extension keeps full-history admission, including the retired `legion-watched-workflows` notice and `legion-controller-records-reread` re-read, so their old bodies are not copied into new records; `experiments` entries stay in records.
`packages/pi-envoy/extensions/session-reducer-copies-omp.test.ts` runs both real plugins as independent and hard-linked bundles on the reducer host, checking that each later copy hands the host the first copy's objects and nonempty canonical reads from both copies.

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
bun run typecheck
bunx biome check extensions/ src/ preload/
```

The real-binary tests (`extensions/*-omp.test.ts`) skip unless `LEGION_TEST_OMP` names an Oh My Pi
binary and `LEGION_TEST_NATS_URL` a NATS server, except on GitHub Actions, where they never skip:

```sh
LEGION_TEST_OMP=<omp> LEGION_TEST_NATS_URL=<nats> bun test ./extensions/*-omp.test.ts
```
