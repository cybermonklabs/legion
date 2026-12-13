# The upstream proof-sdk modules

The modules of the `sjawhar/proof-sdk` fork that `src/` imports at run time, as `proof-sdk-upstream/src/…`, come from the tarball `proof-sdk-<commit>.tgz` beside `package.json`, installed as `proof-sdk-upstream`.
This page says how that pin moves, how a new import of a fork module reaches the tarball, how each tool resolves those modules, and which dependency patches the editor and its markdown parsers carry, with the rows that fail without each.

## Raising the pin

1. Run `bun run build-upstream-tarball <full 40-character sha>`, which needs GNU tar.

2. Delete the old tarball: `tests/one-upstream-tarball.test.ts` fails while two are present.

3. Set `package.json`'s `proof-sdk-upstream` to `file:./proof-sdk-<new commit>.tgz`.

4. Rewrite `tests/upstream-sources.sha256.json` for the new tarball: its `commit`, and the SHA-256 of each of its `package/src/**` and `package/LICENSE` members, sorted by path.
   With the new commit's full sha in `commit`, from `packages/proof-editor`:

   ```sh
   scratch=$(mktemp -d "${TMPDIR:-/tmp}/proof-sdk-sources.XXXXXX")
   tar -xzf "proof-sdk-$commit.tgz" -C "$scratch"
   (cd "$scratch" && find package/LICENSE package/src -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) |
     jq -Rn --arg commit "$commit" '{commit: $commit, files: (reduce inputs as $line ({}; .[$line[66:]] = $line[:64]))}' \
       > tests/upstream-sources.sha256.json
   rm -rf "$scratch"
   ```

   `sha256sum` prints each digest as 64 hexadecimal digits, then two spaces, then the path, which is where the `jq` filter cuts each line.

5. Run `bun install`, which rewrites `bun.lock`.

6. Run `bun run test`: the pinned commit carries fixes upstream lacks, and `tests/upstream-pin.test.ts` fails when a pin loses one.

A reviewer rebuilds the tarball with `bun run build-upstream-tarball <commit> "$TMPDIR/rebuild.tgz"` and compares it with the committed one using `cmp`.
Every other path that names the tarball is the glob `packages/proof-editor/proof-sdk-*.tgz`, so a new name needs no edit there.
Moving the pin leaves the copies' audit source where it is (`docs/copied-files.md`).

## Importing another module of the fork

The tarball exports only the modules that `src/` and `tests/` import, so an import of any other fork module fails to resolve until the tarball is repacked.
Run `bun scripts/build-upstream-tarball.ts --repack proof-sdk-<commit>.tgz`, which rebuilds the same pin from the committed tarball with no network fetch and leaves its `src/` and `LICENSE` as they are.
Then run `bun install --force`: the file name has not changed, so a plain `bun install` keeps the `sha512` that `bun.lock` recorded for the old bytes.
`tests/upstream-pin.test.ts` fails while the committed tarball's declarations or `exports` differ from what its sources and this package's imports give.
Dropping the last import of a fork module needs the same repack and install: its `exports` key, and its declaration where no other imported module reaches it, are then extra, and that test fails on them.

## Resolving the modules

The packed `package.json` carries an `exports` key for each module, `./src/<module>`, which every resolver reads: its `types` condition names a declaration under `types/`, and its `bun` and `default` conditions name the source.
So Bun and Vite run the fork's sources, and no consumer restates a path to them.
No TypeScript program may open the fork's sources, which do not type-check, and none does: tsc takes the `types` condition.
`scripts/build-upstream-tarball.ts` generates those declarations from the pinned sources when it packs the tarball, and nobody edits them.

## Editor and parser patches

Eleven of the root `package.json`'s `patchedDependencies` change the editor or its markdown parsers; the other four (`nats`, `playwright`, `@assistant-ui/react`, `@biomejs/biome`) change neither.
The table and subsections below name each patch's key, the hunks it holds, and the test rows that fail without it.
A row of `tests/heavy-bodies.test.ts` is named for its engine and its shape, `the read-only engine parses <shape> at a cost proportional to its length` and `the default mode parses <shape> at a cost proportional to its length` (`refuses` for the typed fence), so the entries below name the shapes.

| Patch key | Hunks | Rows that fail without it |
| --- | --- | --- |
| `micromark@4.0.2` | `initialize/document.js`: the scan of lazy lines. | `tests/heavy-bodies.test.ts`: `a quote then lines carrying no marker`, `a list item then lines carrying no marker`. |
| `micromark-core-commonmark@2.0.3` | `label-end.js`: the scan back for a bracket's opening, and `isDefined`; `list.js`: a blank line continuing a list item. | `tests/heavy-bodies.test.ts`: `a run of 15,000 brackets and as many closers`, `a typed fence whose label opens a run of brackets`, `49 items nested by indentation then blank lines`, `100 items nested by indentation then blank lines`. |
| `micromark-extension-gfm-footnote@2.1.0` | `syntax.js`: no scan back for a footnote call while no footnote is defined (`defined.length === 0`), a scan that starts where the last one stopped (`_gfmFootnoteCallStop`), and that place dropped where a call resolves (`resolveToPotentialGfmFootnoteCall`). | `tests/parser-patches-cost.test.ts`: `micromark-extension-gfm-footnote: many brackets with no footnote definition scale linearly across 3 sizes`, `micromark-extension-gfm-footnote: many brackets with a footnote definition scale linearly across 3 sizes`; `micromark-extension-gfm-footnote: footnote calls before and after unmatched brackets still resolve accurately` holds the patch's output to the unpatched package's. |
| `mdast-util-from-markdown@2.0.3` | `index.js`: `prepareList` adds every item's events at once (`insertions`), sorted stably, rather than splicing each one into the events. | `tests/parser-patches-cost.test.ts`: `mdast-util-from-markdown: long flat list scales linearly across 3 sizes`, on the elements its splices move; `mdast-util-from-markdown: nested lists preserve exact item exit ordering` holds the patch's output to the unpatched package's. |
| `@milkdown/prose@7.22.1` | `customInputRules` in `lib/index.js`: a matched text of more than one character goes into the document first, through `handleTextInput`'s fifth argument, then its rule runs at its end with no text pending (`insertThenRun`), so a mark rule reads its words in the document instead of losing them; `handleTextInput` refuses any text holding `\r` or `\n`, while Enter still reaches `run` through `handleKeyDown`; the rules run at the end of the full inserted text, after a selected suffix the DOM diff kept, and a rule's match must cover all of that text, a kept prefix included, or the full text of a one-line composition followed from its start while ProseMirror still composes at its end; every other composition end runs every rule at the caret with no coverage limit, as the unpatched package does; each editor follows its own input and compositions | `tests/whole-text-input.test.ts`: `<words> put in whole <place> keeps Zed under its mark` for `**Zed**`, `*Zed*`, `_Zed_`, `` `Zed` `` and `~~Zed~~` at each of its three places; `**Zed** put in whole <place> saves what the same keys typed one by one save`; `d** put in whole after **Ze keeps Zed under the strong mark`; `"x **Zed**" put in whole <place> stays as it came` (the coverage condition); `"**Zed\nMore**" put in whole as one text input runs no input rule` (`handleTextInput`'s line-break check); `the end of a composition of Zed\n**More** runs the rules at the caret as the unpatched plugin does` and `the end of a cancelled composition runs the rules at the caret as the unpatched plugin does`; `a composition of x\n**Zed** changed to x **Zed** ends with Zed bold, as the unpatched plugin leaves it`, `a composition of x **Zed** that Chromium starts again ends with Zed bold, as the unpatched plugin leaves it`, and `a composition of x **Zed** that starts again after a write ended it ends with Zed bold, as the unpatched plugin leaves it` hold those ends to the unpatched package's live marks after each update and after the end; `a composition of <words> set <how> keeps the coverage limit at its end` holds `x **Zed**` literal and `**Zed**` bold, each set once and in steps (the coverage condition and the rules at a one-line composition's end); the kept-text, interrupted-end and lone-line-break rows named below hold the remaining boundaries; `packages/dispatch/e2e/whole-text-input.e2e.ts`: `words put in as one inserted text <place> keep every character @firefox @webkit` at its three places and its `**Zed**` copy in Chromium, Firefox and WebKit; `x **Zed** put in as one inserted text keeps its delimiters as typed text @firefox @webkit` in each engine and `x **Zed** an input method composes keeps its delimiters as typed text` in Chromium (the coverage condition) |
| `@milkdown/preset-gfm@7.22.1` | [Cell alignment and pasted-table width](#cell-alignment-and-pasted-table-width) | `tests/patched-dependencies.test.ts`: `@milkdown/preset-gfm alignment uses data-proof-text-align without inline style and round-trips through DOMParser` (hunk 1), `@milkdown/preset-gfm tablePasteRule preserves a pasted table whose last row is empty` (hunk 2); `tests/table-alignment-peers.test.ts`: `a table pasted with no alignment stores "none" in each cell, which an editor of an earlier release reads as "none" and keeps through its typing` (hunk 1). |
| `@milkdown/transformer@7.22.1` | `lib/index.js`, serializer `#moveSpaces`: every mark made only of U+0020 space or U+0009 tab text, including links, record marks and nested marks, keeps its spaces and tabs inside it before remark handles it, where the trim would move them out; marks whose text holds words keep their previous edge-space placement. | `tests/hard-break-before-html.test.ts`: `both writers keep a bold space after a hard break at the top level`, `both writers keep a bold space alone`, `both writers keep a bold space between Zed and More`, `both writers keep a bold space and tab between Zed and More`, `both writers keep an italic space after Zed`, `both writers keep a strikethrough space between Zed and More`, `both writers keep a space under bold and italic`, `both writers preserve a link over a space`, `both writers preserve both spaces when an outer bold mark also holds words`, `both writers preserve an emoji before a strong space`, `both writers preserve an astral letter after a strong space`, `both writers preserve italic Zed then a bold space`, `both writers preserve bold Zed then an italic space and More`. |
| `prosemirror-tables@1.8.5` | `cellsInRect`: `TableMap.cellsInRect` skips a slot of the grid that no cell fills, which the map holds as `0`, the offset of the table's first row, so a cell selection across a short or empty row holds no row as a cell; `CellSelection.content`: the slice a copy carries reads such a slot as an empty cell of the type its row holds, as `fixTable` fills it, not as the table's first row; `fixTable`'s missing-cell repair, in three parts: its `wasCut` parameter lets its caller name the rows the edit made shorter, its loop over the rows that miss cells counts only those rows, which alone keep `fixTable`'s placement (the last such row takes its cells at its start where it is the table's first row or follows the first such row), while every other short row takes its missing cells at its end, and its cell kind fills an empty row with cells of the type the row holds (`contentMatch.defaultType`); `insertCells`, which every paste of cells into a table runs, first repairs a table whose grid has a problem, in the paste's own transaction and with each missing cell at the end of its row, so the slots it reads hold no missing slot's `0`, and it writes what the same paste writes into the table repaired; the exports and declarations: `fixTable` and `normalizeSelection` exported as `__fixTable` and `__normalizeSelection` from `dist/index.js` and `dist/index.cjs` and declared in `dist/index.d.ts` and `dist/index.d.cts`, which `src/table-editing.ts` runs in place of `tableEditing`'s own repair, telling `fixTable` the rows the edit cut. | `tests/patched-dependencies.test.ts`: `prosemirror-tables cellsInRect skips a slot no cell fills, so a cell selection across a short row holds no row as a cell` (`cellsInRect`), `prosemirror-tables fixTables fills an empty table_header_row with table_header nodes in one pass` (`fixTable`'s missing-cell repair); `tests/live-headless-parity.test.ts`, under each of its three loads: `table-short-row held unrepaired <load>, from the end of h2: a drag from h2 to b selects those two cells alone, and Backspace empties them`, `table-short-row-after-a-full-row held unrepaired <load>, from the end of b: a drag from b to d selects those two cells alone, and Backspace empties them` and `table-short-row held unrepaired <load>, from the end of x: Shift+ArrowDown then Shift+ArrowRight select x, a and b, real cells alone, as a drag over the same rectangle does, and Backspace deletes their two rows, leaving the header row and one empty body row` (`cellsInRect`); `tests/copy-selected-cells.test.ts`, each of its sixteen rows: for each drag, from h2 to b and from x to b on T2 and from b to d and from a to d on T3, `<table>, a drag from <from> to <to>: the copy carries the selected cells alone, as the repaired table's copy does, and writes nothing`, and for each of its three pastes `<table>, a drag from <from> to <to>: its paste <target> writes what the repaired table's paste writes, in the editor and in the Yjs document` (`CellSelection.content`); `tests/table-short-row-paste.test.ts`: `a row missing two adjacent cells: a paste with the caret in a full row of the table writes what the same paste writes into the repaired table` and `a row missing two adjacent cells: a paste with the caret in the short row writes what the same paste writes into the repaired table` (`insertCells`), `two short rows one after the other: the editor's repair puts each missing cell at the end of its row`, `two short rows one after the other, pasted as Markdown text above a full table: the repair puts each missing cell at the end of its row`, `two short rows that one transaction inserts above a full table's body rows: the repair puts each missing cell at the end of its row` and `the same deletion above a row the table held short: the repair puts the header row's missing cell at its start and the short row's at its end` (`fixTable`'s missing-cell repair, and the exports and declarations). |
| `prosemirror-view@1.42.3` | `handlers.focus`: 1.42.9's 20 ms timer, which leaves alone a selection that moved after the focus; `editHandlers.keydown` and `DOMObserver.forceFlush`: 1.43.0's read of the page's selection and pending changes before ProseMirror handles a key (upstream 1e889aaf9c); `LeftMouseDown.done`: the delayed selection sync reads a page selection ProseMirror has not read before it writes its own. | [Focus and selection test rows](#focus-and-selection-test-rows): `tests/progressive-build-host.test.ts`, `tests/patched-dependencies.test.ts`, `tests/keydown-selection.test.ts`, `packages/dispatch/e2e/unread-caret-keys.e2e.ts`, `packages/dispatch/e2e/define-press.e2e.ts` |
| `prosemirror-history@1.5.0` | [Appended Undo and Redo corrections](#appended-undo-and-redo-corrections) | `tests/patched-dependencies.test.ts`, `tests/html-flow-input.test.ts`, with [test rows below](#appended-undo-and-redo-corrections) |
| `y-prosemirror@1.3.7` | [Shared selection and caret handling](#shared-selection-and-caret-handling) | `tests/y-selection-in-view.test.ts`, `tests/y-relative-position.test.ts`, `tests/y-walk-equivalence.test.ts`, `tests/y-undo-selection.test.ts`, `tests/typing-undo-caret.test.ts`, with [test rows below](#shared-selection-and-caret-handling) |

### Cell alignment and pasted-table width

Hunk 1: a cell's alignment defaults to `"none"`, the value every reader takes as no alignment.
DOM output writes `data-proof-text-align` for `"none"`, `left`, `center` and `right`, without inline style; the headless Markdown parser's `null` writes no attribute.
The stylesheet styles only `center` and `right`.
DOM input reads that attribute or another page's `text-align`, with any value but `left`, `center` and `right` reading as `"none"`.

Hunk 2: `tablePasteRule` counts a pasted table's columns in its widest row (`Math.max`), not its last.

### Focus and selection test rows

`tests/progressive-build-host.test.ts`: `a focus of the editable while the build runs` > `keeps a caret move made right after a focus when a batch is due at once` (the focus hunk); `tests/patched-dependencies.test.ts`: `prosemirror-view editHandlers.keydown reads a caret move the page has not reported before Backspace at a paragraph's start`, `tests/keydown-selection.test.ts`: `Mod+B immediately after typing and Shift+Home bolds the DOM range, not stored marks` and `Mod+B after successive Shift+ArrowRight keys includes the last unreported letter`, and `packages/dispatch/e2e/unread-caret-keys.e2e.ts`: the rows of case A, with and without a second reader (the keydown hunks).
Case B's rows pass without the keydown hunks, since `src/caret-before-enter.ts` reads the page before each Enter where the page's selection is one ProseMirror has not read, on a desktop too.
`packages/dispatch/e2e/define-press.e2e.ts`: the held-sync rows, whose titles start `a double-click after a drag` and end `when the drag's selection sync runs after it` (the `LeftMouseDown.done` hunk); the matched rows beside them fail without it when the browser runs the drag's timer after the double-click.

### Appended Undo and Redo corrections

`applyTransaction` adds a document-changing appended Undo/Redo correction's real maps to the other branch, while the existing branch keeps the correction's inverse steps.
The TypeScript source and both JavaScript builds stay aligned.

`tests/patched-dependencies.test.ts`: `prosemirror-history maps appended undo corrections for remaining events` and `prosemirror-history maps appended redo corrections for remaining events`, each with native item preservation false and true.
`tests/html-flow-input.test.ts` exercises the guarded local composition replay after a peer redraw.

### Shared selection and caret handling

#### The in-view test

`sync-plugin.js`'s `_isDomSelectionInView`, which the sync plugin runs on each remote change while the editor has focus, decides from the selection's focus alone: a collapsed range at `focusNode` and `focusOffset`, whose first client rect is its bounding box (every rect of a collapsed range has zero width), and, where that range has no rect (an element boundary, the start of an empty line, an empty text node), one character of the text next to the focus (`selectCharacter`) or the edge of the element next to the focus that the focus touches: the top edge of the element after it, the bottom edge of the element before it.
A focus in an empty text node is classed by the nearest node beside it that is not empty text (`skipEmptyText`), a focus where nothing measured has a box reads as out of view, and the binding measures with the one range it keeps (`_inViewRange`).
Upstream measured the range from the anchor to the focus, and widened a collapsed range with no rect to its container's whole contents, so a selection over a whole document laid out and measured all of it for each character another reader typed.

#### The walk

`lib.js`'s `absolutePositionToRelativePosition` takes as an optional last argument a ProseMirror document whose top-level blocks the mapping holds, which `dist/src/lib.d.ts` declares, and given it starts at the top-level block that holds the position (`doc.resolve`), where the Yjs child at that index maps to that very block, rather than at the first block.
The blocks before that one are then the ones the walk from the first block passes, of the same sizes, so the answer is upstream's walk over the mapping, whichever document the position was taken in; a position past the document's end walks from the first block.
The binding keeps such a document, `_mappedDoc`, declared in `dist/src/plugins/sync-plugin.d.ts`: `_typeChanged` sets it to the document it dispatches, where that document holds the very nodes it read from the mapping (`mappedIdentity`), and `_prosemirrorChanged` to the document it has just written, in a transaction that ends with that write.

A listener on the Yjs document's `beforeTransaction` (`_beforeTransaction`), which `initView` registers and `destroy` removes, notes each Yjs transaction as it begins (`_mappedDocSince`), and clears it where the transaction noted before that one changed something, since one that a plugin view starts inside a dispatch changes the fragment at once and redraws the editor only after that dispatch; each method that clears or rewrites the mapping clears it too.
It is kept through a transaction that changes nothing, which leaves the fragment and the mapping as they were: after each change another reader makes to a text that holds a mark, as the author mark on typed words (`proofAuthored`) is, Yjs cleans up the text's formatting in a transaction of its own (`cleanupYTextAfterTransaction`), which most often finds nothing to clean up, and a document cleared there sent the walk as the next transaction began back to the first block.
Walks read it through `_mappedDocNow()`, which answers none while a transaction noted since it was set holds a change, and while the open Yjs transaction holds one: a listener registered before the binding's own, on `beforeAllTransactions` or `beforeTransaction`, runs once the transaction is open, and its writes join that transaction before `_beforeTransaction` has run.

The binding's `beforeAllTransactions`, `undo-plugin.js`'s `apply` (`prevSel`) when it takes a walk, and `cursor-plugin.js`'s `updateCursorInfo` give that document, or none, and `_prosemirrorChanged` gives the document it has just written, so the selection a remote change puts back, the caret an Undo or a Redo puts back and the cursor other readers see are upstream's, while a head at the end of a long document (Mod+A) no longer reads the mapping and the size of every block before it on each character another reader types.
Neither the old state's document nor the view's is such a document: in `_typeChanged`'s dispatch the mapping holds the new nodes while the old state's selection is in the document before them, so a walk given the old state's document would move the last Undo's caret of `tests/y-undo-selection.test.ts` from upstream's 76 to 78; and the binding writes no transaction appended to its own dispatch to Yjs, so after one the view's document holds blocks the mapping does not, and a walk given it would move the caret a remote change puts back.

#### The kept caret

`yUndoPlugin`'s state (`src/plugins/undo-plugin.js`, and the same code in `dist/y-prosemirror.cjs`): a transaction appended to a local edit (`appendedTransaction`, whose root the binding did not apply from Yjs, `isChangeOrigin`) keeps the caret its root saved (`prevSel`), which a shared Undo step stores once Yjs adds it, as prosemirror-history keeps a root's selection.
Without it the step stores the caret from before the batch's last transaction, which already holds the edit, read against the Yjs document from before the edit: the authored tracker appends its mark to each keystroke, so one Undo of typed text left the caret one character past where the typing started.

#### Test rows

`tests/y-selection-in-view.test.ts` (the in-view test): `a focus out of the viewport reads as out of view, wherever the anchor is`, `a focus in the viewport reads as in view, while the anchor is far out of view`, `a selection over the whole document reads no rect of the range beyond its focus's own node`, `a focus on an element boundary that has no rect is classed by the node next to it`, `a focus at an element boundary next to a tall list is classed by the edge the focus touches`, `a focus at the start of a list item is classed by the top edge of its first paragraph`, `a focus deep in nested blocks reads its own caret, or the box of the empty line it starts`, `a focus in an empty text node is classed by the nearest node beside it that is not empty text`, `a focus where nothing the in-view test measures has a box reads as out of view`, `the in-view test makes one range for its binding, however often the binding asks`.

`tests/y-relative-position.test.ts` (the walk): `every position gives the same relative position with its document as without it, looking up one top-level block at most`; `a position whose Yjs block maps to no node takes upstream's walk from the first block` holds the patch's output to the unpatched walk's.

`tests/y-walk-equivalence.test.ts` (the document the walks are given) holds the binding's selection as each Yjs transaction begins, the cursor plugin's published cursor and the undo plugin's `prevSel` when it takes a walk to upstream's walk over the mapping, each at the moment it is taken.
Where a transaction appended to a local edit keeps its root's caret, the undo probe compares `prevSel` with the old state's.
It also holds the reader's selections to the ones the patched package gave with the walk's fast start turned off: `another reader's changes before the caret, a block the schema refuses and Mod+A over a changing end: each walk is upstream's`, `the reader's own changes before the caret, one marked isChangeOrigin outside the binding's dispatch among them: each walk is upstream's`, `a transaction appended to the binding's dispatch that changes a block's size: each walk is upstream's, the next change's restore included`, `a plugin view that changes the fragment's first block inside the binding's dispatch and dispatches before its observers run: each walk is upstream's`, `a plugin view that changes the fragment's first block inside the binding's dispatch, then opens a Yjs transaction that changes nothing and dispatches before the change's observers run: each walk is upstream's`, `a beforeAllTransactions listener ahead of the binding's that replaces the first block as another reader's change begins: each walk and the change's restore are upstream's`, `a beforeTransaction listener ahead of the binding's that replaces the first block and dispatches as another reader's change begins: each walk is upstream's`, `a top-level block from another reader that the schema has to wrap: each walk is upstream's`, `a dispatch inside a Yjs transaction a host opened, which goes on to change the fragment: each walk is upstream's` (whose restored selection is the one `_prosemirrorChanged`'s walk takes), `a deep observer ahead of the binding's that dispatches as a host's transaction ends, which the binding wrote into and the host then changed: each walk is upstream's`, `another reader's change to a text that holds a mark, whose formatting Yjs then cleans up in a transaction that changes nothing: the next change's walk starts at the caret's block, and each walk is upstream's` (which also holds that the binding's walk as each change begins looks up the caret's block alone), `shared Undo and Redo, and Undo of a tracked origin of its own, put back the selections upstream's walk gives`; `tests/y-undo-selection.test.ts`: `type after Alpha, Undo, a caret moved past it, Redo, Undo: each selection is the one upstream's walk gives`; `tests/typing-undo-caret.test.ts` (the kept caret): `a word typed inside a paragraph, then one Undo, with shared Undo with the authored tracker on: the caret is back where the typing started`, and the same row inside `a list item` and inside `a list item just indented`.

### Applying and checking the patches

Run a patch's rows without it in a copy of the repository: remove its key from the copy's root `package.json`, run `bun install` there, and run the rows by name (`bun test <file> -t '<row name>'`).
A row of `packages/dispatch/e2e/` runs with Playwright, in `packages/dispatch`: `bun run e2e -- e2e/unread-caret-keys.e2e.ts --project=chromium -g '\(case A\)'`.
Without the `prosemirror-tables` patch, `src/table-editing.ts` finds no `__fixTable` to import (the exports and declarations), so every row that loads the editor fails.
To run a row without one of its other changes, `cellsInRect`, `CellSelection.content`, `fixTable`'s missing-cell repair or `insertCells`, delete the hunks that hold that change from both builds' sections of the copy's `patches/prosemirror-tables@1.8.5.patch`, `dist/index.js` and `dist/index.cjs`, and keep the exports and declarations, so `src/table-editing.ts` still imports `__fixTable` and `__normalizeSelection`; then run `bun install` there and the row by name.
`fixTable`'s missing-cell repair is removed whole, its `wasCut` parameter, its loop and its cell kind together: its loop without the parameter reads a `wasCut` that is not defined.
Without that repair, run its rows by name and never `tests/paste-matrix.test.ts`, whose cases of a pasted table with an empty first row then loop forever, synchronously, where no timeout of Bun's can end them.

Every patch changes each build its package publishes: `lib/` and `dev/lib/` for the micromark packages and `mdast-util-from-markdown`, `dist/index.js` and `dist/index.cjs` for `prosemirror-tables`, `prosemirror-view` and `prosemirror-history`, with `prosemirror-tables`' declarations of both, `dist/index.d.ts` and `dist/index.d.cts`, and, for `y-prosemirror`, its sources `src/lib.js`, `src/plugins/sync-plugin.js`, `src/plugins/cursor-plugin.js` and `src/plugins/undo-plugin.js`, their CommonJS build `dist/y-prosemirror.cjs`, and the declarations `dist/src/lib.d.ts` and `dist/src/plugins/sync-plugin.d.ts` of the new parameters and binding fields; `@milkdown/preset-gfm`, `@milkdown/prose` and `@milkdown/transformer` each publish one, `lib/index.js`.
The `prosemirror-history` patch also keeps `src/history.ts` aligned with both consumed builds.
CI's frozen install (`bun install --frozen-lockfile`) applies every hunk to both builds, and fails if either has drifted from what its hunk expects.
Bun's test runtime reads one build of each pair, `lib/` and `dist/index.js`, so the rows above hold that one; Vite resolves the `development` export condition, which is `dev/lib/`.
`y-prosemirror`'s `exports` give an import its sources (`src/y-prosemirror.js`) and a `require` its CommonJS build, so Bun and Vite both run the sources, and nothing in the repository loads `dist/y-prosemirror.cjs`.

`tests/patched-dependencies.test.ts` checks the patch keys against the lockfile and this page.
`every patchedDependencies key in root package.json resolves in bun.lock packages` fails for a key whose version the lockfile does not resolve.
`every editor and parser patch in root package.json is listed in docs/upstream.md with named test rows` fails for a missing editor or parser patch.
It also checks that each named local `tests/….test.ts` file exists.
It does not check the repository-root Playwright paths.

`@milkdown/plugin-clipboard` carries no patch: the paste behaviour its patch held is `src/clipboard-paste.ts`, and `tests/clipboard-paste.test.ts`'s first row fails if a patch of that package comes back holding a `legion:` region.

`src/whole-text-input.ts` also puts a one-line inserted text over a cross-block text selection or the whole document through `handleTextInput`, as ProseMirror's keypress handler does for a typed key there.
The whole document is deleted first, and the text goes in at the caret in the empty paragraph; one local or shared Undo restores both edits together.
The browser still makes a one-line edit at a caret or inside one text block, except over the two selections `src/trailing-newline-input.ts` types through ProseMirror itself: the whole last line after a block's line break, and all of a task paragraph's content.
`tests/whole-text-input.test.ts`'s `"Zed"` and `"**Zed**" inserted <selection> replaces it as the same keys typed one by one do, each inserted character typed` rows hold the text, live marks, authorship and caret, and its `one Undo after Zed inserted over the whole document gives the document back, with <kind> Undo` rows hold both undo managers.

A composition that starts over the whole document while ProseMirror composes nothing starts at a caret too: `src/whole-text-input.ts` deletes the document at `compositionstart`, before ProseMirror's own handler, which deletes a selection across text blocks there but takes the page's reading of the whole document, a text selection, in its place and deletes nothing.
The composition then goes on in the one empty paragraph the deletion leaves, and the deletion stands whatever the composition does next, so a composition cancelled after it leaves that paragraph empty.
Seven rows in `tests/whole-text-input.test.ts` fail without that deletion:

- `Zed composed in one update over the whole document replaces the selection, each composed character typed`

- `Zed composed one character more at each update over the whole document replaces the selection, each composed character typed`

- `a composition of Alo over the whole document starts at a caret in one empty paragraph and leaves one paragraph Alo, each composed character typed`

- `Alo over the whole document composed one character more at each update leaves every composed character the typist's`

- `Zed inserted as Firefox's composition over the whole document marks every inserted character`

- `**Zed** inserted as Firefox's composition over the whole document marks every inserted character`

- `Alo inserted as Firefox's composition over the whole document marks every inserted character`

`src/authored-tracker.ts` follows the current text of a composition begun over a selection that still stands once the composition starts, from each `compositionupdate`, and marks exactly that text at the composition's mapped start where a read leaves it in one text block.
So letters shared with the selected content still belong to the person composing, even where ProseMirror's diff reads only part of the composition as new text.
`tests/whole-text-input.test.ts`'s `pa over pha inside Alpha composed in one update leaves every composed character the typist's` fails where the tracker marks only the diff's new range.
A composition over a selection across text blocks, or over the whole document, is not followed past its start: ProseMirror deletes the first, and `src/whole-text-input.ts` the second, at `compositionstart`, a change that is no read of the composition, and the composition goes on at a caret, where each read of one text node reaches `handleTextInput`.
The tracker stops following a composition at a `compositionupdate` whose text holds a line break, at a restart (a `compositionstart` while ProseMirror still composes, or a `compositionupdate` while it does not), and at any change of the document that is not a read of the composition.
Only `tests/whole-text-input.test.ts`'s `a composition over pha inside Alpha whose first update holds a line break, which the page keeps it in the block's text, before an update of one line, marks no character` holds the line-break stop: its later one-line update could otherwise match the block's text again and mark it.
The other first- and later-line-break rows are controls: after a split, or with the line break read as a space, the composition's text matches no text in one block, so `composedRange` returns null even without the stop.
Its `a composition of pa over pha inside Alpha that a write of the page meets before its first read marks only what handleTextInput reads, as before` row holds the stop at a change that is not a read.

The `a composition of pa over pha inside Alpha whose compositionstart restarts while ProseMirror still composes marks each read through handleTextInput alone` and `a composition of pa over pha inside Alpha whose compositionupdate arrives while ProseMirror is not composing marks each read through handleTextInput alone` rows hold the two restart stops respectively.
Both restart before the first DOM read, while `pha` is still selected; the second ends ProseMirror's composition before sending the update.
The read of `pa` offers only `p` over `ph` to `handleTextInput`, leaving the old `a` unmarked; without the corresponding stop the tracker marks `a` too.
The earlier restart rows, which the patch table names, hold none of the tracker's stops: they start at a caret, where the tracker follows no composition, and read the marks other than authorship, so they hold the input-rule patch.

The tracker also records the data of a one-line `beforeinput` of `insertText` over a non-empty selection inside one text block, without preventing the browser's edit.
It marks that full text where the DOM read leaves it at the selection's mapped start, rather than only the diff's smaller range.
`tests/whole-text-input.test.ts`'s `pa inserted over pha inside Alpha marks both characters while the browser makes the edit` fails without this path, and `pa typed key by key over pha inside Alpha marks both characters through the real DOM read, as before` holds the typed keys to their former marks.
An insert at a caret, a paste and a composition never take this path.

Firefox can deliver a one-piece browser insert as `compositionstart`, `compositionupdate`, `beforeinput` of `insertCompositionText`, `compositionend`, then `input`.
That edit never takes the `insertText` takeover, and the input rules run at its end.
Over a cross-block selection or the whole document, the selection goes at `compositionstart`, so the edit is read at a caret and marked through `handleTextInput`; over a selection inside one block, the composition's full-text path supplies its authorship.
`tests/whole-text-input.test.ts`'s `<words> inserted as Firefox's composition <selection> marks every inserted character` rows cover the cross-block and whole-document selections, and its `pa inserted as Firefox's composition over pha inside Alpha marks both characters` row covers a selection inside one block.

The input-rule plugin records the full data of a one-line `insertText` over a nonempty selection inside one text block without preventing the browser's edit.
The DOM diff can keep a shared prefix or suffix and offer only the middle to `handleTextInput`, but the rules still read the full input: they run at its end, with the kept suffix inside the text they match, and a rule's match must cover the full input.
Where a rule matches there, the offered middle goes in through ProseMirror's own transaction for its range, and the rule runs at the end of the kept suffix.
The record applies only in the state it was recorded in, where the offered text, the text before it and the kept text up to the end of the recorded range spell the recorded input inside that range.
Each text input consumes it, any transaction, another beforeinput or a composition start clears it, and a composition end replaces it.
`tests/whole-text-input.test.ts`'s `KEPT_TEXT_INPUTS` read the real DOM diff for each text the diff can keep, none, the prefix, the suffix or both, with one input no rule's match covers whole, which stays literal, and one the strong rule's match covers whole, which leaves `Zed` bold.
Each input has a row of the browser's `insertText`, `<words> inserted over <selection> <outcome> while the browser makes the edit`, and a row of Firefox's composition, `<words> inserted as Firefox's composition over <selection> <outcome> when ProseMirror reads it after compositionend` (below), whose `<outcome>` is `stays literal` or `makes Zed bold`:

| Kept text | `stays literal` | `makes Zed bold` |
| --- | --- | --- |
| None | `x **Zed**` over `Old` | `**Zed**` over `Old` |
| The prefix | `x **Zed**` over `x Old` | `**Zed**` over `**Old` |
| The suffix | `**x` over `Oldx after **Zed` | `**Zed**` over `Foo**` |
| Both | `x **Zed**y` over `x Oldy` | `**Zed**` over `**Old**` |

Each seed's asterisks are literal text.
The rows over `x Old` and `x Oldy` fail where a read applies the strong rule to the `**Zed**` it offers.
Both rows over `Oldx after **Zed` fail where the rules run at the end of the offered `**`, since the strong rule matches `**Zed**` there.
The `insertText` rows of `**Zed**` over `Foo**` and over `**Old**` fail at that end too, since the offered `**Zed` and `Ze` end no match.
`d** inserted over x** after **Ze makes Zed bold while the browser makes the edit` and `d** inserted as Firefox's composition over x** after **Ze makes Zed bold when ProseMirror reads it after compositionend` hold a diff that offers one character, `d`, and keeps the suffix `**`; the first fails where the rules run at the end of the offered `d`, which ends no match.
`tests/whole-text-input.test.ts`'s `a selection input record does not limit a later DOM read after the selection moves` row records `x **Zed**` over `x Old`, then selects `Old` inside that range.
The DOM read that replaces `Old` with `**Zed**` makes `Zed` bold, so the record from before the selection change does not limit that read.

A `compositionend` that keeps the composition coverage limit records the composition's full text the same way, over any selection inside one text block, so a read of the composition's last edit that ProseMirror makes after that end, when it no longer composes, takes its coverage, and the end its rules run at, from the whole composition.
The composition's text ends at the selection's end: the end of the selection it replaces where ProseMirror has read none of it, or the caret after the part ProseMirror read while it composed, so the recorded range starts at the start of the text block.
The table's Firefox rows send Firefox's composition of one update, whose read after the end offers what the `insertText` read offers, and hold every character the typist's.
`x **Zed** composed over x Old stays literal when ProseMirror reads only its last update after compositionend` and `x **Zed**y composed over x Oldy stays literal when ProseMirror reads only its last update after compositionend` read `x **Zed*` (with its `y`) while ProseMirror composes, then only the last `*` after the end, in an editor that marks no authorship.
These two rows, and the Firefox rows over `x Old` and `x Oldy`, fail where that read applies the strong rule to the text it offers.

The composition coverage limit also requires `view.composing` at the custom `compositionend`, which runs before ProseMirror's own handler.
`a composition of x **Zed** that a write ends with no later update ends with Zed bold, as the unpatched plugin leaves it` reads literal delimiters before the end and a strong mark after it.
No earlier multiline update, restart or page interruption is repaired or replayed.

`src/whole-text-input.ts` reads the transaction's stored marks after deleting a cross-block selection, since the deletion preserves the selected marks there.
The `"Zed" inserted over a styled cross-block selection keeps the selected strong mark` and `"Zed\nMore" inserted over a styled cross-block selection keeps the selected strong mark` rows hold the selected style, typed authorship, unmarked hard break and surrounding text in the editor and in Yjs.
Its one-line and multiline paths share the same offer and dispatch helper, whose supplied insert transaction always scrolls the caret into view, including when a broken ask's direct input guard dispatches it.
The input-rule plugin refuses line breaks in `handleTextInput`, not in `run`, so a lone inserted newline cannot run Enter's rules, even through that guard.
The two `a lone inserted line break after a code fence <place> runs no input rule, while Enter does` rows cover a paragraph and a list item's later paragraph.
`a lone inserted line break in a broken ask bypasses input rules when its direct guard dispatches the insert` holds the guard's path to a literal fence and a hard break, preserving every other block.

The authorship tracker rejects a composition whose own text holds a line break, not a text node whose other text holds one.
`pa composed over pha on the second line of a code block leaves both characters the typist's` reads the actual DOM replacement and holds both characters' authorship in the editor and in Yjs, including the shared `a` the diff kept.
Non-text leaves remain outside the composition's full-text marking path.

`src/caret-on-focus.ts` is legion's own module, not a patch.
After the editable takes the focus, it has ProseMirror read the page in a microtask, before the focus hunk's timer runs.
The timer then writes the caret a click put on the page, not the editor's older selection.
The read waits for that microtask so that `EditorView.focus()` first writes the selection its caller asked for.
It reads only where `canReadTheCaret` and `pageSelectionProseMirrorWouldTake` from `src/progressive-build.ts` allow it.
So for keyboard focus without a recent pointer act, ProseMirror still writes the editor's selection over a caret at the document's start.
`tests/progressive-build-host.test.ts`'s `a focus of the built editor over a caret the browser has not reported` holds these cases, and its click row fails without the module.
In a browser, `packages/dispatch/e2e/markdown-table-width.e2e.ts`'s `a document table edits the clicked cells and saves their words` types into each cell right after its click.

## The prosemirror-view internals the folds read

`src/outliner-folds.ts`'s `FoldDecorations` extends prosemirror-view's `@internal` constructor, `new DecorationSet(local, children)`, and gives it as `children` the nested set's `@internal` `children` field, which `treeOf` reads.
The base set's own `eq` and `find` read that field, and the view draws a block again only where `eq` finds the block's new decorations and its last ones unequal (`NodeViewDesc.matchesNode`).
prosemirror-view's own set makes each keystroke beside a large fold cost time that grows with the square of the hidden blocks, and the class's comment names the three places.
A bump of `prosemirror-view` reads the constructor, the `children` field and the base `eq` and `find` in the new version's `dist/index.js` before it lands.
`tests/outliner.test.ts`'s `folds write no Yjs update or undo step, map across edits, and reveal around a caret` fails where the constructor no longer takes `(local, children)`, since no block is then drawn hidden.
`tests/outliner.test.ts`'s `unfolding a list item alone in its document shows its child list at once, with no other change to draw it` and `unfolding a list item with a sibling item shows its child list at once, with no other change to draw it` fail where the base `eq` no longer compares `children`, since the unfold then leaves the child list hidden.

### Composition and occurrence history

`src/prosemirror-view-internals.ts` reads prosemirror-view 1.42.3's `input.compositionID` and temporarily preserves `markCursor` while preparation dispatches.
Its synchronous settlement flushes the existing DOM observer before calling the pinned `__endComposition` export through `@milkdown/kit/prose/view`.
The facade exports that function at runtime but omits it from its declarations, so the adapter keeps a narrow local type rather than importing another editor stack.
`tests/prosemirror-view-internals.test.ts` checks marked insertion, the native composition id and pending DOM text before settlement.

`src/history-fact-links.ts` reads prosemirror-history 1.5.0's native event items and inverse slices without writing either branch.
`src/shared-undo.ts` notifies the history-item observers kept in `src/shared-history-items.ts` for the lifetime of its `EditorUndoManager`, independently of the native listeners reset by plugin-view destruction.
Shared occurrence restoration follows actual Yjs item ids and their `redone` lineage, not a matching atom value or stack depth.
The local/shared replay and reconfiguration rows in `tests/html-atom-facts.test.ts` and `tests/html-flow-input.test.ts` exercise those source and lifetime boundaries.
