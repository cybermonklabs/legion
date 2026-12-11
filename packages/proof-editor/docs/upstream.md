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

Nine of the root `package.json`'s `patchedDependencies` change the editor or its markdown parsers; the other four (`nats`, `playwright`, `@assistant-ui/react`, `@biomejs/biome`) change neither.
Each row of the table below names a patch's key, the hunks it holds, and the test rows that fail without it.
A row of `tests/heavy-bodies.test.ts` is named for its engine and its shape, `the read-only engine parses <shape> at a cost proportional to its length` and `the default mode parses <shape> at a cost proportional to its length` (`refuses` for the typed fence), so the table names the shapes.

| Patch key | Hunks | Rows that fail without it |
| --- | --- | --- |
| `micromark@4.0.2` | `initialize/document.js`: the scan of lazy lines. | `tests/heavy-bodies.test.ts`: `a quote then lines carrying no marker`, `a list item then lines carrying no marker`. |
| `micromark-core-commonmark@2.0.3` | `label-end.js`: the scan back for a bracket's opening, and `isDefined`; `list.js`: a blank line continuing a list item. | `tests/heavy-bodies.test.ts`: `a run of 15,000 brackets and as many closers`, `a typed fence whose label opens a run of brackets`, `49 items nested by indentation then blank lines`, `100 items nested by indentation then blank lines`. |
| `micromark-extension-gfm-footnote@2.1.0` | `syntax.js`: no scan back for a footnote call while no footnote is defined (`defined.length === 0`), a scan that starts where the last one stopped (`_gfmFootnoteCallStop`), and that place dropped where a call resolves (`resolveToPotentialGfmFootnoteCall`). | `tests/parser-patches-cost.test.ts`: `micromark-extension-gfm-footnote: many brackets with no footnote definition scale linearly across 3 sizes`, `micromark-extension-gfm-footnote: many brackets with a footnote definition scale linearly across 3 sizes`; `micromark-extension-gfm-footnote: footnote calls before and after unmatched brackets still resolve accurately` holds the patch's output to the unpatched package's. |
| `mdast-util-from-markdown@2.0.3` | `index.js`: `prepareList` adds every item's events at once (`insertions`), sorted stably, rather than splicing each one into the events. | `tests/parser-patches-cost.test.ts`: `mdast-util-from-markdown: long flat list scales linearly across 3 sizes`, on the elements its splices move; `mdast-util-from-markdown: nested lists preserve exact item exit ordering` holds the patch's output to the unpatched package's. |
| `@milkdown/prose@7.22.1` | `customInputRules`' `run`: a matched text of more than one character goes into the document first, through `handleTextInput`'s fifth argument, then its rule runs at its end with no text pending (`insertThenRun`), so a mark rule reads its words in the document instead of losing them; no rule runs on a text of more than one character that holds `\r` or `\n`, while the plugin's own Enter call, a single `"\n"`, keeps its former path; `compositionend` skips a text holding a line break or no text; a rule's match must cover all of the inserted or composed text, as prosemirror-inputrules requires, but may start in text already in the document | `tests/whole-text-input.test.ts`: `<words> put in whole <place> keeps Zed under its mark` for `**Zed**`, `*Zed*`, `_Zed_`, `` `Zed` `` and `~~Zed~~` at each of its three places; `**Zed** put in whole <place> saves what the same keys typed one by one save`; `d** put in whole after **Ze keeps Zed under the strong mark`; `"x **Zed**" put in whole <place> stays as it came` and `a composition of "x **Zed**" inside a paragraph runs a rule only where its match covers all of the composed text` (the coverage condition); the corresponding `**Zed**` composition row (rules at a composition's end); `"**Zed\nMore**" put in whole as one text input runs no input rule` (`run`'s line-break check); `an empty compositionend runs no input rule on existing literal delimiters` (the empty-text check); `packages/dispatch/e2e/whole-text-input.e2e.ts`: `words put in as one inserted text <place> keep every character @firefox @webkit` at its three places and its `**Zed**` copy in Chromium, Firefox and WebKit; `x **Zed** put in as one inserted text keeps its delimiters as typed text @firefox @webkit` in each engine and `x **Zed** an input method composes keeps its delimiters as typed text` in Chromium (the coverage condition) |
| `@milkdown/preset-gfm@7.22.1` | Hunk 1: a cell's alignment defaults to `"none"`, the value every reader takes as no alignment. DOM output writes `data-proof-text-align` for `"none"`, `left`, `center` and `right`, without inline style; the headless Markdown parser's `null` writes no attribute. The stylesheet styles only `center` and `right`. DOM input reads that attribute or another page's `text-align`, with any value but `left`, `center` and `right` reading as `"none"`. Hunk 2: `tablePasteRule` counts a pasted table's columns in its widest row (`Math.max`), not its last. | `tests/patched-dependencies.test.ts`: `@milkdown/preset-gfm alignment uses data-proof-text-align without inline style and round-trips through DOMParser` (hunk 1), `@milkdown/preset-gfm tablePasteRule preserves a pasted table whose last row is empty` (hunk 2); `tests/table-alignment-peers.test.ts`: `a table pasted with no alignment stores "none" in each cell, which an editor of an earlier release reads as "none" and keeps through its typing` (hunk 1). |
| `prosemirror-tables@1.8.5` | `cellsInRect`: `TableMap.cellsInRect` skips a slot of the grid that no cell fills, which the map holds as `0`, the offset of the table's first row, so a cell selection across a short or empty row holds no row as a cell; `CellSelection.content`: the slice a copy carries reads such a slot as an empty cell of the type its row holds, as `fixTable` fills it, not as the table's first row; `fixTable`'s missing-cell repair, in three parts: its `wasCut` parameter lets its caller name the rows the edit made shorter, its loop over the rows that miss cells counts only those rows, which alone keep `fixTable`'s placement (the last such row takes its cells at its start where it is the table's first row or follows the first such row), while every other short row takes its missing cells at its end, and its cell kind fills an empty row with cells of the type the row holds (`contentMatch.defaultType`); `insertCells`, which every paste of cells into a table runs, first repairs a table whose grid has a problem, in the paste's own transaction and with each missing cell at the end of its row, so the slots it reads hold no missing slot's `0`, and it writes what the same paste writes into the table repaired; the exports and declarations: `fixTable` and `normalizeSelection` exported as `__fixTable` and `__normalizeSelection` from `dist/index.js` and `dist/index.cjs` and declared in `dist/index.d.ts` and `dist/index.d.cts`, which `src/table-editing.ts` runs in place of `tableEditing`'s own repair, telling `fixTable` the rows the edit cut. | `tests/patched-dependencies.test.ts`: `prosemirror-tables cellsInRect skips a slot no cell fills, so a cell selection across a short row holds no row as a cell` (`cellsInRect`), `prosemirror-tables fixTables fills an empty table_header_row with table_header nodes in one pass` (`fixTable`'s missing-cell repair); `tests/live-headless-parity.test.ts`, under each of its three loads: `table-short-row held unrepaired <load>, from the end of h2: a drag from h2 to b selects those two cells alone, and Backspace empties them`, `table-short-row-after-a-full-row held unrepaired <load>, from the end of b: a drag from b to d selects those two cells alone, and Backspace empties them` and `table-short-row held unrepaired <load>, from the end of x: Shift+ArrowDown then Shift+ArrowRight select x, a and b, real cells alone, as a drag over the same rectangle does, and Backspace deletes their two rows, leaving the header row and one empty body row` (`cellsInRect`); `tests/copy-selected-cells.test.ts`, each of its sixteen rows: for each drag, from h2 to b and from x to b on T2 and from b to d and from a to d on T3, `<table>, a drag from <from> to <to>: the copy carries the selected cells alone, as the repaired table's copy does, and writes nothing`, and for each of its three pastes `<table>, a drag from <from> to <to>: its paste <target> writes what the repaired table's paste writes, in the editor and in the Yjs document` (`CellSelection.content`); `tests/table-short-row-paste.test.ts`: `a row missing two adjacent cells: a paste with the caret in a full row of the table writes what the same paste writes into the repaired table` and `a row missing two adjacent cells: a paste with the caret in the short row writes what the same paste writes into the repaired table` (`insertCells`), `two short rows one after the other: the editor's repair puts each missing cell at the end of its row`, `two short rows one after the other, pasted as Markdown text above a full table: the repair puts each missing cell at the end of its row`, `two short rows that one transaction inserts above a full table's body rows: the repair puts each missing cell at the end of its row` and `the same deletion above a row the table held short: the repair puts the header row's missing cell at its start and the short row's at its end` (`fixTable`'s missing-cell repair, and the exports and declarations). |
| `prosemirror-view@1.42.3` | `handlers.focus`: 1.42.9's 20 ms timer, which leaves alone a selection that moved after the focus; `editHandlers.keydown` and `DOMObserver.forceFlush`: 1.43.0's read of the page's selection and pending changes before ProseMirror handles a key (upstream 1e889aaf9c); `LeftMouseDown.done`: the delayed selection sync reads a page selection ProseMirror has not read before it writes its own. | `tests/progressive-build-host.test.ts`: `a focus of the editable while the build runs` > `keeps a caret move made right after a focus when a batch is due at once` (the focus hunk); `tests/patched-dependencies.test.ts`: `prosemirror-view editHandlers.keydown reads a caret move the page has not reported before Backspace at a paragraph's start`, `tests/keydown-selection.test.ts`: `Mod+B immediately after typing and Shift+Home bolds the DOM range, not stored marks` and `Mod+B after successive Shift+ArrowRight keys includes the last unreported letter`, and `packages/dispatch/e2e/unread-caret-keys.e2e.ts`: the rows of case A, with and without a second reader (the keydown hunks). Case B's rows pass without the keydown hunks, since `src/caret-before-enter.ts` reads the page before each Enter where the page's selection is one ProseMirror has not read, on a desktop too. `packages/dispatch/e2e/define-press.e2e.ts`: the held-sync rows, whose titles start `a double-click after a drag` and end `when the drag's selection sync runs after it` (the `LeftMouseDown.done` hunk); the matched rows beside them fail without it when the browser runs the drag's timer after the double-click. |
| `y-prosemirror@1.3.7` | `yUndoPlugin`'s state (`src/plugins/undo-plugin.js`, and the same code in `dist/y-prosemirror.cjs`): a transaction appended to a local edit (`appendedTransaction`, whose root the binding did not apply from Yjs, `isChangeOrigin`) keeps the caret its root saved (`prevSel`), which a shared Undo step stores once Yjs adds it, as prosemirror-history keeps a root's selection. Without it the step stores the caret from before the batch's last transaction, which already holds the edit, read against the Yjs document from before the edit: the authored tracker appends its mark to each keystroke, so one Undo of typed text left the caret one character past where the typing started. | `tests/typing-undo-caret.test.ts`: `a word typed inside a paragraph, then one Undo, with shared Undo with the authored tracker on: the caret is back where the typing started`, and the same row inside `a list item` and inside `a list item just indented`. |

Run a patch's rows without it in a copy of the repository: remove its key from the copy's root `package.json`, run `bun install` there, and run the rows by name (`bun test <file> -t '<row name>'`).
A row of `packages/dispatch/e2e/` runs with Playwright, in `packages/dispatch`: `bun run e2e -- e2e/unread-caret-keys.e2e.ts --project=chromium -g '\(case A\)'`.
Without the `prosemirror-tables` patch, `src/table-editing.ts` finds no `__fixTable` to import (the exports and declarations), so every row that loads the editor fails.
To run a row without one of its other changes, `cellsInRect`, `CellSelection.content`, `fixTable`'s missing-cell repair or `insertCells`, delete the hunks that hold that change from both builds' sections of the copy's `patches/prosemirror-tables@1.8.5.patch`, `dist/index.js` and `dist/index.cjs`, and keep the exports and declarations, so `src/table-editing.ts` still imports `__fixTable` and `__normalizeSelection`; then run `bun install` there and the row by name.
`fixTable`'s missing-cell repair is removed whole, its `wasCut` parameter, its loop and its cell kind together: its loop without the parameter reads a `wasCut` that is not defined.
Without that repair, run its rows by name and never `tests/paste-matrix.test.ts`, whose cases of a pasted table with an empty first row then loop forever, synchronously, where no timeout of Bun's can end them.

Every patch changes each build its package publishes: `lib/` and `dev/lib/` for the micromark packages and `mdast-util-from-markdown`, and `dist/index.js` and `dist/index.cjs` for `prosemirror-tables` and `prosemirror-view`, with `prosemirror-tables`' declarations of both, `dist/index.d.ts` and `dist/index.d.cts`; `@milkdown/preset-gfm` and `@milkdown/prose` each publish one, `lib/index.js`, and `y-prosemirror` publishes `src/` and `dist/y-prosemirror.cjs`.
CI's frozen install (`bun install --frozen-lockfile`) applies every hunk to both builds, and fails if either has drifted from what its hunk expects.
Bun's test runtime reads one build of each pair, `lib/` and `dist/index.js`, so the rows above hold that one; Vite resolves the `development` export condition, which is `dev/lib/`; both read `y-prosemirror`'s `src/`, its `import` condition.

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

`src/outliner-folds.ts`'s `FoldDecorations` extends prosemirror-view's `@internal` constructor, `new DecorationSet(local, children)`, and calls its `@internal` `DecorationSet.prototype.eq`.
prosemirror-view's own set makes each keystroke beside a large fold cost time that grows with the square of the hidden blocks, and the class's comment names the three places.
A bump of `prosemirror-view` reads both in the new version's `dist/index.js` before it lands.
`tests/outliner.test.ts`'s `folds write no Yjs update or undo step, map across edits, and reveal around a caret` fails where the constructor no longer takes `(local, children)`, since no block is then drawn hidden.
