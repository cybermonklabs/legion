**Outcome:** Dispatch's editor shows the text that the server stores for a link definition that nothing uses, a lone carriage return, HTML over two lines and a list item beside a link definition.

**Why:** The browser and the Go server each read Markdown with a parser of their own, and four kinds of text gave two different documents (INFRA-10563, causes 2 to 5 of its plan). The worst lost words: a text such as `[spec]: https://example.com` stood in the stored document, and the editor dropped the line.

**Change:**
- A link definition stays as a paragraph of its source, with its web addresses linked, unless it is the first of its name and a picture, a link that holds text, or a link around one picture uses it. That is the rule of `readLinkDefinitions` in the Go server.
- `\r\n` and a lone `\r` are line endings. A written `&#13;` still gives the character itself.
- An HTML tag or comment over several lines in a paragraph or a heading keeps no indentation on its later lines.
- A list item that holds a link definition has the spacing that the server gives it after the definition becomes text or goes.
- Two or more spaces at the end of a line of an unused definition stay a hard break, as in any paragraph.
- `packages/proof-editor` no longer imports `remark-inline-links`. Its new `src/link-definitions.ts` does that work, and `mdast-util-gfm-autolink-literal` and `micromark-util-decode-string` become direct dependencies at the versions the lockfile already had.

**Proven by:**
- `tests/reads-as-the-server.test.ts` holds 69 texts with the document that the Go server stored for each. The strict engine, the read-only engine and `setMarkdown` of the live editor read each one as stored. With the sources of 3e0f77b897b1, 10 of its 13 tests fail. The 3 that pass there hold what must not change: definitions that something uses, and an item that holds no definition itself.
- A comparison of 6,450 texts in the page, at b31ab9a33949992744ee725da157eb9d5ed66beb against 3e0f77b897b1. Dispatch stores 4,640 of them. The editor reads 200 of those otherwise at the base, and 4 now. Of the 4,001 texts that both read and write alike at the base, 0 changed.
- The same comparison over all 113,587 texts of 2 January, at b31ab9a33949992744ee725da157eb9d5ed66beb. Dispatch stores 80,068 of them. The editor reads 3,735 of those as another document at the base, and 28 now. Of the 68,881 texts that both read and write alike at the base, 0 changed. [The comment with the counts](https://github.com/cybermonklabs/legion/pull/22261#issuecomment-8299425241) has each row.

**Not proven:**
- Cause 29 of the plan is left. Where a *used* definition has a title over two lines, such as `[r]: /u (a` and then ` b)`, Go keeps the indentation of the second line in the title and the editor drops it, as Markdown does. This change leaves it alone, because the repair belongs in Go.
- A definition whose address holds a control character (`[x]: a\x01b`) is a definition for Go and plain text for the editor, as before.
- The spacing of a list item around a definition still differs in some nests of lists, quotes, footnotes and typed blocks. They are work for the last pull request of the plan. The reviewer's generators give 15,631 texts that the server stores, and the editor reads 293 of them otherwise at this head. All 293 read otherwise at the base too: 278 are the titles of cause 29, 10 are this spacing, 2 are cause 22, 2 are a box such as `[x]` that the last pull request repairs, and in 1 Go looks wrong.
- The 4 texts of the smaller comparison that still read otherwise are causes 21 and 22 of the plan, which belong in Go's reader. Of the 30 that are left in the larger one (28 as another document and 2 with other list spacing), 27 have these two causes. 3 have a cause that the plan does not name yet, and they read otherwise at the base too.
- Both comparisons ask Go's parser (`pmdoc`) alone. Some texts hold an `ask` with something that it may not hold, such as a second list or text after its options. `pmdoc` takes them, and Dispatch refuses them before it stores them (`seedOf` in `docs/whole_text_writes.go`, with `AskWrittenContentError`). The editor reads 5 of 13 such texts in the smaller comparison otherwise, and 103 of 222 in the larger one, before and after this change.
- The page still writes a carriage return as it is, so a text with `&#13;` loses it when the page writes the text and either side reads it back. Before this change the editor alone read it back. A writer task of the plan repairs that.

## Contract change census

The changed contract is the document that the editor's parse gives for these texts.

- Producers: `parseMarkdown` of `src/lib-headless.ts`, and in `src/lib.ts` the shared parser that a paste uses and `setMarkdown`. All three take their steps from the one list in `src/remark-plugins.ts`.
- Readers: the web app's `features/refs` (`markdown-parse.worker.ts`, `markdown-serializer.ts`), which draws comments and previews with the read-only engine; `packages/dispatch/e2e/engine-reading.ts`; and `pmdoc/gen`. Each takes whatever tree the engine gives, so none needs a change. Search: `parseMarkdown(` in `packages/`, without tests.
- Order of release: none. The server already stores these documents, and stored documents do not change.

## Verification

At b31ab9a33949992744ee725da157eb9d5ed66beb, in the pod:
- `packages/proof-editor`: `bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline <file>` passes for `tests/` `reads-as-the-server` (13), `read-only-directives` (33), `live-headless-parity` (74), `markdown-round-trip-corpus` (3), `hard-break-before-html` (158), `html-flow` (60), `task-check-outside-item` (110), `leaf-marks` (6), `empty-list-paragraph` (101), `directive-like-text` (5) and `headless-schemas` (1), and for `src/tests/` `reference-links-import` (5) and `block-schema` (31).
- `git apply --check` takes the three patches of `packages/dispatch/e2e/planted-faults` that touch `packages/proof-editor`, and `e2e/task-drawing/hiding-off.patch`.

At the same head, on the build cluster:
- `bazel test` of `//packages/proof-editor:bun_test` and `//packages/proof-editor:typecheck`: 26 of 26 targets passed.

Not run at this head: the browser tests of `packages/dispatch`.

At 606f5a8b34998c27eeebcc911cc7c023b9386478:
- `bazel test` of `//packages/dispatch:bun_test`, `:bundle_budget_test`, `:typecheck_app` and `//packages/envoy/internal/dispatch/pmdoc/gen:differential`: 143 of 143 targets passed.

Changed tests, and why:
- `tests/hard-break-before-html.test.ts`, `tests/hard-break-before-html-grid.ts`, and the Go test that writes the grid's data, `hard_break_before_html_grid_test.go` with `testdata/hard-break-before-html-grid.json`. They stated the editor's old reading of a tag over several lines: where a writer puts four spaces before a later line, the editor kept one of them, and Go keeps none. Each new expectation is what Go reads: the Go test takes it from `laterLinesBare`, its own rule for Go's reading. In the data, only the fields with the editor's reading changed, and `editorEngineHTML` went, because it is now always equal to `engineHTML`. No text was added.
- Three tests of `tests/read-only-directives.test.ts` used an unused definition as a last line that draws nothing. They now use the definition, so they still test a last line that draws nothing.

Checks: `dispatch results --issue INFRA-10563` at b31ab9a33949992744ee725da157eb9d5ed66beb. No check of the issue applies to this branch.
