# Proof editor architecture

`@legion/proof-editor` is Dispatch's document editor.
`AGENTS.md` says how to work in it.

## Modules

- `src/lib.ts`: the Milkdown/ProseMirror entry point.

- `src/display.ts`: the collab-free display entry.

- `src/transport.ts`: the document's live connection and its store of unsent edits.

- `src/lib-headless.ts`: the DOM-free parse and serialize engine, which `exports` serves as `@legion/proof-editor/headless`.

- `src/math.ts` holds the math schemas and Markdown grammar, with creation gated by the manifest.
  `src/math-dom.ts`, served as `@legion/proof-editor/math`, draws formulas and loads `src/math-katex.ts` and KaTeX on first use.

- `src/formula-writing-setup.ts` prepares the writer of a document holding a formula before attention planning.
  It writes mark-edge and cell-edge whitespace as decimal references, which a shared edge-text pass splits off.
  It also replaces mdast-util-to-markdown's strong and emphasis handlers so they add no hexadecimal reference of their own.
  `src/math.ts` installs those handlers before the planner and readback guard wrap them.

- `src/fused-delimiter-runs.ts` plans the attention references and markers of a document holding a formula, for strong, emphasis and strikethrough alike: it walks the writer's tree and keeps or takes back each component's choice.
  It plans no junction inside a link label.
  Every reference it adds is decimal, as Go's writer writes it.
  The rules it reads, each reader's class of a character beside a delimiter run, whether such a run opens and closes, and which characters a reference keeps, are in `src/attention-rules.ts`, which reads no tree and keeps no state.

- `src/attention-readback.ts` keeps unplanned textblock copies and checks each affected writing as a whole, so delimiter pairing across reference components cannot retain a partial repair.
  `src/math.ts` supplies its grammar-backed reader and source canonicalizer without a reverse dependency.
  It tries the candidates Go's writer tries, in the same order, and keeps the first that reads back under both readers' classes: the planned writing, the unplanned base, the base with each attention run inside a link label written outside it and the link split at the run's edges, and an empty-link separator spelling.
  Separators stay outside formula, code, image-alt and HTML source, and are suppressed throughout link labels.
  Readback gives each textblock a neutral leading line, keeping an interior U+FEFF out of document-BOM normalization while preserving source positions for opaque-range masking.
  A real leading prose U+FEFF is written as a numeric reference; parser BOM handling and opaque source remain unchanged.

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
