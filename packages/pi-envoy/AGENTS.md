# Pi Envoy

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads:
the Envoy tools, delivery of the session's messages from the Envoy listener, a `dispatch` command that forwards to `@sjawhar/pi-dispatch`'s, and the context it adds to model requests.
See [ARCHITECTURE.md](ARCHITECTURE.md) for the plugin's design, including its session, registration and delivery invariants.
`README.md` describes how each part behaves and has the commands and the development install.

## Rules

- Do not alter `~/.omp` from this package.
