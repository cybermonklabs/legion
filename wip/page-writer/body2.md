**Outcome:** text that people type in Dispatch's page keeps its backslashes when it ends in a space before bold or italic words, code, a link or a picture, so a saved document reads back as the one on the screen.

**Why:** Milkdown's own text handler writes a text that ends in a space with no escape at all. A page that held `\# note **x**` saved `# note **x**`, and the next reader saw a heading. Escaped code, tags, links, struck words, footnote names, checkboxes and the pipes of a table went the same way, and a space at the end of a paragraph was lost (INFRA-10563, cause 1 of its plan).

**Change:**
- The page and the headless engine take their Markdown writer's settings from one object, `markdownWriterSettings` in `src/markdown-writer.ts`. Neither names a handler of its own.
- A paragraph, a heading or a table cell is written in two spellings: the one that the page writes today, and the one with every escape. Where the two differ, both are read in their place, and the page's spelling stays where they read alike. Otherwise the escaped one goes out.
- So `a [b] **c**` and `a | b **c**` keep their bytes, and `a \[b](c) **d**` keeps its backslash.
- "In its place" is the paragraph's list item with its checkbox, or its table cell, with the footnotes that the text names (`src/engine-reader.ts`). Nothing else of the document is read.
- The headless engine now writes the page's plainer spelling too where that reads back. Eight documents of `pmdoc/testdata/fixtures.json` and the `tab-end` rows of `span-escape.json` hold it.

**Proven by:**
- `tests/page-writer.test.ts`. Fifteen texts go through a live editor and read back as they were; on the base they lose their escapes. Eight plain texts keep their bytes, each beside an empty paragraph. The page and the headless engine write the same text for the 437 documents of `fixtures.json` and the 53 of `span-escape.json`.
- The seven `hard-break-before-html` test files and `tests/span-escape.test.ts`: 257 pass, 0 fail, in the pod at this head. Three of their expectations changed: the page and the headless engine now share one spelling, so the separate one for the page is gone.
- The four web test files that write Markdown through the headless engine (`markdown-serializer`, `list-item-writers`, `joined-links`, `github-snippets`): 61 pass, 0 fail.

**Not proven:** no result yet shows that no stored text changes its bytes. **No approval before the counts of all 113,587 texts are on this pull request.** They compare the bytes that the page writes here and at the base. Writing takes longer: the headless engine wrote the repository's largest documents (290 to 880 KB) in 0.3 to 1.5 s where the base took 0.3 to 1.3 s, five runs each on a busy pod, so the figures show the order of size and no exact ratio.

## Contract change census

The changed contract is the Markdown that the editor and the headless engine write.

- **Producers:** `packages/proof-editor/src/lib.ts` (the page) and `src/lib-headless.ts`. A search for `remarkStringify` in `packages/` finds no other writer that is built from these handlers.
- **Readers:** Go's `pmdoc.Parse` and the two engines read both spellings already, and need no change. The comparison above reads each written text with all of them.
- **Readers of the fixtures:** Go's `pmdoc` tests and `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts`. `gen.ts` wrote the fixtures again.
- **Rollout:** no order. An older page goes on writing its own spelling, and every reader takes both.

