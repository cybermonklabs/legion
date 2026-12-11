# @legion/proof-editor

Dispatch's document editor: the Milkdown/ProseMirror entry point (`src/lib.ts`), the collab-free display entry (`src/display.ts`), the DOM-free parse and serialize engine (`src/lib-headless.ts`), the document's live connection and its store of unsent edits (`src/transport.ts`), the typed-block grammar and block ids.
Its consumers are `packages/dispatch` and the pmdoc fixture generator.
There is no build step: `exports` serves `src/*.ts`, which Bun runs and Vite compiles, and `./sync-wire` serves plain JavaScript (`src/sync-wire.mjs`, its declarations beside it), which Node loads for the browser suite.
`docs/copied-files.md` says which files are copies and how they may change;
`docs/upstream.md` says how the fork's modules are pinned and resolved, and names each editor and parser patch with the rows that fail without it.

## Rules

- Most of `src/` is copied from the `sjawhar/proof-sdk` fork:
  edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs;
  put new behaviour in a module of legion's own that the copy imports.

- Biome lints and formats every file under `packages/proof-editor/src`.

- `src/` imports the fork's modules as `proof-sdk-upstream/src/…`, and no TypeScript program may open those sources:
  each resolves through the packed tarball's `exports`, whose `types` condition gives tsc the declarations `scripts/build-upstream-tarball.ts` generated, never edited by hand, and a module the tarball does not export yet means repacking it (`docs/upstream.md`).

- Bumping a package that one of the root `package.json`'s `patchedDependencies` patches means redoing its patch;
  a new micromark must also keep the tokenizer's `_closeFlow` and `resolveAll`, which `src/directive-container.ts` relies on.

- React and the editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`) take one range each from the root `package.json`'s `catalog`, and every workspace declares them as `catalog:`:
  a bump changes the catalog alone, and a new package of the stack joins the catalog before a workspace declares it.

- `maxBlockNesting` in `src/block-nesting.ts` equals `maxNesting` in `packages/envoy/internal/dispatch/pmdoc/nesting.go`; change both together.

## Tools run by hand

- `bun run lint`, run in `packages/proof-editor`, checks the package with Biome (`bunx biome check .`, the package script).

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

- The touching-marks probe, run in `packages/proof-editor`, writes 24,058 paragraphs of touching and nested strong, emphasis and strikethrough marks from a fixed seed with Go's writer and both browser writers at the commit a scratch copy holds, and reads each back with both readers.
  `bun scripts/touching-marks-probe/gen-trees.ts <out>/trees.json` writes the paragraphs.
  `bash scripts/touching-marks-probe/run.sh writers <copy> <label> <out>` writes them at one commit, and `bash scripts/touching-marks-probe/run.sh readers <copy> <out>` reads what `bun scripts/touching-marks-probe/collect.ts <out> <label>...` gathered.
  `bun scripts/touching-marks-probe/compare.ts <out> <head> [<base>]` holds each reading to its paragraph, and exits 1 when the check fails.
  `docs/touching-marks-probe.md` says how to make the copy, what each step writes and what the check allows.
