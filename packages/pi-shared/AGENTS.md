# Pi Shared

`@legion/pi-shared` is a private workspace package, never published, that two of the Oh My Pi plugins compile in: `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`.
`ARCHITECTURE.md` holds its design: its parts, the interface between the two plugins, and the invariants both plugins keep, with their reasons.

## Rules

- Resolve the interface with `envoyPluginInterface()` at each use, and never cache it at module scope: each plugin bundles its own copy of this module.

- Session reducer declarations live in the interface's `sessionReducers` map.
  The first copy registers each id with the host; later factories and same-interface bundles register it no more and read through that exact object.
  Keep managers and reducer state in the host: each read supplies its own session manager, and no declaration closes over an extension instance.
  The one exception is a host without session reducers (upstream Oh My Pi, older builds, the test stand-ins), which keeps no reducer state: there `readReducer` keeps one fold per reducer over the entry arrays it last folded, and folds from `init()` again on any change it cannot show is an append, so a reader on that host still walks only the entries the session gained.

- Any change to the shape of `EnvoyPluginInterface`, or to what either side reads from it, bumps `ENVOY_PLUGIN_INTERFACE_VERSION`, and `packages/daemon/internal/daemon/promptreferences_omp_test.go`, which spells the number, changes in the same commit.

- Renaming `ENVOY_PLUGIN_INTERFACE_KEY`, `LEGION_PLUGIN_LOADED_KEY` or `LEGACY_LEGION_LOADED_KEY` is a daemon change too:
  the daemon's load probe (`packages/daemon/internal/daemon/probe.mjs`) reads them by their `Symbol.for` strings.
