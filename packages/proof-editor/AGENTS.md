# @legion/proof-editor

Dispatch's document editor: the Milkdown/ProseMirror entry point (`src/lib.ts`), the DOM-free parse and serialize engine (`src/lib-headless.ts`), the typed-block grammar and block ids.
Its consumers are `packages/dispatch` and the pmdoc fixture generator.
There is no build step: `exports` serves `src/*.ts`, which Bun runs and Vite compiles.
`docs/copied-files.md` says which files are copies and how they may change;
`docs/upstream.md` says how the fork's modules are pinned and resolved, and which dependency patches keep the markdown parsers linear.

## Rules

- Most of `src/` is copied from the `sjawhar/proof-sdk` fork:
  edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs;
  put new behaviour in a module of legion's own that the copy imports.

- A new file of legion's own joins the names the first override of the root `biome.json` excludes, so that Biome checks it.

- `src/` imports the fork's modules as `proof-sdk-upstream/src/…`, and no TypeScript program may open those sources:
  tsc reads the generated `upstream/` declarations, which are never edited by hand.

- Bumping a package that one of the root `package.json`'s `patchedDependencies` patches means redoing its patch;
  a new micromark must also keep the tokenizer's `_closeFlow` and `resolveAll`, which `src/directive-container.ts` relies on.

- `maxBlockNesting` in `src/block-nesting.ts` equals `maxNesting` in `packages/envoy/internal/dispatch/pmdoc/nesting.go`; change both together.

## Tools run by hand

- `bun run lint`, run in `packages/proof-editor`, checks the package with Biome (`bunx biome check .`, the package script).
  No CI step runs this script.
  The lint job's step "Check the whole tree with Biome" checks the same files with the root `biome.json`.

- `bun run parity-fuzz`, run in `packages/proof-editor`, compares this package's markdown engine with the unpatched packages, which are its oracle.
  The four patched dependencies must give the same HTML and mdast tree as the unpatched packages.
  Go's `pmdoc.Parse` and `pmdoc.ParseForWrite` must both refuse each document whose reading the block-nesting bound changes.
  `--documents <n>` is how many documents the mixed family generates (default 52,000).
  `--deep <n>` is how many documents the deep family generates (default 8,000).
  `--lazy <n>` is how many documents the lazy family generates (default 12,000).
  `--seed <n>` is the first seed (default 1).
  `--oracle <dir>` is where the unpatched packages live (default `proof-editor-parity-oracle` under `$TMPDIR`).
  `--phase patches|all` picks how far the run goes (default `all`).
  `--phase patches` stops after the patch comparison and leaves the bound uninstalled, for a run against a mutated dependency tree.
  `--keep` leaves the Go inputs on disk.
  It needs `go` on the `PATH`, because it builds pmdoc's test binary to put to Go each document whose reading the bound changes.
  It needs a network to install the unpatched packages under the oracle directory, unless a tree at the same versions is already there.
  It needs `curl` and a network to download the CommonMark examples into `$TMPDIR`, unless an earlier run left them there.
