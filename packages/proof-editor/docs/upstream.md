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

Ten of the root `package.json`'s `patchedDependencies` change the editor or its markdown parsers; the other four (`nats`, `playwright`, `@assistant-ui/react`, `@biomejs/biome`) change neither.
The table and subsections below name each patch's key, the hunks it holds, and the test rows that fail without it.
A row of `tests/heavy-bodies.test.ts` is named for its engine and its shape, `the read-only engine parses <shape> at a cost proportional to its length` and `the default mode parses <shape> at a cost proportional to its length` (`refuses` for the typed fence), so the entries below name the shapes.

| Patch key | Hunks | Rows that fail without it |
| --- | --- | --- |
| `micromark@4.0.2` | `initialize/document.js`: the scan of lazy lines. | `tests/heavy-bodies.test.ts`: `a quote then lines carrying no marker`, `a list item then lines carrying no marker`. |
| `micromark-core-commonmark@2.0.3` | `label-end.js`: the scan back for a bracket's opening, and `isDefined`; `list.js`: a blank line continuing a list item. | `tests/heavy-bodies.test.ts`: `a run of 15,000 brackets and as many closers`, `a typed fence whose label opens a run of brackets`, `49 items nested by indentation then blank lines`, `100 items nested by indentation then blank lines`. |
| `micromark-extension-gfm-footnote@2.1.0` | `syntax.js`: no scan back for a footnote call while no footnote is defined (`defined.length === 0`), a scan that starts where the last one stopped (`_gfmFootnoteCallStop`), and that place dropped where a call resolves (`resolveToPotentialGfmFootnoteCall`). | `tests/parser-patches-cost.test.ts`: `micromark-extension-gfm-footnote: many brackets with no footnote definition scale linearly across 3 sizes`, `micromark-extension-gfm-footnote: many brackets with a footnote definition scale linearly across 3 sizes`; `micromark-extension-gfm-footnote: footnote calls before and after unmatched brackets still resolve accurately` holds the patch's output to the unpatched package's. |
| `mdast-util-from-markdown@2.0.3` | `index.js`: `prepareList` adds every item's events at once (`insertions`), sorted stably, rather than splicing each one into the events. | `tests/parser-patches-cost.test.ts`: `mdast-util-from-markdown: long flat list scales linearly across 3 sizes`, on the elements its splices move; `mdast-util-from-markdown: nested lists preserve exact item exit ordering` holds the patch's output to the unpatched package's. |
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

Every patch changes each build its package publishes: `lib/` and `dev/lib/` for the micromark packages and `mdast-util-from-markdown`, `dist/index.js` and `dist/index.cjs` for `prosemirror-tables`, `prosemirror-view` and `prosemirror-history`, with `prosemirror-tables`' declarations of both, `dist/index.d.ts` and `dist/index.d.cts`, and, for `y-prosemirror`, its sources `src/lib.js`, `src/plugins/sync-plugin.js`, `src/plugins/cursor-plugin.js` and `src/plugins/undo-plugin.js`, their CommonJS build `dist/y-prosemirror.cjs`, and the declarations `dist/src/lib.d.ts` and `dist/src/plugins/sync-plugin.d.ts` of the new parameters and binding fields; `@milkdown/preset-gfm` and `@milkdown/transformer` each publish one, `lib/index.js`.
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
