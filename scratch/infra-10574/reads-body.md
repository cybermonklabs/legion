## Outcome

Dispatch's web app reads comment threads, single comments and the batched read of linked items at `/api/v2` in the place of `/api/v1`. What a person sees does not change: the same rows, in the same order, as fast as before.

| The page's call | Before | Now |
|---|---|---|
| a page of comment threads (Conversation, Threads, the margin of a spec) | `GET /api/v1/issues/{key}/comments?order=activity` | `GET /api/v2/issues/{key}/comment-threads` |
| one comment with its replies | `GET /api/v1/comments/{id}` | `GET /api/v2/comments/{id}` |
| the items that a text links to, in one request | `GET /api/v1/reference-reads` | `GET /api/v2/reference-reads`, and a comment inside it is `/api/v2/comments/{id}` |

## Why

INFRA-10574 moves the page's reads of comments to `/api/v2` before the `/api/v1` routes end on 6 January. Production serves the three `/api/v2` addresses already, so this change waits for no release. The whole lists of comments follow in a second pull request.

## Change

- `packages/dispatch/web/src/api/client.ts` and `comment-pages.ts`: the three addresses. `comment-pages.ts` turns the new answers into the shapes that the page holds (`{comment, replies}`, and a page with `threads`, `remaining` and `before`), so no component changes.
- `features/refs/reference-queries.ts`: a member of the batched read can name the function that reads its answer. Only comments need one.
- `features/conversation/conversation-comments.ts`: the code for a server that answers a page request with the whole list is gone, because the new address has no such answer.
- The name of the single comment's read in Dispatch's timing rows follows the address, so the timing report gets format 9. Reports of format 8 and older still validate with the old name.
- Tests, the browser suite's fake server, its recordings and the list of reads of the visual review name the new addresses.

## Proven by

| What | How | Result |
|---|---|---|
| @@ | @@ | @@ |

**The recordings.** @@N@@ answers in 66 files got their new address and the headers and the form of `/api/v2`. No other entry changed. They were not recorded again, because a new recording of the same rows makes the files more than twice as long. A full new recording was made for comparison: 129 of 137 answers are equal to it apart from ids and times, and the other 8 differ by an older `Vary` header or are requests that only one of the two runs sent.

## Not proven

- @@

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

@@

Checks: `dispatch results --issue INFRA-10574` at `@@HEAD@@`
