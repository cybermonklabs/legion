# Pi Envoy

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads:
the Envoy tools, delivery of the session's messages from the Envoy listener, a `dispatch` command that forwards to `@sjawhar/pi-dispatch`'s, and the context it adds to model requests.
`ARCHITECTURE.md` holds the plugin's design: its parts, the invariants its state, its cards and a person's turn keep, the decisions behind them, and how it is built and released.
`README.md` describes how each part behaves and has the commands and the development install.

## Rules

- After each await, a reconcile pass, and any branch that spends a person's delivery attempt, reads `sessionOpen` again (`src/registration-state.ts`): the session can change at any await.

- Do not alter `~/.omp` from this package.
