# @legion/proof-editor

Dispatch's document editor.
`ARCHITECTURE.md` holds its entries and why they are separate, its consumers, and the rules that keep the code copied from the fork apart from legion's own.
`docs/copied-files.md` says which files are copies and how they may change;
`docs/upstream.md` says how the fork's modules are pinned and resolved, and names each editor and parser patch with the rows that fail without it.

## Rules

- Biome lints and formats every file under `packages/proof-editor/src`.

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

- `bun run inventories`, run in `packages/proof-editor`, writes the two inventories no checkout commits into `tests/fixtures/`, whose `.gitignore` lists them: `inline-unicode-boundaries.json`, 192 paragraphs of a strong, emphasis or strikethrough mark beside Unicode whitespace other than a space, each with its seed, and `inline-touching-edges.json`, 1,863 paragraphs of touching and nested marks.
  `tests/fixtures/inline-unicode-boundaries.ts` and `tests/fixtures/inline-touching-edges.ts` write them, each to the path it is given, and Bazel builds the same files as `//packages/proof-editor:inventories`.
  `tests/inventories.test.ts` holds each generator's output to a count and a SHA-256, so a change to what a generator writes changes them in the same change.

- `bun scripts/touching-marks-probe/gen-trees.ts <out.json>`, run in `packages/proof-editor`, writes 24,058 paragraphs of touching and nested strong, emphasis and strikethrough marks from a fixed seed.
  `gen-u0085-trees.ts` and `gen-first-set.ts` write two smaller fixed sets likewise, marks beside U+0085, U+000B or a symbol outside the Basic Multilingual Plane, and `inline-touching-edges.ts` takes 64 of its trees from them.
