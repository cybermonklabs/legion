# Pi Envoy

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads:
the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, the context it adds to model requests, and AskGate.
`ARCHITECTURE.md` holds the plugin's components, its dependency rules, the paths that its state, its cards and a person's turn go through, and the principles that apply to it alone.
`README.md` describes how each part behaves and has the commands and the development install.

## Rules

- After each await, a reconcile pass, and any branch that spends a person's delivery attempt, reads `sessionOpen` again (`src/registration-state.ts`): the session can change at any await.

- Do not alter `~/.omp` from this package.
