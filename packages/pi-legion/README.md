# Pi Legion Extension

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`
(`packages/pi-envoy`).

## Installing all three into the daemon's profile

The Legion daemon's boot gate (`packages/daemon/internal/daemon/bootgate.go`) refuses to start
unless the Oh My Pi a pane will run loads this plugin at the daemon's contract (the
`legion.daemonApiVersion` its pack wrote into the installed `package.json`, which must be the
number on the first line of the daemon's `legion version --contracts`) and loads
`@sjawhar/pi-envoy` with it and `@sjawhar/pi-dispatch` for the Dispatch skills, so all three go into the Oh My Pi profile the daemon's panes use:

```sh
omp plugin install @sjawhar/pi-dispatch && omp plugin install @sjawhar/pi-envoy && omp plugin install @sjawhar/pi-legion
```

Install Pi Dispatch first so `dispatch` stays available when Pi Envoy starts forwarding commands to it.
The three plugins have separate version lines, and the gate refuses a set whose interface versions
differ, so upgrade them together. A daemon on the Kubernetes runtime needs no install on the daemon
host for its pods: the worker image carries all three, packed from the same checkout as the `legion`
binary, at `/opt/legion/pi-envoy`, `/opt/legion/pi-legion` and `/opt/legion/pi-dispatch`, and a pod loads each by path as an
explicit extension, linked into no profile (`packages/daemon/docker/worker.Dockerfile`). The
operator's own machine, where `legion controller start` runs the
controller, installs all three the same way as the daemon's profile.

## Published package

Released installs come from npm as `@sjawhar/pi-legion`. The tarball ships `dist/legion.js`, which
bundles every dependency except the Oh My Pi host packages (`@legion/pi-shared`, `@legion/contracts`
and `@legion/envoy-client` are inlined), `dist/THIRD_PARTY_NOTICES`, the Legion skills staged at
`dist/skills` from the role skill catalog, the pinned community packages under `node_modules/`, and
the task agents in one canonical `agents/` directory.

The manifest names no `omp.skills`, because Oh My Pi gives every session each skill such a
directory holds.
`legion.skills: ["dist/skills"]` tells the boot gate where the rebuilt Legion skills ship.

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
the pinned Oh My Pi (`LEGION_TEST_OMP`).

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
