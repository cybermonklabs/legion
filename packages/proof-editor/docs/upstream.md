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

Seven of the root `package.json`'s `patchedDependencies` change the editor or its markdown parsers; the other four (`nats`, `playwright`, `@assistant-ui/react`, `@biomejs/biome`) change neither.
Each row of the table below names a patch's key, the hunks it holds, and the test rows that fail without it.
A row of `tests/heavy-bodies.test.ts` is named for its engine and its shape, `the read-only engine parses <shape> at a cost proportional to its length` and `the default mode parses <shape> at a cost proportional to its length` (`refuses` for the typed fence), so the table names the shapes.

| Patch key | Hunks | Rows that fail without it |
| --- | --- | --- |
| `micromark@4.0.2` | `initialize/document.js`: the scan of lazy lines. | `tests/heavy-bodies.test.ts`: `a quote then lines carrying no marker`, `a list item then lines carrying no marker`. |
| `micromark-core-commonmark@2.0.3` | `label-end.js`: the scan back for a bracket's opening, and `isDefined`; `list.js`: a blank line continuing a list item. | `tests/heavy-bodies.test.ts`: `a run of 15,000 brackets and as many closers`, `a typed fence whose label opens a run of brackets`, `49 items nested by indentation then blank lines`, `100 items nested by indentation then blank lines`. |
| `micromark-extension-gfm-footnote@2.1.0` | `syntax.js`: no scan back for a footnote call while no footnote is defined (`defined.length === 0`), a scan that starts where the last one stopped (`_gfmFootnoteCallStop`), and that place dropped where a call resolves (`resolveToPotentialGfmFootnoteCall`). | `tests/parser-patches-cost.test.ts`: `micromark-extension-gfm-footnote: many brackets with no footnote definition scale linearly across 3 sizes`, `micromark-extension-gfm-footnote: many brackets with a footnote definition scale linearly across 3 sizes`; `micromark-extension-gfm-footnote: footnote calls before and after unmatched brackets still resolve accurately` holds the patch's output to the unpatched package's. |
| `mdast-util-from-markdown@2.0.3` | `index.js`: `prepareList` adds every item's events at once (`insertions`), sorted stably, rather than splicing each one into the events. | `tests/parser-patches-cost.test.ts`: `mdast-util-from-markdown: long flat list scales linearly across 3 sizes`, on the elements its splices move; `mdast-util-from-markdown: nested lists preserve exact item exit ordering` holds the patch's output to the unpatched package's. |
| `@milkdown/preset-gfm@7.22.1` | Hunk 1: a cell's alignment written as `data-proof-text-align` and read back from it, with no inline style; hunk 2: `tablePasteRule` counts a pasted table's columns in its widest row (`Math.max`), not its last. | `tests/patched-dependencies.test.ts`: `@milkdown/preset-gfm alignment uses data-proof-text-align without inline style and round-trips through DOMParser` (hunk 1), `@milkdown/preset-gfm tablePasteRule preserves a pasted table whose last row is empty` (hunk 2). |
| `prosemirror-tables@1.8.5` | Hunk 1: `TableMap.cellsInRect` skips a slot of the grid that no cell fills, which the map holds as `0`, the offset of the table's first row, so a cell selection across a short or empty row holds no row as a cell; hunk 2: `CellSelection.content`, the slice a copy carries, reads such a slot as an empty cell of the type its row holds, as `fixTable` fills it, not as the table's first row; hunk 3: `fixTable`: an empty row is filled with cells of the type the row holds (`contentMatch.defaultType`). | `tests/patched-dependencies.test.ts`: `prosemirror-tables cellsInRect skips a slot no cell fills, so a cell selection across a short row holds no row as a cell` (hunk 1), `prosemirror-tables fixTables fills an empty table_header_row with table_header nodes in one pass` (hunk 3); `tests/live-headless-parity.test.ts`, under each of its three loads: `table-short-row held unrepaired <load>, from the end of h2: a drag from h2 to b selects those two cells alone, and Backspace empties them`, `table-short-row-after-a-full-row held unrepaired <load>, from the end of b: a drag from b to d selects those two cells alone, and Backspace empties them` and `table-short-row held unrepaired <load>, from the end of x: Shift+ArrowDown then Shift+ArrowRight select x, a and b, real cells alone, as a drag over the same rectangle does, and Backspace deletes their two rows, leaving the header row and one empty body row` (hunk 1); `tests/copy-selected-cells.test.ts`, each of its sixteen rows: for each drag, from h2 to b and from x to b on T2 and from b to d and from a to d on T3, `<table>, a drag from <from> to <to>: the copy carries the selected cells alone, as the repaired table's copy does, and writes nothing`, and for each of its three pastes `<table>, a drag from <from> to <to>: its paste <target> writes what the repaired table's paste writes, in the editor and in the Yjs document` (hunk 2). |
| `prosemirror-view@1.42.3` | `handlers.focus`: 1.42.9's 20 ms timer, which leaves alone a selection that moved after the focus; `editHandlers.keydown` and `DOMObserver.forceFlush`: 1.43.0's read of the page's selection and pending changes before ProseMirror handles a key (upstream 1e889aaf9c). | `tests/progressive-build-host.test.ts`: `a focus of the editable while the build runs` > `keeps a caret move made right after a focus when a batch is due at once` (the focus hunk); `tests/patched-dependencies.test.ts`: `prosemirror-view editHandlers.keydown reads a caret move the page has not reported before Backspace at a paragraph's start`, `tests/keydown-selection.test.ts`: `Mod+B immediately after typing and Shift+Home bolds the DOM range, not stored marks` and `Mod+B after successive Shift+ArrowRight keys includes the last unreported letter`, and `packages/dispatch/e2e/unread-caret-keys.e2e.ts`: the rows of case A, with and without a second reader (the keydown hunks). Case B's rows pass without the keydown hunks, since `src/caret-before-enter.ts` reads the page before each Enter where the page's selection is one ProseMirror has not read, on a desktop too. |

Run a patch's rows without it in a copy of the repository: remove its key from the copy's root `package.json`, run `bun install` there, and run the rows by name (`bun test <file> -t '<row name>'`).
A row of `packages/dispatch/e2e/` runs with Playwright, in `packages/dispatch`: `bun run e2e -- e2e/unread-caret-keys.e2e.ts --project=chromium -g '\(case A\)'`.
Without the `prosemirror-tables` patch, run its rows by name and never `tests/paste-matrix.test.ts`, whose cases of a pasted table with an empty first row then loop forever (hunk 3), synchronously, where no timeout of Bun's can end them.

Every patch changes each build its package publishes: `lib/` and `dev/lib/` for the micromark packages and `mdast-util-from-markdown`, and `dist/index.js` and `dist/index.cjs` for `prosemirror-tables` and `prosemirror-view`; `@milkdown/preset-gfm` publishes one, `lib/index.js`.
CI's frozen install (`bun install --frozen-lockfile`) applies every hunk to both builds, and fails if either has drifted from what its hunk expects.
Bun's test runtime reads one build of each pair, `lib/` and `dist/index.js`, so the rows above hold that one; Vite resolves the `development` export condition, which is `dev/lib/`.

`tests/patched-dependencies.test.ts` holds the patches to the lockfile and to this page: `every patchedDependencies key in root package.json resolves in bun.lock packages` fails for a key whose version `bun.lock` no longer resolves, a patch Bun would apply to nothing, and `every editor and parser patch in root package.json is listed in docs/upstream.md with named test rows` fails for an editor or parser patch the table above leaves out, or a test file it names that does not exist.

`@milkdown/plugin-clipboard` carries no patch: the paste behaviour its patch held is `src/clipboard-paste.ts`, and `tests/clipboard-paste.test.ts`'s first row fails if a patch of that package comes back holding a `legion:` region.

## The prosemirror-view internals the folds read

`src/outliner-folds.ts`'s `FoldDecorations` extends prosemirror-view's `@internal` constructor, `new DecorationSet(local, children)`, and calls its `@internal` `DecorationSet.prototype.eq`.
prosemirror-view's own set makes each keystroke beside a large fold cost time that grows with the square of the hidden blocks, and the class's comment names the three places.
A bump of `prosemirror-view` reads both in the new version's `dist/index.js` before it lands.
`tests/outliner.test.ts`'s `folds write no Yjs update or undo step, map across edits, and reveal around a caret` fails where the constructor no longer takes `(local, children)`, since no block is then drawn hidden.
