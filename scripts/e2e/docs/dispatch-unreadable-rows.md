# dispatch-unreadable-rows.sh

- `dispatch-unreadable-rows.sh`

  A caller who may not read a row, one of a project it does not read or one of no project whose conversation access refuses it, gets, from each Dispatch write route whose worker `/api/v1` and `/api/v2` share, the answer of an id that no row holds, and a caller who may read the row gets the base build's answer.
  The proof starts the head's build, the base's and the build of the head's merge base with `main`, and runs only by workflow dispatch on a branch.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-unreadable-rows.sh
```

`TestUnreadableRowsLive` starts the head's and the base's Dispatch on separate databases in the loopback PostgreSQL server with pgvector that `LEGION_TEST_PG_DSN` names, and makes the same rows on each.
It signs a person in through `dev-oidc-issuer` and takes seven callers: the browser sign-in, a personal token with the person scope, a broker token of that person held to project SRV, the broker's delegation of SRV to a session of that person, the person's approve-only token, and two broker tokens of a restricted member, one held to the public project PUB and one held to no project.
Project SRV is private, with another person as its owner and an empty access list, so the person reads none of it; no access list names the restricted member, so it reads no project, PUB included.
An issue of SRV holds a comment, an issue message, a question and an approval request of its spec, each made by an agent session, and a result of its check; a child issue of PUB holds a result recorded against that check; another issue of PUB holds the same four rows and a result of its own, which only the restricted member may not read.
Rows of no project: two conversations, each a direct message SRV's owner sends a session and a comment and a question of that session on a file of its own conversation, one of a session that no proved write ties to anybody and one of a session whose credential names SRV alone and acts for SRV's owner, which uploads its file on that credential; a thread between SRV's owner and another person; and a message whose parties are absent.
No route writes a comment or an ask on a conversation's file, a message between two people or one whose node names no party, so the test writes those in the database as an older build left them.

Its `conversation-rule` subtest runs first: the head's capability route, which writes nothing, must judge the browser's, the personal token's and the restricted member's edit of each conversation row as it judges the edit of an id that no row holds, at-call `TARGET_NOT_READABLE`.
It also records how the head's conversation rule judges each of those callers for the message whose parties are absent.
If it fails, no other subtest runs.

Its `hidden-rows` subtest sends each route to the head as each caller, once for an id that no row holds and once for each row of the route's kind that the caller may not read, each naming its row by its full id.
The routes are PATCH and DELETE `/api/v1/comments/{id}`, its resolve, accept, reject and reopen, PATCH and DELETE `/api/v1/messages/{id}`, POST `/api/v1/results/{id}/retract`, PATCH `/api/v1/asks/{id}`, its resolve, answer and decline, PUT `/api/v1/asks/{id}/asked-of`, and the `/api/v2` routes that share their workers: PATCH and DELETE `/api/v2/comments/{id}`, PUT `/api/v2/comments/{id}/body`, each state of PUT `/api/v2/comments/{id}/state`, PATCH and DELETE `/api/v2/messages/{id}`, PUT `/api/v2/results/{id}/state`, PATCH `/api/v2/asks/{id}` with a question and with `asked_of`, and each state of PUT `/api/v2/asks/{id}/state`.
Each ask route sends the question and the approval request apart.
The approve-only token is sent POST `/api/v1/asks/{id}/answer` and PUT `/api/v2/asks/{id}/state` answered alone, each with an `Idempotency-Key`.
Every caller is sent SRV's rows and both conversations' rows; the restricted member's tokens are sent PUB's rows too; the restricted member's tokens, the token held to SRV and the delegation are sent the thread between two people; and each caller is sent the message whose parties are absent where the head's rule refuses it.
The two tokens held to a project and the delegation send each pair a second time with a body the route's decoder refuses.
Each pair must answer one status, code and body, with the request's own id written `{id}` in the body.
The id that no row holds must get its version's missing-row answer: 404 NOT_FOUND on `/api/v1`, 404 RESULT_NOT_FOUND for a result there, and the route's own 404 on `/api/v2`; a token held to a project gets 403 PROJECT_SCOPE, and the delegation 403 DELEGATION_ONLY_TOKEN.
On `/api/v1` the answer with the route's own body must also be the base's answer to the same request.
A `/api/v1` route that needs the person scope refuses a token held to a project 403 OAUTH_SCOPE_REQUIRED before the project check, whatever its id names.
A failed pair names the route, its version, the caller, the body and both answers, and says so where the answer names the row's author or the ask's kind.

Its `admitted-rows` subtest sends each message route as the browser and the personal token, whose person is a full member and no party, to the thread between two people, and to the message whose parties are absent where the head's rule admits it, at both builds.
The head must answer the base's status, a refusal's code and, on `/api/v1`, a refusal's body: today's 403 NOT_AUTHOR.

Its `readable-rows` subtest sends each route to both builds as the browser, the personal token, the token held to SRV and, on its two routes, the approve-only token, each time for a PUB row made for that request alone on each, so no request meets a row an earlier one changed.
The head must answer the base's status, a refusal's code and, on `/api/v1`, a refusal's body.

Its `v1-index` subtest starts a third Dispatch, the build of the head's merge base with `main` that `SERVED_ADDRESSES_E2E_MERGE_BASE_BIN` names, and holds the head's `GET /api/v1` to its bytes.
The index lists every route in `main`'s words, which `main` changes after the base commit, so the base's bytes would fail it for a change that is no defect.
A setting the test reads that is missing fails it, never skips it.

`TestUnreadableRowsLiveTester` holds the same rule on the head's Dispatch alone, for more callers and more rows.
Its owner writes every row through the routes while the projects are public, and the test then writes in SQL what no route writes: a project made private, the access lists, a restricted member, and the rows and keys an older build left.
Its `hidden` subtest sends each of those routes, once for an id that no row holds and once for a row of a project its caller may not read, as the browser sign-in, a personal token, a broker token naming that project and the broker's delegation of that project, the last two with a body the decoder refuses as well, and as a restricted member's two tokens on a public project whose access list does not name them.
Each pair must answer one status, code and body, and the id that no row holds must get its version's missing-row answer.
`agent-credentials` holds the shared agent token and a service-account token of the bare issuer to the same rule, and the later subtests hold to it the results' rows, the rows whose rules read the stored row, kept Idempotency-Keys and keys in the merge base's form, short ids, and the credentials that read less than their person.
`reader`, `result-readers`, `kept-readers`, `short-readers` and `approve-readers` write each answer to a caller who may read the row to the file `UNREADABLE_ROWS_READER_OUT` names, and `index` writes `GET /api/v1`'s body to the file `UNREADABLE_ROWS_INDEX_OUT` names.

The script runs `TestUnreadableRowsLive` and the whole of `TestUnreadableRowsLiveTester` against the head's build in one `go test`, so a build that fails one test still runs the other.
It then runs `TestUnreadableRowsLiveTester`'s `reader`, `result-readers`, `kept-readers` and `approve-readers` alone, which send no request for a row its caller may not read, twice: against the head's build in the checkout, and against the base build in the base commit's tree, into which it copies the checkout's `unreadable_rows_tester*_e2e_test.go` files.
The two reader files must be equal line for line.
It runs `short-readers` and `index` alone the same way, against the head's build and against the merge base's build in the merge base's tree.
The two reader files must be equal line for line, and the two index files byte for byte: the index is held to the merge base, as `v1-index` holds it, since `main` changes its words after the base commit.
A step fails when `go test` fails, when a test or a subtest it runs prints no `--- PASS` line, or when its two files differ, and its FAIL line names the step.

The script builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies the corresponding executable.
It builds main's commit 78952305fa53e362428d52dd6c10fb45f64dd262 as the base, in a directory of its own, and fetches that commit from `origin` only if the checkout lacks it ([`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh)).
It reads the merge base of the checkout's `HEAD` with `main` from `origin` and builds it the same way, for `v1-index`, `short-readers` and `index`, so `HEAD` must be on `origin` and must not be its own merge base with `main`.
Set `BASE_COMMIT` to take a different commit as the base, or `BASE_BIN` to supply that commit's build; the script takes the commit's tree either way, since the tester's base run runs there.
It needs Go, Python 3, libpq, Git and tar.

The hosted proof runs only on request, since it holds the head to a fixed commit of main:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=dispatch-unreadable-rows
```

A pass prints, in the job log, `--- PASS: TestUnreadableRowsLive` with its five named subtest pass lines (`conversation-rule`, `hidden-rows`, `admitted-rows`, `readable-rows` and `v1-index`) and `--- PASS: TestUnreadableRowsLiveTester` with its thirteen, from `hidden` to `approve-readers`, then `--- PASS: TestUnreadableRowsLiveTester` with the four readers' subtest pass lines twice, and with the pass lines of `short-readers` and `index` twice.
Its last line is `dispatch unreadable rows e2e: PASS in <n>s: TestUnreadableRowsLive and TestUnreadableRowsLiveTester passed, and the head's readers answered as the base's and the merge base's`.
A failing local run names the failing step and prints the directory that holds its logs and its answer files.

Each negative control is a copy of the tree with one change, built and set as `DISPATCH_BIN`, and the run stops at the head's tests.
Without the read check of the comment edit's worker (`requireCommentReads` in `editCommentAs`, `packages/envoy/internal/dispatch/api/comment_actions.go`), `hidden-rows` fails on PATCH `/api/v1/comments/{id}` for the browser, the personal token and the restricted member's token, each hidden comment answered 403 NOT_AUTHOR naming its author.
The same build fails `TestUnreadableRowsLiveTester` in the same `go test`: `hidden/v1-comment-edit` fails for the browser and the personal token, the private project's comment answered 403 NOT_AUTHOR where an id that no row holds answers 404 NOT_FOUND, and the FAIL line names both tests.
Without the read check of the approve-only gate (`requireCallerReads` in `gateApproveOnlyAskAnswer`, `approve_policy.go`), `hidden-rows` fails on POST `/api/v1/asks/{id}/answer` and PUT `/api/v2/asks/{id}/state` answered for the approve-only token, each hidden question answered 403 APPROVE_ONLY_TOKEN naming the ask's kind.
With the project check reading a row its caller may not read only after the decoder (`withinProjectScope` in `project_scope.go`, a second check after the decoder's row in `route_layers.go`), `hidden-rows` fails on the `/api/v2` routes for the two tokens held to a project with a body the decoder refuses, 400 against 403 PROJECT_SCOPE.
Without the read check of the message edit's worker (`requireMessageReads` in `editMessageAs`, `message_corrections.go`), `hidden-rows` fails on PATCH `/api/v1/messages/{id}`, each direct message answered 403 NOT_AUTHOR naming its author.
With every row of no project hidden from each caller who is not a party (`rowOfNoProjectReadable`'s reads in `v2_threads.go`), `admitted-rows` fails: the full member's answer on the thread between two people is 404 NOT_FOUND where the base's is 403 NOT_AUTHOR.
