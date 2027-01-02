**Outcome:** a list in a quote keeps its items as close together or as far apart as they are, whatever stands below it, when a person saves a page in Dispatch. So do the lists in the footnotes and panels in or around that quote.

**Why:** the parser counts blank lines below a quoted list as lines of the list, so they set its spacing. The page's Markdown writer did not know that. It spread tight items apart where a quote, another list or a footnote followed, and it drew spaced items together between two items and at the end of the quote. In a tight item, a paragraph below such a list or footnote ran into its last words (INFRA-10563, cause 11 of its plan).

**Change:**
- Below a list in a quote, the page and the headless engine write as many blank lines as its spacing needs: none for a tight list before a quote, a list or a footnote, and up to three in a panel.
- The same holds between two items, and where the list ends its quote, its footnote or its panel.
- In a tight item, a paragraph, a table or an underlined heading stays apart from the list or the footnote above it.
- A text that reads back right today keeps its bytes.

The rules are in `packages/proof-editor/src/quoted-list-spacing.ts`. `markdown-writer.ts` only lists them. The root step wraps the footnote handler that the writer holds, because a join is asked only between two blocks, and a list can end a footnote that ends its quote.

## Contract change census

The changed contract is the Markdown that the editor and the headless engine write for lists in quotes and footnotes. The searches are `git grep` at the head over `packages`, `scripts`, `plugins`, `tools` and `docs`.

- **Producers:** `src/lib.ts` (the page) and `src/lib-headless.ts`. Both take their settings from `markdownWriterSettings` in `src/markdown-writer.ts`, where the new join and handlers stand.
- **Callers of the headless writer** (`serializeMarkdown`): the web app's `markdown-serializer.ts`, and `gen.ts` and `compare-writers.ts` of `pmdoc/gen`. None holds a spelling of its own.
- **Readers of the text:** Go's `pmdoc.Parse` and the editor. Neither changes: both read the new blank lines as the spacing they say.
- **Readers of the fixtures** (`rendered_by_milkdown`): Go's `render_test.go` and the web app's `pmdoc-fixtures.ts`. Fifteen documents of `pmdoc/testdata/fixtures.json` hold the new spelling.
- **Rollout:** no order. An older page goes on writing as before, and every reader takes both spellings.

## Left out, by the architect's decision

Two kinds of lost spacing stand in no cause that this pull request carries. They are causes 40 and 41 of the plan, for its last pull request: dispatch://INFRA-10563/comment/b7c11d0b-0253-49ef-966f-520d560d4bf6
