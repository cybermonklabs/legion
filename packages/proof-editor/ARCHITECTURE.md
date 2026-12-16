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

- The headless engine (`./headless`): parse and serialize with no DOM, for the web app's Markdown rendering and the Go parser's fixture generator.

- Smaller entries, each for one need: `./roots` loads no library, `./testing` serves a host's tests, and `./sync-wire` is JavaScript, since the browser suite's Node strips no types under `node_modules`.

## Invariants

- Edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs; put new behaviour in a module of legion's own that the copy imports.
  `bun run check:copies` holds each copy to its recorded difference from its source.

- The live editor and the headless engine take their remark plugins from one list (`src/remark-plugins.ts`), so a body reads alike wherever it is parsed.

- The Go parser's fixtures (`packages/envoy/internal/dispatch/pmdoc/gen`) are made with the headless engine, so the server reads a document as the browser does; a bound both enforce changes on both sides (`AGENTS.md`).

- The typed-block grammar's types come from `@legion/contracts`, whose `schemas/block-schema.schema.json` the server shares; the editor declares none of its own.

- A module that acts when it loads joins `sideEffects` in `package.json`: a bundler drops every other module a page does not reach.

- The web app reaches the editor stack only through this package's `exports`, writes no class into the editor's DOM, and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

- When another writer replaces the element that holds text a page typed (a header-row delete, a Tab or Shift-Tab, a list-type replace, an API move of a list item), only that page writes the text back: it finds the new element by the replaced element's block ID and carries its own runs the other writer had not seen, never another writer's.
  So the carry rests on the server keeping a list item's block ID through a list-type replace and writing an API move of a list item as a cut and a paste (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server"); a server write that gives the item a fresh ID leaves the page no target, and its text is lost.

- The carry is one undo step of the page that typed; the deletes that keep a page's deliberate delete deleted, and the yield of a doubled header promotion, remove Yjs items by ID outside both undo histories, so neither writer's Undo brings back what they removed.

- A host counts those deletes through the reporter it passes the editor (`deliberateDeleteReporter`): the editor asks `enabled()` first and builds nothing when it is false, and a report carries only its kind and, for an alignment fallback, two lengths, never text, a block ID or a Yjs item ID.

## Decisions

- `src/` imports the fork as `proof-sdk-upstream/src/…`, from the committed tarball `proof-sdk-<commit>.tgz`, whose `exports` give Bun and Vite the sources and tsc generated declarations, since the sources do not type-check.
  An import the tarball does not export yet means repacking it (`docs/upstream.md`).

- A fix to the editor's or a parser's dependency is a patch in the root `patchedDependencies`, named in `docs/upstream.md` with the rows that fail without it.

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
