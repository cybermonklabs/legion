**Outcome:** A list in a quote keeps its items as close together or as far apart as they are, whatever stands below it, when a person saves a page in Dispatch. So do the lists in the footnotes and panels in or around that quote.

**Why:** The parser counts blank lines below a quoted list as lines of the list, so they set its spacing. The page's Markdown writer did not know that. It spread tight items apart where a quote, another list or a footnote followed, and it drew spaced items together between two items and at the end of the quote. In a tight item, a paragraph below such a list or footnote ran into its last words. INFRA-10563, cause 11 of its plan.

**Change:**

- Below a list in a quote, the page and the headless engine write as many blank lines as its spacing needs: none for a tight list before a quote, a list or a footnote, and up to three in a panel.
- The same holds between two items, and where the list ends its quote, its footnote or its panel.
- An item that holds such a list keeps its own spacing: a blank line that belongs to the inner list no longer counts for it.
- In a tight item, a paragraph, a table or an underlined heading stays apart from the list or the footnote above it.
- A text that reads back right today keeps its bytes.

The rules are in `packages/proof-editor/src/quoted-list-spacing.ts`. `markdown-writer.ts` only lists them. The root step wraps the footnote handler that the writer holds, because a join is asked only between two blocks, and a list can end a footnote that ends its quote.

**Proven by:** `tests/written-lists.test.ts` writes each form with the headless engine, reads it back as an equal document, and gets the same text from a live editor. @BREAKS@

@ALL@

**Not proven:**

- Two other kinds of lost spacing stay. They are causes 40 and 41 of the plan, which its last pull request carries ([the decision](https://dispatch.theorem.dev/issues/INFRA-10563/comments/b7c11d0b-0253-49ef-966f-520d560d4bf6)): an inner item that opens with a block below text, such as `- a` over `  - > q`, and two blocks in a panel or a footnote of a tight item.
- An empty item, and an item that opens with a rule or a list, are of #22544. @JOINT@
- A few lists still lose their spacing where only blank lines just before a panel's closing line showed it (about 20 of 7,500 random nests).
- The branch also carries #22261. With its reader, four of the 113,638 texts that hold a link definition in an item that opens with a block read back differently. This change writes them byte for byte as the writer without it does. They are cause 43 of the plan.
- Very large documents take about as long as before: nine shapes of 24,000 to 312,000 characters took 0.2 to 1.0 s before and after, and time grows in line with size (`time.ts`, in turns, in the pod).


## Read it from here

The branch stands on #22303 (`09c88348a1`), which is not on `main` yet, with #22261 (`aac15d22e1`) merged in. This pull request's own change is `git diff 09c88348a1 @HEAD@` without the files of #22261. It must not merge before #22303.

Chain: #22303 at `09c88348a1e8e3584b39704109bad8b2d096ab1d`, then #22261 at `aac15d22e1b9129c68ab90775959fc5aef2767d8`.

## Contract change census

The changed contract is the Markdown that the editor and the headless engine write for lists in quotes and footnotes. The searches are `git grep` at the head over `packages`, `scripts`, `plugins`, `tools` and `docs`.

- **Producers:** `src/lib.ts` (the page) and `src/lib-headless.ts`. Both take their settings from `markdownWriterSettings` in `src/markdown-writer.ts`, where the new join and handlers stand.
- **Callers of the headless writer** (`serializeMarkdown`): the web app's `markdown-serializer.ts`, and `gen.ts` and `compare-writers.ts` of `pmdoc/gen`. None holds a spelling of its own.
- **Readers of the text:** Go's `pmdoc.Parse` and the editor. Neither changes: both read the new blank lines as the spacing they say.
- **Readers of the fixtures** (`rendered_by_milkdown`): Go's `render_test.go` and the web app's `pmdoc-fixtures.ts`. Fifteen documents of `pmdoc/testdata/fixtures.json` hold the new spelling. None read back right before, 10 do now, and the other 5 need repairs of other pull requests.
- **Rollout:** no order. An older page goes on writing as before, and every reader takes both spellings.

## Verification

At `@HEAD@`, @RUNS@

No `before_merge` check of the issue is bound to this branch.

Checks: `dispatch results --issue INFRA-10563`, at @HEAD@.
