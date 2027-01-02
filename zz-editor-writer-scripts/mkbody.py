import os
T=os.environ['TMPDIR']+'/ew/'
H=open(T+'head').read().strip()
body=f'''**Outcome:** A document that a page writes as Markdown keeps its footnotes, its table columns and the line breaks in its code.

**Why:** The page wrote these forms so that a reader did not find them again. A footnote whose name holds a space lost its text. In a table with a cell over two columns, each cell after it moved under the wrong heading. INFRA-10563.

**Change:**

- A footnote's name is spelled alike in its definition and in each reference, with its spaces as codes. Both readers compare that spelling before they decode it.
- A footnote keeps what it holds: a list that opens with code, a table or a quote, and blank lines of code. It also keeps its place in a list item.
- A cell over several columns or rows is written with an empty cell in each place that it covers. A table whose cells cover 10,000 places or more is written as before, because a wider one holds the page for seconds.
- A line break inside code in a paragraph stays a break, unless the next line would end the paragraph or both readers refuse it. Before, it became a space ahead of lines such as `--c` and `#c`.
- A table in a list item, after a line that holds a bar, stays a table when its heading cells hold only dashes.

`mdast-util-gfm-table` becomes a direct dependency of the editor. It was there already through `remark-gfm`, at the same version.

**Proven by:** `tests/written-words.test.ts` writes each form with the headless writer, reads it back as an equal document, and gets the same text from a live editor. At the merge base, each form there reads back otherwise or is refused, except eleven that only hold a text in place: the ten code lines that open with `::` or `:::`, and the cell over two columns and two rows.

**Not proven:**

- **The comparison of all 113,587 texts of the corpus has no result yet.** It writes each one at the merge base and at this head. Please do not approve before its counts stand in a comment here and name no changed text.
- The page still writes a few other forms that read otherwise: a byte order mark at the start of the document, a carriage return in words, and a backslash before a letter and emphasis. The next pull request of INFRA-10563 carries them.

## Verification

At `{H}`, on a Legion pod (gVisor, loaded, so its times say nothing about CI):

```
$ bun test tests/written-words.test.ts tests/directive-like-text.test.ts
 18 pass
 0 fail
$ bun x --no-install tsgo --noEmit          # packages/proof-editor: no output
$ biome check <the changed files>
Checked 12 files. No fixes applied.
```

The package's other tests that use the writer ran here in batches: 1,472 passed, and two more passed only when run alone with a longer limit, since each had gone past its time here. They are the live editor's `setMarkdown` over the 437 fixture readings, and the constructor test of `tests/entries.test.ts`.

Checks: `dispatch results --issue INFRA-10563`, at {H}.
'''
open(T+'pr1.md','w').write(body)
