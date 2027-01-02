**Outcome:** text that people type in Dispatch's page reads back as it stands on the screen, also where it ends in a space before bold or italic words, code, a link or a picture.

**Why:** Milkdown's own text handler writes a text that ends in a space with no escape at all. A page that held `\# note **x**` saved `# note **x**`, and the next reader saw a heading. Escaped code, tags, links, struck words, footnote names, checkboxes and the pipes of a table went the same way, and a space at the end of a paragraph was lost (INFRA-10563, cause 1 of its plan).

**Change:**
- The page and the headless engine take their Markdown writer's settings from one object, `markdownWriterSettings` in `src/markdown-writer.ts`. Neither names a handler of its own.
- A paragraph, a heading or a table cell is written in two spellings: the one that the page writes today, and the one with every escape. Where the two differ, both are read in their place, and the page's spelling stays where they read alike. Otherwise the escaped one goes out. So `a [b] **c**` keeps its bytes, and `a \[b](c) **d**` keeps its backslash.
- "In their place" is the paragraph's list item with its checkbox, or its table cell, with the footnotes that the text names (`src/engine-reader.ts`). Nothing else of the document is read.
- Bold or italic words that a person types right before a letter keep their mark. The page saved `**<span…>Zed</span>**Bravo`, which reads back as literal stars. It now saves `&#x42;ravo` after them. An expectation in `tests/whole-text-input.test.ts` held the old text, with the span taken out, and changes with it.
- The headless engine writes the page's plainer spelling too where that reads back. Eight documents of `pmdoc/testdata/fixtures.json` and the `tab-end` rows of `span-escape.json` hold it.

**Proven by:**
- **The sample of 6,501 texts** (6,450 and the 51 of the causes), written by the page of each checkout, base `3e0f77b897b1` against the earlier head `0c2ef44a2e`: run `20270102T042239Z-0c2ef44a2e45-d9fb`. Of 4,001 texts that were alike in every reading at the base, none changed a byte, and none is stored at one side only. Of 4,194 texts whose page spelling read back right at the base, none changed and none reads worse. 30 more read back right.
- **The first run over all 113,587 texts** and the 51, also at `0c2ef44a2e`: run `20270102T042239Z-0c2ef44a2e45-88af`. `judge.py` counts 113,638 texts over the 128 parts, so none is missing. Of 68,881 texts that were alike at the base, **7 changed a byte**. None is stored at one side only.
- **Why the 7 changed, and the repair.** Each holds a byte order mark before a list marker. A parser drops that mark at the start of a file, and the writer reads each paragraph alone, as a file of its own. So `<mark>- [x] done` looked like a checkbox, and the escaped spelling went out without need. `behindAFilesStart` in `src/engine-reader.ts` puts a second mark before it, and the parser drops that one. Of the 635 texts that hold such a mark, 484 read back right at the base, and with the repair none of them changes.
- **The second run over all 113,587 texts** and the 51, at `9bfb06818f`, the head with the repair: run `20270102T045108Z-9bfb06818f75-f8c5`. `judge.py` counts 113,638 texts, so none is missing. Of 68,881 texts that were alike at the base, **0 changed a byte**, and 0 are stored at one side only. The page's own text reads back with other words for 3,744 texts, against 4,052 at the base. The texts that keep their words and lose only their spacing went from 3,703 to 3,708. The scripts and the counts are attached to INFRA-10563 as `page-writer-comparison.tar.gz`.
- **What else a paragraph read alone could miss.** `tests/page-writer.test.ts` covers front matter (two paragraphs `---` with a space behind), a text that would become a link definition for another paragraph, a footnote name in a document that has that footnote, a checkbox in its item, and a pipe in its cell. A written document holds no link definition, because the reader turns each into links.
- **`tests/page-writer.test.ts`.** Seventeen texts go through a live editor and read back as they were. Each of them reads back otherwise on the base. Nine plain texts keep their bytes, each beside an empty paragraph. The page and the headless engine write the same text for the 437 documents of `fixtures.json` and the 53 of `span-escape.json`.
- **The tests whose expectations changed,** in the pod: `span-escape` and the seven `hard-break-before-html` files (257 pass), the two `whole-text-input` files (167 pass), and Go's `TestRenderMatchesMilkdownForFixtures` and `TestSpanEscape…` (ok).
- **The web tests that write Markdown with the headless engine** (`markdown-serializer`, `list-item-writers`, `joined-links`, `github-snippets`): 61 pass.
- **The web build** at the base and at `0c2ef44a2e`: the same 223 files but for one name. The chunk `hard-break-before-html` is now `markdown-writer`, and `shell.stub.e2e.ts` names it.

**Not proven:**
- 249 texts of the sample still read back otherwise in the editor (279 at the base). They belong to the other causes of the plan.
- The browser test `shell.stub.e2e.ts` did not run with the new chunk name.
- In one remote run under gVisor, three parts of `//packages/proof-editor:bun_test` passed their limit of 60 s (`main_2`, `main_6`, `hard_break_before_html_grid_5`), and `pmdoc_counted_test` passed its cap. CI's `ci` job at `0c2ef44a2e` failed in one of 340 targets, which was none of these, and whose expectation is corrected. I have not timed these parts at the base.
- Writing takes longer. The headless engine wrote the repository's largest documents (240 to 880 KB) in 0.2 to 1.5 s, where the base took 0.1 to 1.3 s. That is five runs each on a busy pod, so it gives the order of size and no exact ratio.

## Contract change census

The changed contract is the Markdown that the editor and the headless engine write. The searches are `git grep` at the head over `packages`, `scripts`, `plugins`, `tools` and `docs`.

- **Producers:** `src/lib.ts` (the page) and `src/lib-headless.ts`. A search for `remark-stringify`, `mdast-util-to-markdown` and `remarkStringifyOptionsCtx` finds no other writer outside tests.
- **Callers of the headless writer** (`serializeMarkdown`): the web app's `markdown-serializer.ts`, and `gen.ts` and `compare-writers.ts` of `pmdoc/gen`. None holds a spelling of its own.
- **Readers of the text:** Go's `pmdoc.Parse` and the two engines read both spellings already, and need no change. The sample reads each written text with Go and with the editor.
- **Readers of the fixtures** (`rendered_by_milkdown`): Go's `render_test.go`, `span-escape.test.ts` and the web app's `pmdoc-fixtures.ts`. Go's comparison now takes `]\(u)` as it takes `](u)`.
- **Rollout:** no order. An older page goes on writing its own spelling, and every reader takes both.

Checks: `dispatch results --issue INFRA-10563` at 9bfb06818f756a3bb9b11de66c03e21a4dbc7a90
