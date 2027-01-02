# Where #23184 stands

- **The next push** is one push with three parts (the architect, 2027-01-02 11:03Z): #22303's joined head, implementer-5's commit on `legion/INFRA-10563.go-lists`, and the HTML rule.
- **The HTML rule** is ready: `quoted-list-spacing.html.ts` and `written-lists.test.html.ts` here are `src/quoted-list-spacing.ts` and `tests/written-lists.test.ts` of the task branch after `93c38d591a`. The message is `msg-html.txt`, the pull request's next text `body-next.md`.
- **Before the push**, two counts on the joined head must be zero: newly refused by Go, and newly read as two different documents. The sets: `newly-refused.jsonl.gz` (411), the 2,993 changed texts, the reviewer's 400 and 3,000 documents and their grids (`/legion/scratch/tmp/rl23184/s`: `p400`, `page3`, `g`, `g2`, `grid-refused-by-go`). Run `uniq.py` over rows with typed blocks first, or Go refuses them for equal ids.
- **After the push**, all 113,638 texts once.
- **Causes 40 and 41** are built by INFRA-8402 in #22544. Whichever lands second needs `join-22544.diff` here. With #22544 at `d5c5fe5a8f` no right text of about 15,600 changes a byte, and 2,401 of the 2,406 texts that lost only spacing read right.
- **The trial merge** with #22303's joined head `cc20b02402` is `d7bda79632` on `legion/INFRA-10563.editor-lists-trial`. My own files on that merge are in `mine/`. The budget line is 7435531 (as in #22303 and #23304) if the count is under it.
- **Go's half** is `fffcc05ac2` on `legion/INFRA-10563.go-lists`, one commit on `cc20b02402`.
- `both.sh` and `two.py` give the two counts that have to be zero.
- **Two more rules of the page,** in `mine/`: cause 51 (two quotes in a tight item) and no marking lines below an empty item in a quote or footnote of an outer item. Their shared examples are `testdata/lists-made-in-the-page.json`, which `render_test.go` and `written-lists.test.ts` read. The fourth one needs implementer-5's second commit.
- `empties.ts` makes the documents with spaced empty items, and `emp.py` counts them after `both.sh`.
- **After #22544's final head (the architect, 12:19Z):** it gets a rule that also covers cause 51. Keep mine, and check on a trial merge that both together write one blank line, not two (implementer-8 of INFRA-8402 knows the rule).
- **Reviewer-2's two findings of 12:17Z are repaired** in `mine/`: no blank line after any empty item in another item, and a blank line between a list that ends in a table and a paragraph below it. `tables.ts` and `tab.py` count them.
- **The next head:** `mkpatch.sh`, then `assemble.sh <head of #22303> <Go's list commit>` prints it; it takes #22303's budget line and pushes nothing.
- **Words lost below an empty item, found 2 January 13:00Z:** `bare-marker.patch` is the page's repair, for `src/empty-list-paragraph.ts`, which is implementer-5's file. `back.ts`, `lost.ts` and `words.py` count it. Go's writer needs the same rule.
- **The counts run on the cluster now**, since the pod's memory guard ended them twice: `bundle.sh` packs the sets, `count.sh` runs at one head. Run it at #22303's head and at the next head, then compare the two with `two.py`.
- **#22303's likely head:** `f3a996da15`. `assemble.sh` merges it cleanly.
- **Assembled, 2 January 13:20Z:** `3fc5d130676f3364ef306c40a0782757572a8298` on `legion/INFRA-10563.editor-lists-next`, from `assemble.sh f3a996da15 0395d53ef8`. It holds the page's half of cause 55. After the counts at `f3a996da15` and at it (`remote-count.sh`, sets in `in/legion/infra-10563-editor-lists/sets-2.tar.gz`, generation 1798895641059723) and the reached tests pass, push this same commit to `legion/INFRA-10563.editor-lists`, then run all texts once with `remote-head.sh`.
