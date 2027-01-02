# Pi Dispatch architecture

`@sjawhar/pi-dispatch` is Dispatch for Oh My Pi: the `dispatch` command on `PATH` and the Dispatch skills.
A pod loads the copy the worker image carries at `/opt/legion/pi-dispatch`, and a daemon-installed plugin generation installs it beside pi-envoy and pi-legion; `@sjawhar/pi-envoy`'s `bin/dispatch` forwards to its `bin/dispatch`.
`@sjawhar/pi-envoy` ships its own `bin/dispatch` forwarder and its own skills.
The two plugins share `asd-ste100` and `plain-words`.
`README.md` says what it ships and has the commands.

## Parts

- The `dispatch` command: `bin/dispatch` runs `dist/dispatch.js`, a bundle of `packages/envoy-client/bin/dispatch.ts` built by `@legion/dispatch-client`.
  The plugin bundles no Envoy client of its own: the bundle holds only what the command imports.

- The extension: its one job is to put the plugin's `bin/` first on the session's `PATH`.

- The skills: the skills of `skills/` whose front matter names `pi-dispatch` (`skills/AGENTS.md`).

## Invariants

- The extension writes `PATH` in its factory, never when its module loads.
  Oh My Pi imports every plugin's extension module at once and then calls the factories one at a time, and pi-envoy puts its own `bin/` on `PATH` when its module loads, so only a write in the factory comes after pi-envoy's.
  The host reads the environment for the session's shell after it binds the plugins.

- A `PATH` entry whose real path is the plugin's `bin/` appears once, first.

- The plugin's `dispatch` takes the session's identity (`DISPATCH_HOST`, `DISPATCH_SESSION_ID`, `ENVOY_CONFIG_FILE`) from the environment pi-envoy's extension sets, so the plugin needs pi-envoy in the same session.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs it: it builds `dist/extension.js` and `dist/dispatch.js`, writes `dist/THIRD_PARTY_NOTICES` from both bundles' inputs, and stages the skills into `dist/skills`.
The committed manifest names the source entry, `src/extension.ts`, and the prepack refuses to pack it: each pack first rewrites `omp.extensions` to `["dist/extension.js"]` in a tree it discards.
The Dispatch merge bot's Bazel targets run the command from `//packages/dispatch-client:dispatch_cli_bundle`; `//plugins/pi-dispatch:dispatch_cli_bundle` is an alias to it.
The package has its own version line, `pi-dispatch-v<version>` tags and changelog fragments under `.changes/`.

## Where to start

- `src/extension.ts`

## Component notes

- `.dispatch/architecture/pi-dispatch.md` at the repository root: the Oh My Pi Dispatch plugin.
