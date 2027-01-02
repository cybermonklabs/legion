# Where #23184 stands

- **The next push** is one push with three parts (the architect, 2027-01-02 11:03Z): #22303's joined head, implementer-5's commit on `legion/INFRA-10563.go-lists`, and the HTML rule.
- **The HTML rule** is ready: `quoted-list-spacing.html.ts` and `written-lists.test.html.ts` here are `src/quoted-list-spacing.ts` and `tests/written-lists.test.ts` of the task branch after `93c38d591a`. The message is `msg-html.txt`, the pull request's next text `body-next.md`.
- **Before the push**, two counts on the joined head must be zero: newly refused by Go, and newly read as two different documents. The sets: `newly-refused.jsonl.gz` (411), the 2,993 changed texts, the reviewer's 400 and 3,000 documents and their grids (`/legion/scratch/tmp/rl23184/s`: `p400`, `page3`, `g`, `g2`, `grid-refused-by-go`). Run `uniq.py` over rows with typed blocks first, or Go refuses them for equal ids.
- **After the push**, all 113,638 texts once.
- **Causes 40 and 41** are built by INFRA-8402 in #22544. Whichever lands second needs `join-22544.diff` here. With #22544 at `d5c5fe5a8f` no right text of about 15,600 changes a byte, and 2,401 of the 2,406 texts that lost only spacing read right.
- **The trial merge** with #22303's joined head `cc20b02402` is `d7bda79632` on `legion/INFRA-10563.editor-lists-trial`. My own files on that merge are in `mine/`. The budget line is #22303's (7440874) unless the count is over it.
- **Go's half** is `fffcc05ac2` on `legion/INFRA-10563.go-lists`, one commit on `cc20b02402`.
- `both.sh` and `two.py` give the two counts that have to be zero.
