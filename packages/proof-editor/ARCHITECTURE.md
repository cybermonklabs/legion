# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor.
`AGENTS.md` says how to work in it.

## Modules

- `src/lib.ts`: the Milkdown/ProseMirror entry point.

- `src/display.ts`: the collab-free display entry.

- `src/transport.ts`: the document's live connection and its store of unsent edits.

- `src/pending-edits.ts`: the store of unsent edits, one IndexedDB object store keyed `[artifactId, clientId, seq]`, which `exports` also serves alone as `@legion/proof-editor/pending-store`, with no Yjs.
  This build keys its rows by the document's id behind `"\u0001"` (`newFormKey`), out of the reach of an older build, which reads only `[id] .. [id, []]`, and reads both forms.
  A row records the count of the document's deletes, the signed-in login and the document; a row of another login is neither restored nor counted.
  No path deletes a row the page cannot send: one that parks is marked, and moved to the new form if it was in the old one, in one transaction (`park`); only the person's Discard (`discardPendingEdits`), an acknowledgement and an applied restore delete a row.

- `src/pending-sync.ts`: what is recorded and when a row is cleared; a read-only admission restores and drops no row.

- `src/kept-text.ts`: the text of the rows a page keeps and cannot send, one entry for each client's consecutive rows, placed by Yjs's origins.

- `src/lib-headless.ts`: the DOM-free parse and serialize engine, which `exports` serves as `@legion/proof-editor/headless`.

- `src/block-schema.ts`: the typed-block grammar, whose shape is the one the server declares in `packages/contracts/schemas/block-schema.schema.json`; `src/editor/schema/block-ids.ts`: the block ids.

- There is no build step: `exports` serves `src/*.ts`, which Bun runs and Vite compiles, and `./sync-wire` serves plain JavaScript (`src/sync-wire.mjs`, its declarations beside it), which Node loads for the browser suite.

## Consumers

- `packages/dispatch`, the web app, which writes no class into the editor's DOM and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

- The pmdoc fixture generator (`packages/envoy/internal/dispatch/pmdoc/gen`), whose fixtures, made with the headless engine, are what the Dispatch server's Go parser of the same documents (`packages/envoy/internal/dispatch/pmdoc`) is tested against.

## Dependency rules

- Most of `src/` is copied from the `sjawhar/proof-sdk` fork:
  edit a copied file only in the kinds `docs/copied-files.md` lists, and as little as the change needs;
  put new behaviour in a module of legion's own that the copy imports.

- `src/` imports the fork's modules as `proof-sdk-upstream/src/…`, and no TypeScript program may open those sources:
  each resolves through the packed tarball's `exports`, whose `types` condition gives tsc the declarations `scripts/build-upstream-tarball.ts` generated, never edited by hand, and a module the tarball does not export yet means repacking it (`docs/upstream.md`).

- `docs/upstream.md` says how the fork's modules are pinned and resolved.

## Component notes

No note in `.dispatch/architecture/` at the repository root names this package among its `paths`.
Two notes describe what it serves:

- `.dispatch/architecture/dispatch-web.md`: the web app.

- `.dispatch/architecture/dispatch-pmdoc.md`: the Go document schema.
