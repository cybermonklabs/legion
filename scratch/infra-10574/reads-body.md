## Outcome

Dispatch's web app reads comment threads, single comments and the batched read of linked items at `/api/v2` in the place of `/api/v1`. What a person sees does not change: the same rows, in the same order, as fast as before.

| The page's call | Before | Now |
|---|---|---|
| a page of comment threads (Conversation, Threads, the margin of a spec) | `GET /api/v1/issues/{key}/comments?order=activity` | `GET /api/v2/issues/{key}/comment-threads` |
| one comment with its replies | `GET /api/v1/comments/{id}` | `GET /api/v2/comments/{id}` |
| the items that a text links to, in one request | `GET /api/v1/reference-reads` | `GET /api/v2/reference-reads`, and a comment inside it is `/api/v2/comments/{id}` |

## Why

INFRA-10574 moves the page's reads of comments to `/api/v2` before INFRA-10465 begins to end the `/api/v1` routes on 4 January, 16:00 UTC. The whole lists of comments follow in a second pull request.

## After the merge

Production serves the three addresses already. Its present commit, `750766b91417`, is from before #11493 and has all three routes, and none of them came only with #11493. What #11493 changes is which rows they answer: since then, every message is a comment. Every build of `main` with this change also holds #11493. Once production runs #11493, the three reads are compared there again, old address against new.

#22621 brings the new address of the batched read alone. This pull request carries the same change, because a comment inside the batched read needs it. The two join in either order without conflict.

## Change

- `packages/dispatch/web/src/api/client.ts` and `comment-pages.ts`: the three addresses. `comment-pages.ts` turns the new answers into the shapes that the page holds (`{comment, replies}`, and a page with `threads`, `remaining` and `before`), so no component changes.
- `features/refs/reference-queries.ts`: a member of the batched read can name the function that reads its answer. Only comments need one.
- `features/conversation/conversation-comments.ts`: the code for a server that answers a page request with the whole list is gone, because the new address has no such answer.
- The name of the single comment's read in Dispatch's timing rows follows the address, so the timing report gets format 9. Reports of format 8 and older still validate with the old name.
- Tests, the browser suite's fake server, its recordings and the list of reads of the visual review name the new addresses.
- `e2e/shell.stub.e2e.ts`: the row "a page whose entry chunk is missing once reloads and renders the app" failed once in a full replay, and then passed 25 times in a row here and on `main`. Just before the row ends, the page can send one more read, who follows the issue. `main` names that read for the sibling row only. Now both rows name it, and two other entries of that list name the address that the page has asked since #22395.

## Proven by

| What | How | Result |
|---|---|---|
| a person sees the same rows, in the same order, as fast | both pages side by side in Chromium, each from its own build's server on its own copy of the same data: 13 pages, 20 loads each, in turns | the same rows in the same order on all 13, and as fast (table below) |
| | the new page reads only the first page of comments, or 20 of a thread's 30 replies | red: 428 rows in place of 11,362, and 71 in place of 81 |
| the browser tests that this changes | on a real server, PostgreSQL 18, chromium and iphone | 852 rows: 845 pass and 7 are skipped by their own rule. One more, `ask-body-today:717`, ran into its limit of 60 s while 6 workers shared the machine. Alone it passes 4 of 4, in 16 to 19 s; this change does not touch that row |
| | `main`'s form of the same tests, with the new page | red: 74 of 777 rows fail, and each of the 74 passes in its new form |
| the rows that expect *no* such request can still see one | `refresh-freshness:289`, `issue-threads-tab:909`, `issue-page-threads:3338` on a real server | 3 pass |
| | the same three, with one request to the new address sent inside the page | red: each fails and names the new address |
| the rows that replay a recording | all 176 | 175 pass; the other is the row of `shell.stub.e2e.ts` above, which is repaired |
| | the new page with the recordings before this change | red: 62 of 176 fail |
| that repair | the whole file 5 times; the repaired row 5 times, held open until the page sends the late read | 55 and 5 pass |
| | the same held row without the repair | red: 5 of 5 fail and name that read |
| unit tests | the whole web suite; `packages/contracts`; `e2e/fake`, `e2e/stub` and `scripts` | 25,228, 5,007 and 743 pass, none fails |
| Go | `internal/dispatch/api/tests/rest`, `internal/dispatch/accesslog`, `internal/contracts` | pass |
| Go, at the head | `internal/dispatch/api/tests/delivery`, with `bazel test //packages/envoy/internal/dispatch/api/tests/delivery:delivery_test` on the build cluster. This pull request's `ci` does not run that package. On `9d785c11512d`, before its timed read named the new address, one test of it fails, `TestTheInboxThreadReadsAnswerATimingIDThroughTheServersRoutes`. | pass |
| types and lint | `bun run typecheck`, `bunx biome check` | clean |

**Opening time.** From the start of the load to the last row, median of 20 loads, in ms. "15 of 20" is the time by which 15 of the 20 old loads were done; the new median must not be above it.

| Page | Rows | Old | 15 of 20 | New |
|---|---|---|---|---|
| Conversation of a long issue | 11,362 | 39,471 | 39,733 | 39,455 |
| the same with 50 ms of network delay | 11,362 | 41,799 | 42,389 | 41,683 |
| Conversation | 103 | 459 | 465 | 464 |
| margin of a spec (40 loads) | 7 | 315 | 319 | 316 |
| Threads tab | 20 | 635 | 638 | 634 |
| Threads tab of the long issue | 20 | 660 | 667 | 658 |
| link to one comment | 105 | 489 | 498 | 496 |
| Inbox, a thread with 30 replies | 81 | 599 | 605 | 593 |
| Inbox, a thread in a document | 51 | 860 | 868 | 858 |
| outline page, spec | 3 | 325 | 331 | 319 |
| outline page, Threads | 20 | 346 | 359 | 347 |
| outline page, Threads of the long issue | 20 | 448 | 461 | 446 |
| outline page, link to one comment | 55 | 528 | 544 | 521 |

**The recordings.** 137 answers in 66 files got their new address and the headers and the form of `/api/v2`. No other entry changed. They were not recorded again, because a new recording of the same rows makes the files more than twice as long. A full new recording was made for comparison: 129 of 137 answers are equal to it apart from ids and times, and the other 8 differ by an older `Vary` header or are requests that only one of the two runs sent.

## Not proven

- The reads on production with the rows of #11493. They are compared as soon as production runs #11493, which is after this merges.
- The pages of an agent's conversation and of a project's document are not in the comparison, because this pull request does not change their reads.

## Contract change census

No contract of the server changes. This is what the page gets at each address:

| Call | Answer | Refusals | What the page does |
|---|---|---|---|
| comment threads | `{items, total, limit, offset}` in the place of `{threads, remaining, before}`; each item is the comment itself with `replies` and `last_activity_at` | a problem document (RFC 9457) that keeps `code` and `error` | builds `before` from the last row and `remaining` from `total` |
| one comment | the comment itself with `replies`, in the place of `{comment, replies}` | as above; a comment that does not exist answers `COMMENT_NOT_FOUND` in the place of `NOT_FOUND` | same words: it reads the status, 404 |
| the batched read | same form | as above | unchanged for the other kinds of item, which keep their `/api/v1` names inside `read=` |

**Readers.** `git grep` over `packages/`, `scripts/` and `tools/` for the three old addresses, also in parts and in regular expressions. In `packages/dispatch/web` only writes name `/api/v1/comments` or `/api/v1/issues/{key}/comments` now, and the whole lists, which are the second pull request. These stay as they are, because they send requests of their own and not the page's: the seeds in `packages/dispatch/e2e/api.ts`, `packages/dispatch/e2e/acceptance/*.sh`, `scripts/e2e/**`, and the tests of `pi-envoy`, `claude-envoy`, `pi-legion` and the daemon. `packages/dispatch/scripts/expert-path/expert-path-record.ts` keeps the old name for old reports.

**Order of the rollout.** None. The page comes from the same server that answers it, and that server has had the three routes since before this change.

## Verification

The rows above ran on `63eda89c1a90`. The head differs from it in `packages/dispatch/e2e/shell.stub.e2e.ts` and in one address of a Go test, `packages/envoy/internal/dispatch/api/tests/delivery/timed_thread_reads_test.go`, and in nothing else (`git fetch origin 63eda89c1a902855c7f03ab8eb481b03dc7da3c0`, then `git diff --stat 63eda89c1a90 5dfad7f13900`). Each of the two files ran again with its change.

```
bun run typecheck   (packages/dispatch, packages/contracts)
bunx biome check --diagnostic-level=warn --max-diagnostics=none .   (packages/dispatch, packages/contracts)
bun test --parallel=4 --timeout 60000 (packages/dispatch, with its four preloads)   25228 pass, 0 fail
bunx playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone <changed specs>
bunx playwright test --config e2e/playwright.config.ts --project=chromium-alone --workers=1 <changed specs>
bun run e2e:stub --repeat-each=5 shell.stub   55 passed
```

Checks: `dispatch results --issue INFRA-10574` at `5dfad7f139009df2f463d843303c253f0641ad6c`
