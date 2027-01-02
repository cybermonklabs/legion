**Do not merge this before production serves #22747.** The page asks for 5,000 comments at a time, and a server without #22747 refuses that.

Chain: base `legion/INFRA-10574.whole-list.join` at `5ed037ef870d`, which is #22695 joined with #22747. Once both are on `main`, the base becomes `main`.

## Outcome

Dispatch's web app reads the whole list of an issue's or a document's comments at `/api/v2`, in the place of `/api/v1`. What a person sees does not change: the same rows, in the same order, as fast as before, also when another person edits a comment. And a link to a block that was written moments ago no longer stays plain text, if the page knows the block's document.

| The page's call | Before | Now |
|---|---|---|
| all comments of an issue, or of one of its documents | `GET /api/v1/issues/{key}/comments` | `GET /api/v2/issues/{key}/comments`, up to 5,000 at a time |
| all comments of a document | `GET /api/v1/artifacts/{id}/comments` | `GET /api/v2/artifacts/{id}/comments`, up to 5,000 at a time |

## Why

INFRA-10574 moves the page's reads of comments to `/api/v2` before INFRA-10465 begins to end the `/api/v1` routes on 4 January, 16:00 UTC. #22695 moved the comment threads, the single comment and the batched read. These are the last two.

## Order of the rollout

This merges after production serves #22747, not only after #22747 is on `main`: while a release rolls out, a new page can still meet an old server.

## Change

- `web/src/api/every-comment.ts`: reads a list to its end with the page reader that the other whole lists use (`whole-list.ts`). Two pages share one comment, so a comment deleted between two requests is noticed and the list is read again.
- `web/src/api/client.ts` and the places that read a whole list (`git grep -nE '\.(listComments|listArtifactComments)\('`: 8 calls in 6 files): the two new addresses. A read that nobody waits for any more is now cancelled.
- **A long list refreshes as soon as before.** The page sends at most 120 background requests a minute, and each waits its turn. Before this change a whole list was one request. Now an issue with 15,916 comments takes four, and each page after the first waited behind up to 93 requests for link names, so another person's edit showed after a minute. Now the refresh of a list takes one turn for each page that the list had at its last read, and reads those pages at once. A page beyond those goes before the requests that wait. A read that is called off gives its turns back (`api/query-refresh.ts`, `api/read-purpose.ts`, `api/background-budget.ts`, `api/whole-list.ts`). This holds for the other whole lists too: issues, priorities and a project's documents. The limit of 120 stays.
- Nothing in the page times a whole list, so the two lists leave the timed routes and the timing report, which gets format 10. Reports of format 9 and older still validate with their old names, and a table test now holds the addresses of each format.
- `MAX_COMMENT_PAGE_LIMIT` in `packages/contracts` is the one place that says 5,000. The server, the page and the fake server use it.
- **A link to a block that was just written.** When the page draws such a link before the server has saved the document, the server answers 404, and the page never asked again. Now it asks once more when the server says that the document changed, if the page already knows which document the link names, as it knows the documents of an open issue (`api/event-refresh.ts`), also when that news arrives while the first read is still out, or while nothing on the page draws the link (`api/query-refresh.ts`). This fault is on `main` too. It is why `ask-card-quote.e2e.ts:2189` failed now and then on the iphone.
- The smaller findings of [#22695's review](https://github.com/cybermonklabs/legion/pull/22695#pullrequestreview-6589342167), except one and a half:
  - Types from the generated API for the thread pages, the single comment and the tests' answers. `singleRead` ties the function that reads an answer to its route. `listCommentThreads` takes no `offset`. Old timing formats write their addresses out. The fake server refuses a malformed `before`, `author` or `person`.
  - Not taken: `refusal` in `e2e/fake/endpoint.ts` keeps a refusal twice. #22806 changes the same lines.
  - Not taken: while page and server of different builds meet during a rollout, the read of one comment has no timing id. The read itself works, and the gap ends with the rollout.

- The findings of [this change's first review](https://github.com/cybermonklabs/legion/pull/23252#pullrequestreview-6590109140) are all taken. One is taken as a stated limit: a link to a new block of a document that the page does not know stays plain text, as on `main`. The server's news that a block is ready names only the document's id. To cover that case, the page would have to read every missing link again at each change of any document.

## Proven by

| What | How | Result |
|---|---|---|
| a link to a block that was just written | `ask-card-quote.e2e.ts:2189` on the iphone, a real server, PostgreSQL 18, 20 runs; the first read of the block is answered 404, and the server's news is held until the comment box has closed | 20 pass |
| | the same 20 runs without the last part of the repair (news that arrives while nothing draws the link) | red: 14 of 20 fail, the link is plain text |
| | 600 ordinary runs of the same row | 600 pass. In 7 of them the first read got 404, and each got the block with a later read |
| | 150 ordinary runs without the repair | red: 4 fail, and those are the 4 whose read got 404 |
| browser tests | the 25 files that read or answer a comment list, in Chromium, iPhone size, WebKit and Firefox, against a real server | 657 and 5 pass, none fails |
| | the changed test files in their old form, with the new page | red: 15 fail |
| rows that replay a recording | all | 176 pass |
| unit tests | the whole web suite; `packages/contracts`; `e2e/fake`, `e2e/stub` and `scripts` | 25,248, 5,007 and 743 pass, none fails |
| Go | `internal/dispatch/api/tests/rest` and `tests/delivery`, `internal/dispatch/accesslog`, `internal/contracts` | pass |
| types and lint | `bun run typecheck`, `bunx biome check` | clean |
| the page with the old addresses switched off | 138 browser test files on `55337f18cd2a`, this change joined with #22806. The server answers `410` to each browser call to an old address of comments, messages, deliveries or broadcasts. | 2,779 pass, 22 fail; none of the 22 is a page of the new build that needs an old address |

The 22 rows of the last line:

- 18 rows of `kept-at-earlier-address.e2e.ts` test that an old address still answers. Their twins, where the address has ended, pass.
- `live-socket.e2e.ts:925` loads a page of an old build, which reads the old addresses.
- One row of `web-writers.e2e.ts` waited for an old address by name. It is repaired here.
- `issue-page-q.e2e.ts:699`, two times, fails for a fault of the Plan view that `main` repaired in #22754.

**The same rows, as fast.** One Chromium loads each page 20 times from a server of the old build and from one of the new build, in turn, each with its own copy of one database. The script compares every row's text and order. A time is from the start of the load until the page has drawn its last row. The long conversation draws its first rows after 744 ms with the old build and after 749 ms with the new one. "As fast" means that the new median is not above the time by which 15 of the 20 old loads were done. Where it is above, the script loads the page 20 times more and that reading decides. This happened for one page, the thread in the Inbox: 702 ms against a bound of 689 ms, then 701 ms against 709 ms.

| Page | Rows | Old median | New median |
|---|---|---|---|
| outline of an issue with 15,916 comments | 2,980, the same | 3,332 ms | 3,200 ms |
| the same, 50 ms added to each call | 2,980, the same | 4,475 ms | 4,465 ms |
| conversation of that issue | 11,362, the same | 41,179 ms | 41,203 ms |
| the same, 50 ms added to each call | 11,362, the same | 45,931 ms | 45,239 ms |
| its threads beside the outline | 20, the same | 438 ms | 432 ms |
| its Threads tab | 20, the same | 679 ms | 677 ms |
| outline of a small issue | 53, the same | 438 ms | 440 ms |
| conversation of a small issue | 105, the same | 481 ms | 487 ms |
| Spec with comments in the margin | 7, the same | 328 ms | 327 ms |
| Threads tab of a small issue | 51, the same | 687 ms | 689 ms |
| link to one comment | 107, the same | 523 ms | 518 ms |
| project document with comments | 13, the same | 287 ms | 286 ms |
| conversation with an agent | 3, the same | 303 ms | 305 ms |
| thread in the Inbox | 81, the same | 687 ms, then 695 ms | 702 ms, then 701 ms |
| thread of a document in the Inbox | 51, the same | 924 ms | 930 ms |

Control: a new page that reads only the first 5,000 comments draws 1,942 of the 2,980 rows on the long outline, and the comparison fails.

## Not proven

- The two reads on production. It serves `limit=5000` only after #22747 is deployed.

## Contract change census

No contract of the server changes here.

| Call | Answer | Refusals | What the page does |
|---|---|---|---|
| an issue's comments | `{items, total, limit, offset}` in the place of the bare list | a problem document (RFC 9457) that keeps `code` and `error` | reads pages of 5,000 until it holds `total` rows |
| a document's comments | as above | as above | as above |

**Readers.** `git grep` over `packages/`, `scripts/` and `tools/` for the two old addresses, also in parts and in regular expressions. After this change the page sends only writes to `/api/v1/issues/{key}/comments` and `/api/v1/artifacts/{id}/comments`; #22806 moves those.

## Verification

The rows above ran on `12ad175164ea`, the two Go packages `tests/rest` and `tests/delivery` on `78563d892f4e`. The head differs from `12ad175164ea` in tests and one README alone (`git diff --stat 12ad175164ea 927de3b1217a`, 6 files):

- Two Go tests timed a whole list at its old address. They name the new one, and both packages ran again with that change.
- `web-writers.e2e.ts`, `issue-page-threads.e2e.ts` and `issue-threads-tab.e2e.ts` named old addresses. The three files ran again: 91 pass. With the old form of `web-writers.e2e.ts`, 1 of its 14 rows fails.

This pull request's `ci` does not run `tests/delivery`. The Go packages and the browser tests ran on the build cluster, the Go ones with `bazel test` on `//packages/envoy/internal/dispatch/api/tests/delivery:delivery_test` and `//packages/envoy/internal/dispatch/api/tests/rest:rest_test`.

Checks: `dispatch results --issue INFRA-10574` at `927de3b1217ad6e3a3656217fad3f16e36b102b1`
