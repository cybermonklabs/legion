# refactor(dispatch): the page reads the waiting credential requests at /api/v2 (INFRA-10470)

## Outcome

The web page asks for the credential requests that wait on the reader at `GET /api/v2/credential-requests`.
The Inbox, the sidebar's number and the machine login page show the same requests as before.

## Why

INFRA-10470 moves each caller of these `/api/v1` addresses to `/api/v2`, so that the old addresses can end.
INFRA-7486 owns this list: this change is for the case that its own move is not on `main` by 4 January 12:00Z.

## Change

- The answer is a page of the same rows, and the page reads each page of it.
  The caller is the approver, so the query `approver=me` goes.
- A Dispatch with no secrets broker answers `404 FEATURE_OFF` where the old address answered `null`.
  The client turns that refusal into `null`, so such a page still asks once and does not ask again every 15 seconds.
  The browser's console then shows one 404 for each load of a page on such a Dispatch.

## Proven by

RUNS

## Not proven

- The recordings were rewritten from their recorded `/api/v1` answers, not made again from a running server.
- No browser test runs the page against a Dispatch with no broker. The client's unit test covers that answer.

## Contract change census

No route, type or schema changes. The page sends `GET /api/v2/credential-requests?limit=200&offset=0`, which the released server already serves.

## Verification

VERIFICATION
