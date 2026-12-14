# proof-editor's whole suite at #8766's head and at LINUX-3830's head

`pe-suite.sh` ran `bun run test` in `packages/proof-editor` after `bun install --frozen-lockfile
--ignore-scripts`, one builds-linux Job per commit (`archives.txt`: run, storage generation,
SHA-256). The merge queue's dispatch-ui job runs this suite; a pull request's CI does not.

- `bd820770` (#8766's head): 5,381 pass, 20 fail.
- `f33fb75c` (legion/LINUX-3830): 5,387 pass, 21 fail.

The same 20 tests fail at both commits (`<commit>/failures.txt`). The one failure only at
`f33fb75c` is `live editor setMarkdown matches every pmdoc fixture table reading`: the live editor
reads the seven corpus documents the correction changes as lists, while the committed
`fixtures.json` still holds the old readings, which the regeneration at this head replaces.
