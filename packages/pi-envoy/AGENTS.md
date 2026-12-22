# Pi Envoy

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads:
the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, and the context it adds to model requests.
`ARCHITECTURE.md` holds the plugin's design: its parts, the invariants its state, its cards and a person's turn keep, the decisions behind them, and how it is built and released.
`README.md` describes how each part behaves and has the commands and the development install.

## Rules

- After each await, a reconcile pass, and any branch that spends a person's delivery attempt, reads `sessionOpen` again (`src/registration-state.ts`): the session can change at any await.

- Run the suite with `bun run test`, one file with `bun run test:main <file>`, an `extensions/*-omp.test.ts` file with `bun test --timeout 266000 <file>`, and the lifecycle model's generated test with `bun run test:lifecycle-model`: Bun 1.4.4 reads no test timeout from `bunfig.toml`, so a bare `bun test` gives each row 5000 ms, not the scripts' 266000.

- Do not alter `~/.omp` from this package.
