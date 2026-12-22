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
  The page keeps its rows in an IndexedDB database of its own, `dispatch-pending-rows`, which no build before lists in typed blocks opens, so a reload onto such a build's page during a rollback never restores an edit that page cannot read.
  It still reads that build's database, `dispatch-pending-edits`, at version 1, and sends that page's rows as its own; there it adds no row and no key form and raises no version, and changes a row only as that page does: it deletes a row the server acknowledged or the person discarded, and marks a refused row parked in that page's form.
  A row parked at a refusal because creation of the document's first widened content was held names what held it (`held`), in `dispatch-pending-rows` alone; the page does not send it again when the hold lifts.
  Rows are keyed by the document's id behind `"\u0001"`, out of the reach of an older build's tab, which deletes rows in `[id] .. [id, []]`; this build reads both forms.
  A row records the count of the document's deletes and the signed-in login, and a row of another login is neither restored nor counted.
  A store keeps the count it reports after every stored and acknowledged row in memory (`src/pending-count.ts`), from one read of the document's rows, and changes it with its own records and clears, so a keystroke reads no row.
  It reads the rows again where it cannot follow a change: its drop or park, a write it refused, an admission, and a write another store makes, which makes this tab's other stores of the document let go of their counts as it is asked for, and tells them, and other tabs on the `dispatch-pending-edits` broadcast channel, once every write then in flight for the document has settled (`src/pending-notices.ts`).
  A tab of an earlier build (v36.7.0, v37.0.0) tells no tab of its writes: while the last read held a row of its form, every tally reads the rows again, and a row such a tab adds to a document that held none is counted from the next admission.

- A block holding a content shape the page may not create is read wherever a document is read and created nowhere.
  Where the page may create it, as a requirement, a check, a plan task and a reading may hold any block a decision holds (`typedBlockContent` in `src/block-schema.ts`), it gives a document whose content holds none its first only while the creation hold allows it, and a document that already holds such content takes more.

- The creation hold is each document connection's own state (`src/creation-hold.ts`), which loads no editor library: `none` before any admission, then the word of the connection's latest admission.
  The transport takes the word only from the stateless message right after Authenticated (`DOCUMENT_CREATION_MESSAGE_PREFIX`); any other frame there means a process of the previous release admitted the page, which holds creation by the roll, and a later word is another peer's broadcast, which decides nothing.
  The state stays while the socket is closed or waits for admission, and a word that cannot be read is `unread`, which holds creation.
  A refusal whose payload names the hold (`{"items", "held"}`) holds creation with what it names, and the refused row is parked with it; on a socket admitted with no word, a refusal of an edit that gives the document its first widened content is kept as held by the roll.

- While the state is not `allowed`, the editor declines its own edits that would give the document its first widened content and keeps every character the person typed or pasted, as plain text (`src/creation-hold-editor.ts`).
  An input rule (`- `, `1. `, `- [ ] `, `> `, `---`, `# `, a code fence) makes no transaction, so the typed characters stay; a plain-text paste goes in line by line, its list markers kept, and an HTML paste or a drop as one paragraph for each list item, heading, quote and code line; a list command, an Insert menu choice or a table changes nothing.
  It judges a transaction by the manifest's own content rule, as pmdoc's `ContentSince` does, and lets through every transaction that is the shared document's own, so another writer's list lands and a shared Undo or Redo goes to the room, which judges it.
  It tells the host of each decline once (`EditorCreationHold.onDeclined`), and the web app's status corner says what holds creation.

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
