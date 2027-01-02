# Pi Dispatch architecture

`@sjawhar/pi-dispatch` is Dispatch for Oh My Pi: the `dispatch` command on `PATH` and the Dispatch skills.
It is not on npm, no installer installs it, and no pod loads the copy the worker image carries at `/opt/legion/pi-dispatch`.
`@sjawhar/pi-envoy` ships its own `dispatch` and the same skills.
`README.md` says what it ships and has the commands.

## Parts

- The `dispatch` command: `bin/dispatch` runs `dist/dispatch.js`, a bundle of `packages/envoy-client/bin/dispatch.ts` built by `@legion/dispatch-client`.
  The plugin bundles no Envoy client of its own: the bundle holds only what the command imports.

- The extension: it puts the plugin's `bin/` first on the session's `PATH`.
  When `@sjawhar/pi-envoy` is not installed beside it, the extension takes the plugin's `bin/` off `PATH` and refuses to load with an error that names `@sjawhar/pi-envoy`.
  Beside it means the directory `../pi-envoy` of the plugin's root, or a `@sjawhar/pi-envoy` that Node resolution finds from the plugin's root.

- The skills: the skills of `skills/` whose front matter names `pi-dispatch` (`skills/AGENTS.md`).

## Invariants

- The extension writes `PATH` in its factory, never when its module loads.
  Oh My Pi imports every plugin's extension module at once and then calls the factories one at a time, and pi-envoy puts its own `bin/` on `PATH` when its module loads, so only a write in the factory comes after pi-envoy's.
  The host reads the environment for the session's shell after it binds the plugins.

- A `PATH` entry whose real path is the plugin's `bin/` appears once, first.

- The plugin's `dispatch` takes the session's identity (`DISPATCH_HOST`, `DISPATCH_SESSION_ID`, `ENVOY_CONFIG_FILE`) from the environment pi-envoy's extension sets, so the plugin needs pi-envoy in the same session.
  Without pi-envoy, the plugin puts no `dispatch` on `PATH`.

## Build and deploy

`scripts/pi-plugin-prepack.sh` packs it: it builds `dist/extension.js` and `dist/dispatch.js`, writes `dist/THIRD_PARTY_NOTICES` from both bundles' inputs, and stages the skills into `dist/skills`.
The committed manifest names the source entry, `src/extension.ts`, and the prepack refuses to pack it: each pack first rewrites `omp.extensions` to `["dist/extension.js"]` in a tree it discards.
The Dispatch merge bot's Bazel targets run the command from `//packages/dispatch-client:dispatch_cli_bundle`; `//plugins/pi-dispatch:dispatch_cli_bundle` is an alias to it.
The package has its own version line, `pi-dispatch-v<version>` tags and changelog fragments under `.changes/`.

## Where to start

- `src/extension.ts`

## Component notes

- `.dispatch/architecture/pi-dispatch.md` at the repository root: the Oh My Pi Dispatch plugin.
