# dispatch-unreadable-rows.sh

- `dispatch-unreadable-rows.sh`

  A caller who may not read a row, one of a project it does not read or one of no project whose conversation access refuses it, gets, from each Dispatch write route whose worker `/api/v1` and `/api/v2` share, the answer of an id that no row holds, and a caller who may read the row gets the base build's answer.
  The proof starts both builds and runs only by workflow dispatch on a branch.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-unreadable-rows.sh
```

`TestUnreadableRowsLive` starts the head's and the base's Dispatch on separate databases in the loopback PostgreSQL server with pgvector that `LEGION_TEST_PG_DSN` names, and makes the same rows on each.
It signs a person in through `dev-oidc-issuer` and takes three callers: the browser sign-in, a personal token with the person scope, and a person's broker token held to project SRV, which the project check lets through to SRV's rows.
Project SRV is private, with another person as its owner and an empty access list, so the person reads none of it.
An issue of SRV holds a comment, an issue message, a question and an approval request of its spec, each made by an agent session, and a result of its check; a child issue of the public project PUB holds a result recorded against that check.
Three rows belong to no project: a direct message that SRV's owner sends to another session, and a comment and a question of that session on a file of its own conversation.
No route writes a comment or an ask on a conversation's file, so the test uploads the file through the server and stores those two rows in the database as an older build left them.
No caller is a party to that conversation, and access's conversation rules (the message's, and the rule of an item on a conversation file) refuse each caller those rows: every session party is held to the session rules, which pass no caller a session that no proved write ties to anybody.

Its `hidden-rows` subtest sends each route to the head as each caller, once for an id that no row holds and once for each row of the route's kind that the caller may not read, each naming its row by its full id.
The routes are PATCH and DELETE `/api/v1/comments/{id}`, its resolve, accept, reject and reopen, PATCH and DELETE `/api/v1/messages/{id}`, POST `/api/v1/results/{id}/retract`, PATCH `/api/v1/asks/{id}`, its resolve, answer and decline, PUT `/api/v1/asks/{id}/asked-of`, and the `/api/v2` routes that share their workers: PATCH and DELETE `/api/v2/comments/{id}`, PUT `/api/v2/comments/{id}/body`, each state of PUT `/api/v2/comments/{id}/state`, PATCH and DELETE `/api/v2/messages/{id}`, PUT `/api/v2/results/{id}/state`, PATCH `/api/v2/asks/{id}` with a question and with `asked_of`, and each state of PUT `/api/v2/asks/{id}/state`.
Each ask route sends the question and the approval request apart.
Each pair must answer one status, code and body, with the request's own id written `{id}` in the body.
The id that no row holds must get its version's missing-row answer: 404 NOT_FOUND on `/api/v1`, 404 RESULT_NOT_FOUND for a result there, the route's own 404 on `/api/v2`, and 403 PROJECT_SCOPE for the project-scoped token.
On `/api/v1` it must also be the base's answer to the same request.
A `/api/v1` route that needs the person scope refuses the project-scoped token 403 OAUTH_SCOPE_REQUIRED before the project check, whatever its id names.
The project-scoped token's pair is held to 403 PROJECT_SCOPE on the `/api/v2` requests that need the person scope too (`asked_of`, answered and declined), whose authority gate runs after the project check.
A failed pair names the route, its version, the caller and both answers, and says so where the answer names the row's author.

Its `readable-rows` subtest sends each route as each caller to both builds, each time for a PUB row made for that request alone on each, so no request meets a row an earlier one changed.
The head must answer the base's status, a refusal's code and, on `/api/v1`, a refusal's body.
Its `v1-index` subtest holds `GET /api/v1` to the base's bytes.

The script builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies the corresponding executable.
It builds main's commit 78952305fa53e362428d52dd6c10fb45f64dd262 as the base, in a directory of its own, and fetches that commit from `origin` only if the checkout lacks it ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)).
Set `BASE_COMMIT` to build a different commit or `BASE_BIN` to supply the base binary without fetching or building it.
It needs Go, Python 3 and libpq; building the base also needs Git and tar.

The hosted proof runs only on request, since it holds the head to a fixed commit of main:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=dispatch-unreadable-rows
```

A pass has `--- PASS: TestUnreadableRowsLive` and its three named subtest pass lines in the job log, followed by `dispatch unreadable rows e2e: PASS in <n>s: TestUnreadableRowsLive passed`.
A failing local run names the failing step and prints the directory that holds its logs.
For the negative control, remove the read check from the comment edit's worker, `requireCommentReads` in `editCommentAs` (`packages/envoy/internal/dispatch/api/comment_actions.go`), in a copy of the tree, and set `DISPATCH_BIN` to that copy's build: `hidden-rows` fails on PATCH `/api/v1/comments/{id}` for the browser and the personal token, the hidden comment answered 403 NOT_AUTHOR naming its author; the project check still refuses the project-scoped token first.
The control for the message author is the same with `requireMessageReads` in the message edit's worker, `editMessageAs` (`packages/envoy/internal/dispatch/api/message_corrections.go`): `hidden-rows` fails on PATCH `/api/v1/messages/{id}` for the browser and the personal token, SRV's message and the direct message each answered 403 NOT_AUTHOR naming its author where an id that no row holds answers 404 NOT_FOUND.
