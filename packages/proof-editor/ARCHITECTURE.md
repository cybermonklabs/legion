# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor.
`AGENTS.md` says how to work in it.

## Modules

- `src/lib.ts`: the Milkdown/ProseMirror entry point.

- `src/display.ts`: the collab-free display entry.

- `src/transport.ts`: the document's live connection and its store of unsent edits.

- `src/lib-headless.ts`: the DOM-free parse and serialize engine, which `exports` serves as `@legion/proof-editor/headless`.

- `src/html-flow-reading.ts`: source and scratch readings through the live engine distinguish a whole HTML block from a genuinely inline atom without adding a document field.

- `src/html-atom-facts.ts`: session-only occurrence facts across parsing, clipboard fitting, edits and Yjs.
  `src/history-fact-links.ts` reads local native-history links; `src/sync-view-hooks.ts` shares completed mapping notifications with the outliner.
  `src/shared-history-items.ts` holds the shared Undo manager's history-item observers; `src/shared-undo.ts` notifies them and forgets them at its final release.
  `src/stack-item-fold.ts` folds a later Yjs transaction into an existing shared Undo item, for table repair and for a local history correction.
  The clipboard's opaque correlation envelope refers to in-memory snapshots, not serialized document provenance.

- `src/html-flow-boundary.ts` and `src/html-flow-composition.ts`: local input and history corrections preserve sibling words and HTML-only paragraphs.
  The public editor handle owns native composition settlement, including the final DOM read and empty-preparation cleanup, before a host redraws or destroys its editor.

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
