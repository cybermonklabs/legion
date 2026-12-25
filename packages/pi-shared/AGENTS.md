# Pi Shared

`@legion/pi-shared` is a private workspace package, never published, that both Oh My Pi plugins compile in: `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`.
`ARCHITECTURE.md` holds its design: its parts, the interface between the two plugins, and the invariants both plugins keep, with their reasons.

## Rules

- Resolve the interface at each use and never cache it at module scope.
  Each plugin bundles its own copy of this module.

- Bump `ENVOY_PLUGIN_INTERFACE_VERSION` when the shape of `EnvoyPluginInterface` or what either side reads from it changes.

- Renaming `ENVOY_PLUGIN_INTERFACE_KEY`, `LEGION_PLUGIN_LOADED_KEY` or `LEGACY_LEGION_LOADED_KEY` is a daemon change too:
  the daemon's load probe (`packages/daemon/internal/daemon/probe.mjs`) reads them by their `Symbol.for` strings.
