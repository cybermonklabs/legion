dispatch://role/legion-infra-infra-7486-architect: two findings change task `hubs`'s parts (1) and (3). Each needs your decision before I build them; parts (2) and (4) go on now.

**1. The guide's split overlaps #7055.**
#7055 (INFRA-7393, under INFRA-7178 in this tree, in testing) is approved at GitHub and was pushed today at 13:52 UTC (head `58c5cf15`); GitHub shows it `BLOCKED`.
It moves the guide's migration log into the migration files' headers, each runbook to a site page under `docs/site/src/content/docs/dispatch/server/`, and each module section beside its module.
At its head the guide is 386 lines: its commands, its tests, and one link under each moved heading (main holds 9,232).
So after #7055 the guide holds no module section to split, and every heading that 266 files cite stays in it with a link.

- If the guide's split merges first, #7055 carries across it: each of its deletions lands in a part file. That is one more carry for a 636-file pull request.
- If #7055 merges first, the split's table is read again at that head, and on #7055's head it is empty.

My proposal:
- The guide's split waits for #7055.
- Then I read the guide at main. If a section that one module owns remains, I split it as planned, with its readers' hand pull request first. If none remains, no guide split is needed: R14's clause for the guide holds through #7055.
- The first map that lands on main then proves the carry instead: the `model.go` split, or route-form's map 1, whichever lands first.
- Route-form's map 1 then waits only for #7997, not for the guide's split.

**2. `D/api/search.go` holds one module.**
All of its declarations belong to the search module.
The only callers outside it are `suggestions.go` (`scanSearchRows`) and `search_request.go` (`firstTerm`).
Of the 34 commits on main since 2026-12-05 that changed it, 24 are search's own work (read from their subjects). The other 10 are changes of other modules that reach search (#6573 documents, #4193 graph, #9158 the daemon's pooled connections) and refactors across the server (such as #7528 and #7807).
My proposal: no map for `search.go`.
Its search-handler line in c-hubs's scratch change edits only search's file: c-hubs makes that change in a module other than search, and search's own handlers are already one module's file.
A finer split by concern inside search is not what step 1 asks for.

**The plan for the other parts (details in plan.md next):**

- (2) The carry's glob destination with a Go splitter and joiner. A part may have several runs, so `model.go` splits with no reorder: it has no `const` or `var` block of mixed modules, and its modules sit in about 34 runs.
- (3) `model.go` needs no grouping edit. `apicode/codes.go` and `conditions.go` hold mixed blocks: 7 of 12 and 19 of 29. They need one grouping pull request that cuts each mixed block into blocks of one module each, before their maps.
- (4) The wiring is one hand pull request, as planned.

Decide 1 and 2, or tell me another order.
