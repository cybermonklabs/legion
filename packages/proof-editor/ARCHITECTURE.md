# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor.
`AGENTS.md` says how to work in it.

## Modules

- `src/lib.ts`: the Milkdown/ProseMirror entry point.

- `src/display.ts`: the collab-free display entry.

- `src/transport.ts`: the document's live connection and its store of unsent edits.

- `src/lib-headless.ts`: the DOM-free browser facade, which `exports` serves as `@legion/proof-editor/headless`.
  It binds browser writes; its public API has no caller override.
  `src/lib.ts` builds an engine through this facade on the live editor's own schema and puts its parse in Milkdown's `parserCtx` and its writer in `serializerCtx`.

- `src/headless-engine.ts`: the one Markdown reader and writer, shared by the browser facade and the Go engine host.
  Its internal write requires the actual caller role, browser or server.
  Two precautions vary by role: the directive extension's inline-colon precaution in bracketed-link labels and destinations, and the escaping of an image's alt label; the reader, all other escaping and the serializer assembly stay shared.

- `src/image-alt.ts`: an image's alt label in a server write, as the server wrote it before the one engine where that label reads back as the escaped one does; a browser write escapes every label.

- `src/written-values.ts` and `src/quoted-list-spacing.ts`: serializer values and flow boundaries.
  Typed-block and footnote lines inside a tight item must not add blank lines that spread it, except where a blank line is necessary to keep two blocks apart.
  Empty list markers after tables also preserve reads by older server builds: two nested markers share one line, and a single empty bullet after a standalone table uses `-`.
  When a table requires a blank line before its next block, its item already reads spread; the writer spaces the item's other blocks the same way on its first pass.
  A list item whose first paragraph is empty writes its next block on the marker line, a paragraph included, except a sublist whose first line cannot interrupt a paragraph.
  A rule on an item's marker line uses the other character, so an adjacent list's alternate bullet cannot turn the item into a rule.
  These rules change only the writing, not the document or parser.

- `src/engine-host.ts`: the request/answer interface embedded by the Go adapter.
  Its `withoutHTMLComments` operation applies `src/raw-html.ts` to an already-stored HTML value without parsing Markdown.
  Its `tableCodePipes` operation applies `src/table-code-pipes.ts` to the document's table code spans.
  Its read places and element-budget refusals name UTF-8 offsets in the original Markdown, including the byte order mark the parser drops before counting its own positions.

- `src/display-read.ts`: the server display's recovery after a misplaced typed block, shared by both readers, and the UTF-8 offset helpers those places use.
  It rereads each top-level span with the caller's own read and shows a span refused on its own as its literal lines.
  The engine host supplies its source tracing, offset translation and element budget, and keeps its raw exception path; `src/headless-engine.ts` recovers only for a read that sets `displayMisplaced`.

- `src/block-schema.ts`: the typed-block grammar, whose shape is the one the server declares in `packages/contracts/schemas/block-schema.schema.json`; `src/editor/schema/block-ids.ts`: the block ids.

- There is no build step: `exports` serves `src/*.ts`, which Bun runs and Vite compiles, and `./sync-wire` serves plain JavaScript (`src/sync-wire.mjs`, its declarations beside it), which Node loads for the browser suite.

## Consumers

- `packages/dispatch`, the web app, which writes no class into the editor's DOM and brings each editor gap here (`packages/dispatch/ARCHITECTURE.md`).

- The Dispatch server's `packages/envoy/internal/dispatch/mdengine`, which runs the engine bundle (`src/engine-bundle.ts`) in V8 for `packages/envoy/internal/dispatch/pmdoc`'s reads and writes.

- The pmdoc fixture generator (`packages/envoy/internal/dispatch/pmdoc/gen`), which writes, with the headless engine, the fixtures and engine answers that pmdoc's Go tests read.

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
