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

## Resolving the modules

The packed `package.json` carries an `exports` key for each module, `./src/<module>`, which every resolver reads: its `types` condition names a declaration under `types/`, and its `bun` and `default` conditions name the source.
So Bun and Vite run the fork's sources, and no consumer restates a path to them.
No TypeScript program may open the fork's sources, which do not type-check, and none does: tsc takes the `types` condition.
`scripts/build-upstream-tarball.ts` generates those declarations from the pinned sources when it packs the tarball, and nobody edits them.

## Editor and parser patches

Eight of the root `package.json`'s `patchedDependencies` change the editor or its markdown parsers or writer; the other four (`nats`, `playwright`, `@assistant-ui/react`, `@biomejs/biome`) change neither.
Each row of the table below names a patch's key, the hunks it holds, and the test rows that fail without it.
A row of `tests/heavy-bodies.test.ts` is named for its engine and its shape, `the read-only engine parses <shape> at a cost proportional to its length` and `the default mode parses <shape> at a cost proportional to its length` (`refuses` for the typed fence), so the table names the shapes.

| Patch key | Hunks | Rows that fail without it |
| --- | --- | --- |
| `micromark@4.0.2` | `initialize/document.js`: the scan of lazy lines. | `tests/heavy-bodies.test.ts`: `a quote then lines carrying no marker`, `a list item then lines carrying no marker`. |
| `micromark-core-commonmark@2.0.3` | `label-end.js`: the scan back for a bracket's opening, and `isDefined`; `list.js`: a blank line continuing a list item. | `tests/heavy-bodies.test.ts`: `a run of 15,000 brackets and as many closers`, `a typed fence whose label opens a run of brackets`, `49 items nested by indentation then blank lines`, `100 items nested by indentation then blank lines`. |
| `micromark-extension-gfm-footnote@2.1.0` | `syntax.js`: no scan back for a footnote call while no footnote is defined (`defined.length === 0`), a scan that starts where the last one stopped (`_gfmFootnoteCallStop`), and that place dropped where a call resolves (`resolveToPotentialGfmFootnoteCall`). | `tests/parser-patches-cost.test.ts`: `micromark-extension-gfm-footnote: many brackets with no footnote definition scale linearly across 3 sizes`, `micromark-extension-gfm-footnote: many brackets with a footnote definition scale linearly across 3 sizes`; `micromark-extension-gfm-footnote: footnote calls before and after unmatched brackets still resolve accurately` holds the patch's output to the unpatched package's. |
| `mdast-util-from-markdown@2.0.3` | `index.js`: `prepareList` adds every item's events at once (`insertions`), sorted stably, rather than splicing each one into the events. | `tests/parser-patches-cost.test.ts`: `mdast-util-from-markdown: long flat list scales linearly across 3 sizes`, on the elements its splices move; `mdast-util-from-markdown: nested lists preserve exact item exit ordering` holds the patch's output to the unpatched package's. |
| `mdast-util-to-markdown@2.1.2` | `lib/handle/inline-code.js`: code that holds a line ending and no blank line has each line ending decided by `lineEndings`, from the last back: a space where an `atBreak` pattern matches the text after it as written, a CRLF as one space; the closing fence counts as text of a last line of spaces and tabs, which the backtick pattern matches, so a last line ending with nothing but spaces and tabs after it is a space too. The scan it replaces there skipped a line whose line ending a match took as the character after its marker, and a line right after a CRLF it made one space, and never saw the fence, which at three backticks or more opened a fenced code block that took the blocks after the code. In every container, a line ending no pattern matches at is a space too where the line after it, as written and past the whitespace `trimStart` takes off, opens a directive Go's reader or the browser's refuses in a paragraph (`refusesDirective`): `::` and a name's character, three colons that are neither `:::` alone nor a typed block's opening holding no CR after whitespace other than spaces and tabs, or `:` and a name's character on a line holding `{`, as `paragraphDirectiveReason` in `packages/envoy/internal/dispatch/pmdoc/directive.go` and `unsupportedDirectiveReason` in `src/block-schema.ts` read such a line: to the next `\n`, so a CRLF's CR is its last character, on past a line ending written as a space and past a CR alone, and past the closing fence into the text written after the span. Inside phrasing that text is not written yet, so the span writes a mark for each line ending and one before its closing fence, U+FDD0 then U+FDD1 or U+FDD2, and the outermost phrasing, which holds the span's whole markdown line, past the closing of an emphasis, a strikethrough or a link around the span and a link's destination and title, writes the marks out once all of it is written, from the last span back, so a later span's line ending written as a space keeps its text on the line and one it keeps ends the line (`withCodeSpanLines`, `writeCodeSpanLines`). The first code unit of the two marks stands nowhere else in them, so no two places that hold a mark overlap, and phrasing whose text holds a mark is written again with marks it does not hold, which every markdown leaves: the code unit it holds least often, then, one at a time, the unit that least often follows those, until two units follow them nowhere (`unheldMarks`). `lib/util/container-phrasing.js`: the outermost phrasing writes itself through `withCodeSpanLines`, and the next child that a handler without a peek writes, to read its first character, drops the spans that writing held. Code holding a blank line is scanned as before. Go's renderer decides a line ending by a rule of its own: a space only where the line after it, as Go writes it, changes the paragraph (`packages/envoy/internal/dispatch/pmdoc/code_span_lines.go`), so the two writers can write otherwise a line ending before a line a pattern matches that changes nothing, and each reads the other's bytes back as the same code; both are held to the rows of `packages/envoy/internal/dispatch/pmdoc/testdata/code-span-lines.json`. | `tests/code-span-lines.test.ts`: `in a quote: a marker's own line ending before another marker, as both writers write it`, `in a quote: a CRLF before two markers, as both writers write it`, `at the top level: an asterisk whose line ending follows it, as both writers write it`, `at the top level: a pipe before a pipe, as the editor writes it`, `at the top level: a last line ending, as the editor writes it`, `a text directive, as both writers write it` at the top level and in a quote, `at the top level: a leaf directive after a no-break space, as both writers write it`, `at the top level: a typed block's opening after a no-break space before a CRLF, as both writers write it`, `a line ending, a tab and a space, as the editor writes it` at the top level and in a quote, and `a backtick and two backticks before a last line ending, as both writers write it` and `a backtick and two backticks before a last CRLF, as both writers write it` under each of `at the top level`, `in a quote`, `in an ordered list item` and `in a footnote definition`; `tests/code-span-closing-fence.test.ts`: its four rows, at the top level and in a quote for the code ``` `a``\n ``` and ``` `a``\r\n ```; `tests/code-span-directive-suffix.test.ts`: `a code line with a brace after the span remains readable`; `tests/code-span-line-context.test.ts`: its ten rows named `… is written on one line`. |
| `@milkdown/preset-gfm@7.22.1` | Hunk 1: a cell's alignment written as `data-proof-text-align` and read back from it, with no inline style; hunk 2: `tablePasteRule` counts a pasted table's columns in its widest row (`Math.max`), not its last. | `tests/patched-dependencies.test.ts`: `@milkdown/preset-gfm alignment uses data-proof-text-align without inline style and round-trips through DOMParser` (hunk 1), `@milkdown/preset-gfm tablePasteRule preserves a pasted table whose last row is empty` (hunk 2). |
| `prosemirror-tables@1.8.5` | Hunk 1: `TableMap.cellsInRect` skips a slot of the grid that no cell fills, which the map holds as `0`, the offset of the table's first row, so a cell selection across a short or empty row holds no row as a cell; hunk 2: `fixTable`: an empty row is filled with cells of the type the row holds (`contentMatch.defaultType`). | `tests/patched-dependencies.test.ts`: `prosemirror-tables cellsInRect skips a slot no cell fills, so a cell selection across a short row holds no row as a cell` (hunk 1), `prosemirror-tables fixTables fills an empty table_header_row with table_header nodes in one pass` (hunk 2); `tests/live-headless-parity.test.ts`, under each of its three loads: `table-short-row held unrepaired <load>, from the end of h2: a drag from h2 to b selects those two cells alone, and Backspace empties them`, `table-short-row-after-a-full-row held unrepaired <load>, from the end of b: a drag from b to d selects those two cells alone, and Backspace empties them` and `table-short-row held unrepaired <load>, from the end of x: Shift+ArrowDown then Shift+ArrowRight select x, a and b, real cells alone, as a drag over the same rectangle does, and Backspace deletes their two rows, leaving the header row and one empty body row` (hunk 1). |
| `prosemirror-view@1.42.3` | `handlers.focus`: 1.42.9's 20 ms timer, which leaves alone a selection that moved after the focus; `editHandlers.keydown` and `DOMObserver.forceFlush`: 1.43.0's read of the page's selection and pending changes before ProseMirror handles a key (upstream 1e889aaf9c). | `tests/progressive-build-host.test.ts`: `a focus of the editable while the build runs` > `keeps a caret move made right after a focus when a batch is due at once` (the focus hunk); `tests/patched-dependencies.test.ts`: `prosemirror-view editHandlers.keydown reads a caret move the page has not reported before Backspace at a paragraph's start`, and `packages/dispatch/e2e/unread-caret-keys.e2e.ts`: the rows of case A, with and without a second reader (the keydown hunks). Case B's rows pass without the keydown hunks, since `src/caret-before-enter.ts` reads the page before each Enter where the page's selection is one ProseMirror has not read, on a desktop too. |

After its `atBreak`, closing-fence and directive decisions, the inline-code patch checks whether a paragraph's emitted opening line would open a fenced code block.
Only for such a span, it joins the remaining line endings before the code's first backtick, so that backtick prevents the opening fence from opening a block.
The check runs after the phrasing's markers are resolved, and leaves every other span's bytes unchanged.
`lib/handle/paragraph.js` tells it when a task checkbox already protects the first line; later lines still need the check.
`tests/code-span-line-context.test.ts` and Go's `TestCodeSpanBrowserOpeningFencesKeepTheirParagraphs` share the literal outputs and expected code in `packages/envoy/internal/dispatch/pmdoc/testdata/code-span-opening-lines.json`, including the following blocks.
Go likewise judges a line-start span's opening fence as emitted, rather than assuming that an earlier code line ending can absorb it; its CRLF probe applies the paragraph-only typed-opener refusal to Go's reading alone.

Run a patch's rows without it in a copy of the repository: remove its key from the copy's root `package.json`, run `bun install` there, and run the rows by name (`bun test <file> -t '<row name>'`).
A row of `packages/dispatch/e2e/` runs with Playwright, in `packages/dispatch`: `bun run e2e -- e2e/unread-caret-keys.e2e.ts --project=chromium -g '\(case A\)'`.
Without the `prosemirror-tables` patch, run its rows by name and never `tests/paste-matrix.test.ts`, whose cases of a pasted table with an empty first row then loop forever (hunk 2), synchronously, where no timeout of Bun's can end them.

Every patch changes each build its package publishes: `lib/` and `dev/lib/` for the micromark packages and `mdast-util-from-markdown`, and `dist/index.js` and `dist/index.cjs` for `prosemirror-tables` and `prosemirror-view`; `@milkdown/preset-gfm` publishes one, `lib/index.js`, and `mdast-util-to-markdown` one, `lib/`.
CI's frozen install (`bun install --frozen-lockfile`) applies every hunk to both builds, and fails if either has drifted from what its hunk expects.
Bun's test runtime reads one build of each pair, `lib/` and `dist/index.js`, so the rows above hold that one; Vite resolves the `development` export condition, which is `dev/lib/`.

`tests/patched-dependencies.test.ts` holds the patches to the lockfile and to this page: `every patchedDependencies key in root package.json resolves in bun.lock packages` fails for a key whose version `bun.lock` no longer resolves, a patch Bun would apply to nothing, and `every editor and parser patch in root package.json is listed in docs/upstream.md with named test rows` fails for an editor or parser patch the table above leaves out, or a test file it names that does not exist.

`@milkdown/plugin-clipboard` carries no patch: the paste behaviour its patch held is `src/clipboard-paste.ts`, and `tests/clipboard-paste.test.ts`'s first row fails if a patch of that package comes back holding a `legion:` region.
