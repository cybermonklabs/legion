# Pi Legion Extension

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`
(`packages/pi-envoy`). It carries one extension entry, `extensions/legion.ts`: the Legion
lifecycle, which boots a root architect or a phase worker from the daemon's pane environment
(`LEGION_TREE`/`LEGION_ROLE`), registers the controller (`LEGION_CONTROLLER`), registers the
`legion` tool, whose operations mint their own daemon grants in-process, and holds the phase a
worker is in open until its `handoff_complete`. A session without that environment gets nothing from
it. The Envoy messaging and Dispatch tools every session uses are `@sjawhar/pi-envoy`'s, and this
plugin reaches them through the in-process interface that package publishes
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

Both plugins release from one commit, with the same version, and the gate refuses a pair whose
interface versions differ, so upgrade them together. A daemon on the Kubernetes runtime needs no
install on the daemon host for its pods: the worker image carries both, packed from the same
checkout as the `legion` binary, at `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`, and
installs each into its `legion` profile (`packages/daemon/docker/worker.Dockerfile`,
`docs/kubernetes.md`). The operator's own machine, where `legion controller start` runs the
controller, installs both the same way.

## Published package

Released installs come from npm as `@sjawhar/pi-legion`. The tarball ships `dist/legion.js`, which
bundles every dependency except the Oh My Pi host packages (`@legion/pi-shared`, `@legion/contracts`
and `@legion/envoy-client` are inlined), `dist/THIRD_PARTY_NOTICES`, the six Legion skills staged at
`dist/skills` (`legion-architect`, `legion-controller`, `legion-oracle`, `legion-retro`,
`legion-worker`, `simplify-settled-diff`;
the manifest's `omp.skills: ["dist/skills"]` is what lets Oh My Pi discover them), and `agents/`,
the task agents Legion's prompts and skills dispatch (`oracle`; the reviewer's pair
`thermonuclear-deep-review` and `thermonuclear-code-quality`; `deep-worker`; the architect's
`design-outsider`, which reads no file of the repository, and `goal-red-team`, which judges a
change against its issue's goal and requirements; the planner's
`plan-gap-analyst` and `plan-reviewer`, which an architect may also run on a spec, `plan-reviewer`
checking each of its factual claims), each
declaring its model as a role the operator maps (`docs/kubernetes.md`, "Model roles"). The Dispatch
and Envoy skills, the text skills and the secrets broker's client (`agent-secrets`, `asd-ste100`,
`dispatch`, `dispatch-first`, `dispatch-writing-specs`, `envoy`, `outside-message` and
`plain-words`) ship in `@sjawhar/pi-envoy`; a link from a Legion skill into one of them is written
`skill://dispatch/...`, which resolves by name once both are installed.

The tarball also ships `preload/not-dumpable.ts`, which a microVM pod's `legion worker-shim` names
in its agent's `BUN_OPTIONS` (`--preload=/opt/legion/pi-legion/preload/not-dumpable.ts`) beside
its own pid in `LEGION_NOT_DUMPABLE_PARENT`: Bun runs it in Oh My Pi's process before Oh My Pi's
own code, it makes that process alone not dumpable (`prctl(PR_SET_DUMPABLE, 0)`), and every
process that loads it drops its own `--preload` word from `BUN_OPTIONS`, keeping the others, and
drops `LEGION_NOT_DUMPABLE_PARENT`, from `process.env` and the C environment alike. Its header
says why; `test/not-dumpable-preload.test.ts` runs it, on the pinned Oh My Pi too.

`scripts/pi-plugin-prepack.sh` at the repository root is both plugins' `prepack`: it builds the one
entry, writes the notices, stages this package's partition of `skills/`, and takes group and other
write from every path the pack ships (each `files` entry, the manifest and the root's README and
licence files), so the tarball's modes do not depend on the packer's umask. It refuses to pack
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

## Session history on resume

The extension registers its phase-stall and workspace-notice reducers synchronously at factory load on hosts with `registerSessionReducer`.
The first copy registers each id once per process and stores the registered object on interface version 10 in `@legion/pi-shared`.
Later factory bindings and same-interface copies, including independent bundles, register no duplicate reducer or carry rule and read through the first copy's objects with their own session managers.
A copy that finds another interface version declares nothing; the existing interface refusal still decides whether a Legion pane may run.
The host's owner and digest checks remain unchanged, including full-history admission for a later copy that registered no reducer.
The stall reducer reads the branch's newest record this build understands, with legacy-state normalization and the existing report fields.
The notice reducer keeps notice ids on the active branch, so recovery that leaves a copy on an abandoned branch still resends the current process's notice.
Neither reader walks pre-cut entries on a partial resume.
A missing-history fence loads full history and retries only the pure read, before a claim or other effect.
Older hosts use the same reducers over full history.
All Legion custom types declare the carry rule `none` only when the host supports reducers.
`packages/pi-envoy/extensions/session-reducer-copies-omp.test.ts` runs both real plugins as independent and hard-linked bundles on the reducer host, checking one registration per id and nonempty canonical reads from both copies.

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
