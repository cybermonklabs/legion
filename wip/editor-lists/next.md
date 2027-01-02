# Where #23184 stands

- The next push carries the HTML rule of reviewer-2's finding: `quoted-list-spacing.html.ts` and `written-lists.test.html.ts` here are `src/quoted-list-spacing.ts` and `tests/written-lists.test.ts` of the task branch after `93c38d591a`.
- It waits for two things: #22303's new head (implementer-2) and Go's refused forms (implementer-5, `newly-refused.jsonl.gz`).
- Then: merge, one push, all 113,638 texts once.
- Causes 40 and 41 are built by INFRA-8402 (`966d582603`, #22544). Joined with this head: `join: [...listSpacingJoins, quotedListJoin]`, `keepingItsSpacing(listHandlers.list)`. 2,400 of the 2,406 texts that lost only spacing read right there.
