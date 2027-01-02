**Outcome:** A list in a quote keeps its items as close together or as far apart as they are, whatever stands below it, when a person saves a page in Dispatch. So do the lists in the footnotes and panels in or around that quote.

**Why:** The parser counts blank lines below a quoted list as lines of the list, so they set its spacing. The page's Markdown writer did not know that. It spread tight items apart where a quote, another list or a footnote followed, and it drew spaced items together between two items and at the end of the quote. In a tight item, a paragraph below such a list or footnote ran into its last words. An empty item right below an item's words read back as an asterisk in the text. INFRA-10563, causes 11, 51 and 55 of its plan.

**Change:**

- Below a list in a quote, the page and the headless engine write as many blank lines as its spacing needs: none for a tight list before a quote, a list or a footnote, and up to three in a panel.
- The same holds between two items, and where the list ends its quote, its footnote or its panel.
- An item that holds such a list keeps its own spacing: a blank line that belongs to the inner list no longer counts for it.
- In a tight item, a paragraph, a table or an underlined heading stays apart from the list or the footnote above it. Where that list ends in a block of HTML, nothing has to stay apart; the engine's own reader says what such a block is.
- Two quotes in a row in an item that is not spaced stay two quotes, with one blank line between them. Before, they read back as one. The item becomes spaced, as in the server's text.
- Below an empty item that stands in another item, the page writes no blank line to show its spacing, because the server refuses the text with that line. The spacing of such an item is lost, as before.
- An empty item right below an item's words stays a list item, by itself and as the first thing in a quote or a footnote: `"* w\n  >\n  > *\n"`. Before, its marker became a part of the text, and nothing refused it. An empty paragraph above an item's words goes: `"* w\n  * x\n"`.
- A text that reads back right today keeps its bytes.
- The server stores those texts. Its own writer writes the same lists with the same spacing; before, it refused some of them or spaced them otherwise.

The page's rules are in `packages/proof-editor/src/quoted-list-spacing.ts`, and the rule for an empty item below words is in `empty-list-paragraph.ts`, with one step in `footnote-writer.ts`. The handlers of lists and footnotes are wrapped too, because a join is asked only between two blocks, and a list can end its quote. The server's rules are in `packages/envoy/internal/dispatch/pmdoc/list_marking.go`, under the same names. Six documents in `pmdoc/testdata/lists-made-in-the-page.json` hold both writers to one reading.

**Proven by:** `tests/written-lists.test.ts` writes each form with the headless engine, reads it back as an equal document, and gets the same text from a live editor. Broken on purpose in 60 ways, one at a time, the code fails a test in 57 of them. The other three are conditions for an item that opens with a footnote. They change a text only once #22544 is merged too, where they keep right texts as they are.

The change was also compared with the writer below it (#22303 and #22261 without this change) on generated texts, each written and read back:

| Texts | Read back right before, same bytes now | Read back right before, other bytes now | Wrong before, right now | Wrong before and now |
|---|---|---|---|---|
| 181,968 short dense lists, quotes, panels and footnotes | 42,051 | 0 | 53,858 | 86,059 |
| 299,102 random nests | 194,396 | 0 | 10,464 | 94,242 |
| The dense texts, with #22544 on both sides | 73,252 | 54, all still right | 88,571 | 20,091 |
| Other random nests, with #22544 on both sides | 255,621 | 10, all still right | 38,769 | 4,755 |

What stays wrong is, in the samples that I read, almost all of the causes under "Not proven". On the 113,638 stored and generated texts of the issue's comparison, at `7169611a33`, the 68,881 that read alike on `main`'s base keep their bytes, and 1,300 that had lost only their spacing read back right in the page and in Go.

Very large documents take about as long as before: nine shapes of 24,000 to 312,000 characters took 0.2 to 0.9 s before and 0.2 to 1.0 s now, at most 0.17 s more, and time grows in line with size (both writers in turns, in the pod). A list of 4,000 items that each end in `<b>` takes 2.2 s, and took 0.6 s.

**Not proven:**

- Two other kinds of lost spacing stay until #22544 lands, which carries their repair: an inner item that opens with a block below text, such as `- a` over `  - > q`, and two blocks in a panel or a footnote of a tight item. They are causes 40 and 41 of the plan. Joined with #22544 at `d5c5fe5a8f`, 2,401 of the 2,406 texts that still lose only spacing here read back right.
- An item that opens with a block is cause 43, which a later pull request of the plan carries. An empty item, and an item that opens with a rule or a list, are of #22544. With #22544 merged too, 64 generated texts that read back right get one more blank line and still read back right.
- An item whose only block is a panel, with a blank line before the panel's closing line, still loses its spacing. #22544 at `d5c5fe5a8f` repairs it, also where a footnote stands between the item and the panel.
- A numbered list that passes 999999999 is written with a number that Markdown does not read as an item, as before this change.
- The branch also carries #22261. With its reader, four of the 113,638 texts that hold a link definition in an item that opens with a block read back differently. This change writes them byte for byte as the writer without it does. They are cause 43 of the plan.
- **Some texts that the page could save with wrong words are refused now.** An empty item stands in another item, in a list right below words, and a blank line follows it: `"* o\n  >\n  > *\n  >\n  > z\n"`. Before, the item's marker was stored as an asterisk in the text. The server refuses the right text because of that blank line. #23382 takes the line away.
- All 113,638 texts run once more at this head, and the counts follow as a comment.

## Read it from here

The branch stands on #22303 at `11f6c67980`, which is not on `main` yet. Compare with that commit to read this pull request's own change:

- The page: `git diff 11f6c67980 23fac1748a -- packages/proof-editor`, seven files.
- The server: `git diff 11f6c67980 23fac1748a -- packages/envoy`, 13 files. The writer's rules are the two commits `fffcc05ac2` and `0395d53ef8`.

It must not merge before #22303.

Chain: #22303 at `11f6c6798055d101ab95c5355c7d5caf414ee813`.

## Contract change census

The changed contract is the Markdown that the editor and the headless engine write for lists in quotes and footnotes. The searches are `git grep` at the head over `packages`, `scripts`, `plugins`, `tools` and `docs`.

- **Producers:** `src/lib.ts` (the page) and `src/lib-headless.ts`. Both take their settings from `markdownWriterSettings` in `src/markdown-writer.ts`, where the new join and handlers stand. The web app's `PriorityDescription.tsx` takes the page's text from `src/lib.ts`.
- **Callers of the headless writer** (`serializeMarkdown`): the web app's `markdown-serializer.ts`, and `gen.ts` and `compare-writers.ts` of `pmdoc/gen`. None holds a spelling of its own.
- **Go's writer:** `pmdoc`'s `list_marking.go`, `render_list_spacing.go`, `render.go` and `render_scope.go`. `RendererVersion` is 18 (`main` has 14, #22303 has 16).
- **Readers of the text:** Go's `pmdoc.Parse` and the editor. Neither changes: both read the new blank lines as the spacing they say. Go's check of a write, which renders the document again, now takes these texts.
- **Readers of the fixtures** (`rendered_by_milkdown`): Go's `render_test.go` and the web app's `pmdoc-fixtures.ts`. Nineteen of the 437 documents of `pmdoc/testdata/fixtures.json` hold a new spelling. At #22303's head 2 of them read back right, and 15 do now, those 2 included. The other 4 need repairs of other pull requests.
- **Rollout:** one release of Dispatch carries the page and the server. An older page that is still open goes on writing as before, and the server stores both spellings.

## Verification

- At `93c38d591a09671b915f5ea45745d3a31017443c`: `bun test tests/written-lists.test.ts tests/hard-break-before-html.test.ts` in `packages/proof-editor`: 250 pass, 0 fail. `tsgo --noEmit` and `biome format` of the changed files: clean.
- At `9a8a649e66f8ebc079d9790887d0804a49d6498d`, before the last repair: `//packages/proof-editor:bun_test`, `//packages/proof-editor:typecheck`, `//packages/envoy/internal/dispatch/pmdoc/gen:check`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test` and `//packages/dispatch:bun_test_web_main`: 171 of 171 tests pass.
- The repair since then changes no byte of 10,685 generated texts.

No `before_merge` check of the issue is bound to this branch.

Checks: `dispatch results --issue INFRA-10563`, at 93c38d591a09671b915f5ea45745d3a31017443c.
