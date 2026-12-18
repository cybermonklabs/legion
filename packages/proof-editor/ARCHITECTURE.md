# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor, on Milkdown, ProseMirror and Yjs.
The Dispatch web app draws and edits documents with it, and the server's Go document parser is tested against how it reads them.
Part of `src/` is copied, from the `sjawhar/proof-sdk` fork and from micromark (`docs/copied-files.md`); the rest is legion's own.
`AGENTS.md` says how to work in it.

## Entries

`package.json`'s `exports` splits the package so that a host loads only what a view needs:

- The editor (`.`): editing, with marks, typed blocks and collaboration.

- The display view (`./display`): draws a shown document with no editor and no collaboration library.

- The live transport (`./transport`): the Yjs document, the Hocuspocus connection and the unsent edits, a chunk that loads with the first document that connects.

- The store of unsent edits alone (`./pending-store`), with no Yjs, which the web app's Inbox line reads.

- The promises over IndexedDB's requests and transactions (`./indexed-db`), which the store of unsent edits and the web app's kept upload files share.

- The headless engine (`./headless`): parse and serialize with no DOM, for the web app's Markdown rendering and the Go parser's fixture generator.

- The math view (`./math`): draws a formula, and loads KaTeX on its first use.

- The undo history of a native text box (`./textarea-history`), which the web app's textareas keep in place of the browser's: prosemirror-history over a state that mirrors the box's text, and the key rule by which both a box and the editor read Undo and Redo.
  It loads neither prosemirror-view nor Milkdown nor Yjs, which `.` loads, so a textarea takes it with no editor and no collaboration library.

- Smaller entries, each for one need: `./roots` loads no library, `./testing` serves a host's tests, and `./sync-wire` is JavaScript, since the browser suite's Node strips no types under `node_modules`.

## Invariants

- Edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs; put new behaviour in a module of legion's own that the copy imports.
  `bun run check:copies` holds each copy to its recorded difference from its source.

- The live editor and the headless engine take their remark plugins from one list (`src/remark-plugins.ts`), so a body reads alike wherever it is parsed.

- The Go parser's fixtures (`packages/envoy/internal/dispatch/pmdoc/gen`) are made with the headless engine, so the server reads a document as the browser does; a bound both enforce changes on both sides (`AGENTS.md`).

- The typed-block grammar's types come from `@legion/contracts`, whose `schemas/block-schema.schema.json` the server shares; the editor declares none of its own.

- Every build reads the math nodes, and a build creates them only where the block manifest it was built with says they are created (`src/creatable.ts`), not the manifest of the server that answers it, so a release's two builds read each other's documents.

- A document that holds a formula is written as Go's writer writes it: the same decimal references at mark and cell edges, the same attention references and markers for strong, emphasis and strikethrough, and the first of the same candidate writings, tried in the same order, that reads back under both readers.

- A module that acts when it loads joins `sideEffects` in `package.json`: a bundler drops every other module a page does not reach.

- The web app reaches the editor stack only through this package's `exports`, writes no class into the editor's DOM, and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

## Decisions

- `src/` imports the fork as `proof-sdk-upstream/src/…`, from the committed tarball `proof-sdk-<commit>.tgz`, whose `exports` give Bun and Vite the sources and tsc generated declarations, since the sources do not type-check.
  An import the tarball does not export yet means repacking it (`docs/upstream.md`).

- A fix to the editor's or a parser's dependency is a patch in the root `patchedDependencies`, named in `docs/upstream.md` with the rows that fail without it.

- The attention writing of a document that holds a formula plans each delimiter run on the writer's tree and then checks each affected textblock's writing whole (`src/fused-delimiter-runs.ts`, `src/attention-readback.ts`), since pairing across a reference can undo a repair that looks right run by run.
  The rules of a character beside a run are kept apart from both, in a module that reads no tree and keeps no state (`src/attention-rules.ts`), so the planner and the readback judge alike.

- No path deletes an unsent edit the page cannot send: a row that no longer fits the document is marked parked, a row of a removed document and a row below the document's count of deletes are kept as they are, and only the person's Discard, an acknowledgement or an applied restore deletes a row (`src/pending-edits.ts`).
  Rows are keyed by the document's id behind `"\u0001"`, out of the reach of an older build's tab, which deletes rows in `[id] .. [id, []]`; this build reads both forms.
  A row records the count of the document's deletes and the signed-in login, and a row of another login is neither restored nor counted.
  A store keeps the count it reports after every stored and acknowledged row in memory (`src/pending-count.ts`), from one read of the document's rows, and changes it with its own records and clears, so a keystroke reads no row.
  It reads the rows again where it cannot follow a change: its drop or park, a write it refused, an admission, and a write another store makes, which makes this tab's other stores of the document let go of their counts as it is asked for, and tells them, and other tabs on the `dispatch-pending-edits` broadcast channel, once every write then in flight for the document has settled (`src/pending-notices.ts`).
  A tab of an earlier build (v36.7.0, v37.0.0) tells no tab of its writes: while the last read held a row of its form, every tally reads the rows again, and a row such a tab adds to a document that held none is counted from the next admission.

## Build and deploy

There is no build step: `exports` serves `src/*.ts`, which Bun runs and Vite bundles into the web app.
The package is private; `docs/upstream.md` says how to move the fork pin.

## Where to start

- `src/lib.ts`: the editor and its handle.

- `docs/copied-files.md`: which files are copies.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package and what it serves:

- `.dispatch/architecture/proof-editor.md`: the document editor.

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-pmdoc.md`: the Go document schema.
