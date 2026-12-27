# Pi Legion

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`;
outside a Legion pane or the operator's controller its entry gives the session only Legion's own skills,
and the vendor base prompt when `LEGION_VENDOR_BASE` names its module.
`ARCHITECTURE.md` holds the plugin's design: its parts, what it takes from `@legion/pi-shared`, how it reaches the Envoy plugin, the invariants and decisions with their reasons, and how it is built and released.
`README.md` describes the install and the release, and has the commands.

## Rules

- Do not alter `~/.omp` from this package.
