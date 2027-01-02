## Outcome

Dispatch's web app reads the whole list of an issue's or a document's comments at `/api/v2`, in the place of `/api/v1`. What a person sees does not change: the same rows, in the same order, as fast as before. And a link to a block that was written moments ago no longer stays plain text.

| The page's call | Before | Now |
|---|---|---|
| all comments of an issue, or of one of its documents | `GET /api/v1/issues/{key}/comments` | `GET /api/v2/issues/{key}/comments`, up to 5,000 at a time |
| all comments of a document | `GET /api/v1/artifacts/{id}/comments` | `GET /api/v2/artifacts/{id}/comments`, up to 5,000 at a time |

## Why

INFRA-10574 moves the page's reads of comments to `/api/v2` before INFRA-10465 begins to end the `/api/v1` routes on 4 January, 16:00 UTC. #22695 moved the comment threads, the single comment and the batched read. These are the last two.

## Order of the rollout

This lands after production serves #22747, which lets one request ask for 5,000 comments. A server without it refuses the page's `limit=5000`.

## Change

- `web/src/api/every-comment.ts`: reads a list to its end with the page reader that the other whole lists use (`whole-list.ts`). Two pages share one comment, so a comment deleted between two requests is noticed and the list is read again.
- `web/src/api/client.ts` and the seven places that read a whole list: the two new addresses. A read that nobody waits for any more is now cancelled.
- The timing report: the whole lists leave the steps of opening a thread in the Inbox, because that press never reads them. Format TODO-FORMAT. Older reports still validate.
- **A link to a block that was just written.** When the page draws such a link before the server has saved the document, the server answers 404, and the page never asked again. Now it asks once more when the server says that the document changed (`api/event-refresh.ts`), also when that news arrives while the first read is still out, or while nothing on the page draws the link (`api/query-refresh.ts`). This fault is on `main` too. It is why `ask-card-quote.e2e.ts:2189` failed now and then on the iphone.
- The smaller findings of #22695's review, except two: TODO-LINK
  - Types from the generated API for the thread pages, the single comment and the tests' answers. `singleRead` ties the function that reads an answer to its route. `listCommentThreads` takes no `offset`. Old timing formats write their addresses out. The fake server refuses a malformed `before`, `author` or `person`.
  - Not taken: `refusal` in `e2e/fake/endpoint.ts` keeps a refusal twice. #22806 changes the same lines.
  - Not taken: while page and server of different builds meet during a rollout, the read of one comment has no timing id. The read itself works, and the gap ends with the rollout.

## Proven by

| What | How | Result |
|---|---|---|
| a link to a block that was just written | `ask-card-quote.e2e.ts:2189` on the iphone, a real server, PostgreSQL 18, 20 runs; the first read of the block is answered 404, and the server's news is held until the comment box has closed | 20 pass |
| | the same 20 runs without the last part of the repair (news that arrives while nothing draws the link) | red: 14 of 20 fail, the link is plain text |

TODO: the other rows

## Not proven

TODO

## Contract change census

No contract of the server changes here.

| Call | Answer | Refusals | What the page does |
|---|---|---|---|
| an issue's comments | `{items, total, limit, offset}` in the place of the bare list | a problem document (RFC 9457) that keeps `code` and `error` | reads pages of 5,000 until it holds `total` rows |
| a document's comments | as above | as above | as above |

**Readers.** TODO

## Verification

TODO

Checks: `dispatch results --issue INFRA-10574` at `TODO-HEAD`
