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

- The undo history of a native text box (`./textarea-history`), which the web app's textareas keep in place of the browser's: prosemirror-history over a state that mirrors the box's text, and the key rule by which both a box and the editor read Undo and Redo.
  It loads neither prosemirror-view nor Milkdown nor Yjs, which `.` loads, so a textarea takes it with no editor and no collaboration library.

- Smaller entries, each for one need: `./roots` loads no library, `./testing` serves a host's tests, and `./sync-wire` is JavaScript, since the browser suite's Node strips no types under `node_modules`.

## Invariants

- Edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs; put new behaviour in a module of legion's own that the copy imports.
  `bun run check:copies` holds each copy to its recorded difference from its source.

- The live editor and the headless engine take their remark plugins from one list (`src/remark-plugins.ts`), so a body reads alike wherever it is parsed.

- The Go parser's fixtures (`packages/envoy/internal/dispatch/pmdoc/gen`) are made with the headless engine, so the server reads a document as the browser does; a bound both enforce changes on both sides (`AGENTS.md`).

- The typed-block grammar's types come from `@legion/contracts`, whose `schemas/block-schema.schema.json` the server shares; the editor declares none of its own.

- A module that acts when it loads joins `sideEffects` in `package.json`: a bundler drops every other module a page does not reach.

- The web app reaches the editor stack only through this package's `exports`, writes no class into the editor's DOM, and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

## Decisions

- `src/` imports the fork as `proof-sdk-upstream/src/…`, from the committed tarball `proof-sdk-<commit>.tgz`, whose `exports` give Bun and Vite the sources and tsc generated declarations, since the sources do not type-check.
  An import the tarball does not export yet means repacking it (`docs/upstream.md`).

- A fix to the editor's or a parser's dependency is a patch in the root `patchedDependencies`, named in `docs/upstream.md` with the rows that fail without it.

- No path deletes an unsent edit the page cannot send: a row that no longer fits the document is marked parked, a row of a removed document and a row below the document's count of deletes are kept as they are, and only the person's Discard, an acknowledgement or an applied restore deletes a row (`src/pending-edits.ts`).
  Rows are keyed by the document's id behind `"\u0001"`, out of the reach of an older build's tab, which deletes rows in `[id] .. [id, []]`; this build reads both forms.
  A row records the count of the document's deletes and the signed-in login, and a row of another login is neither restored nor counted.
  A store keeps the count it reports after every stored and acknowledged row in memory (`src/pending-count.ts`), from one read of the document's rows, and changes it with its own records and clears, so a keystroke reads no row.
  It reads the rows again where it cannot follow a change: its drop or park, a write it refused, an admission, and a write another store makes, which makes this tab's other stores of the document let go of their counts as it is asked for, and tells them, and other tabs on the `dispatch-pending-edits` broadcast channel, once every write then in flight for the document has settled (`src/pending-notices.ts`).
  A tab of an earlier build (v36.7.0, v37.0.0) tells no tab of its writes: while the last read held a row of its form, every tally reads the rows again, and a row such a tab adds to a document that held none is counted from the next admission.
  A writable admission's restore parks, unapplied and unsent, a row after which the document would lack a block holding a content shape the page reads and may not create (`heldBlocks`, `src/held-blocks.ts`): the server judges what the page sends by the page's version, so a row a page wrote before the shape reached it would erase the shape.

- A content shape the manifest reads and does not create (`content_versions`) is read wherever a document is read and created nowhere (`src/content-shapes.ts`).
  The editor, its writes and the restore of unsent edits tell a block holding one by one rule (`src/content-shape-entries.ts`).
  Only a node type's `validContent` takes the wider rule, so the shared document's binding builds the block; its `contentMatch` keeps the type's own rule, so no command, input rule, paste, drop from outside the editor or Markdown build makes one, and an editable `setMarkdown` of one throws an `UncreatableShapeError`.
  A drag that copies inside one editor drops the view's own slice unparsed, so it can copy a block holding such a shape; the server's held rule takes that copy, since the document already holds the shape.
  A read that is no write keeps such a block typed; a paste, a write, draws it as its lines.

- Inside a block holding such a shape the live editor applies only text typed or pasted within one text block, marks, attributes and a type-keeping `setNodeMarkup`, and while the shape is not creatable it declines an edit that removes the block whole, since the server would refuse its Undo as creation (`src/declined-edits.ts`).
  The editor reports each declined deletion or move to its host once, and each local edit after it, so the host shows why until the person's next edit.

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
