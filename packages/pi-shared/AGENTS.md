# Pi Shared

`@legion/pi-shared` is a private workspace package, never published, that both Oh My Pi plugins compile in: `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`.
`ARCHITECTURE.md` holds its design: its parts, the interface between the two plugins, and the invariants both plugins keep, with their reasons.

## Rules

- Resolve the interface with `envoyPluginInterface()` at each use, and never cache it at module scope: each plugin bundles its own copy of this module.

- Session reducer declarations live in the interface's `sessionReducers` map.
  The first copy registers each id with the host; later factories and same-interface bundles register it no more and read through that exact object.
  Keep managers and reducer state in the host: each read supplies its own session manager, and no declaration closes over an extension instance.

- Any change to the shape of `EnvoyPluginInterface`, or to what either side reads from it, bumps `ENVOY_PLUGIN_INTERFACE_VERSION`, and `packages/daemon/internal/daemon/promptreferences_omp_test.go`, which spells the number, changes in the same commit.

- Renaming `ENVOY_PLUGIN_INTERFACE_KEY`, `LEGION_PLUGIN_LOADED_KEY` or `LEGACY_LEGION_LOADED_KEY` is a daemon change too:
  the daemon's load probe (`packages/daemon/internal/daemon/probe.mjs`) reads them by their `Symbol.for` strings.
