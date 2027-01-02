# dispatch-unreadable-rows.sh

- `dispatch-unreadable-rows.sh`

  A caller who may not read a row, one of a project it does not read or one of no project whose conversation access refuses it, gets, from each Dispatch write route whose worker `/api/v1` and `/api/v2` share, the answer of an id that no row holds, and a caller who may read the row gets the base build's answer.
  The base is the build of the head's merge base with `main`; the proof starts it and the head's build when invoked as shown below.
  No workflow invokes this script.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/dispatch-unreadable-rows.sh
```

`TestUnreadableRowsLive` starts the head's and the base's Dispatch, the base built at the head's merge base with `main` that `DISPATCH_TEST_BASE_BIN` names, on separate databases in the loopback PostgreSQL server with pgvector that `LEGION_TEST_PG_DSN` names, and makes the same rows on each.
It signs a person in through `dev-oidc-issuer` and takes seven callers: the browser sign-in, a personal token with the person scope, a broker token of that person held to project SRV, the broker's delegation of SRV to a session of that person, the person's approve-only token, and two broker tokens of a restricted member, one held to the public project PUB and one held to no project.
Project SRV is private, with another person as its owner and an empty access list, so the person reads none of it; no access list names the restricted member, so it reads no project, PUB included.
An issue of SRV holds a comment, an issue message, a question and an approval request of its spec, each made by an agent session, and a result of its check; a child issue of PUB holds a result recorded against that check; another issue of PUB holds the same four rows and a result of its own, which only the restricted member may not read.
Rows of no project: two conversations, each a direct message SRV's owner sends a session and a comment and a question of that session on a file of its own conversation, one of a session that no proved write ties to anybody and that a stored row places in SRV, and one of a session whose credential names SRV alone and acts for SRV's owner, which uploads its file on that credential; a thread between SRV's owner and another person; and a message whose parties are absent.
No route writes a comment or an ask on a conversation's file, a message between two people or one whose node names no party, so the test writes those in the database as an older build left them.
The row that places the first session in SRV is written there too, on both servers.

The test logs the path and SHA-256 of the program each side runs, and fails where the two are one program, since a pair of its answers would then compare nothing.
Both are production builds, without `-tags testhooks`.
The test asks each one for the read check's hook route, and fails before its first subtest unless the answer is `404 NO_ROUTE`.

Before it starts a server, the test holds its route list to the route declarations in `packages/envoy/internal/dispatch/api`: the `/api/v1` routes of the rule, each one's declared `/api/v2` successor, PUT `/api/v2/comments/{id}/body`, and each state, body form and row kind those routes take.
A route, state, body form or row kind that the list lacks, or holds beyond them, fails it.

Its `conversation-rule` subtest runs first.
It asks the head's read check with each caller's own credential, through a test hook that a third process serves on the head's database, since the two servers that answer the pairs have no hook route.
That process runs a second build of the head, with `-tags testhooks`, which `DISPATCH_TEST_HOOKED_BIN` names.
The test fails unless the Go build information of the head's two builds differs in that tag alone, and the environments of their processes differ only in each process's own directories, port and listening socket.
The read check must refuse every caller each row of both session conversations, and must admit a row of the readable issue to exactly the callers the test sends a readable row.
The full member's two-person thread comparisons require read admission independently of the hook's answer; the message whose parties are absent follows the head's actual read rule.
If it fails, no other subtest runs.

Its `hidden-rows` subtest sends each route to the head as each caller, once for an id that no row holds and once for each row of the route's kind that the caller may not read, each naming its row by its full id.
The routes are PATCH and DELETE `/api/v1/comments/{id}`, its resolve, accept, reject and reopen, PATCH and DELETE `/api/v1/messages/{id}`, POST `/api/v1/results/{id}/retract`, PATCH `/api/v1/asks/{id}`, its resolve with each of its two kinds, answer and decline, PUT `/api/v1/asks/{id}/asked-of`, and the `/api/v2` routes that share their workers: PATCH and DELETE `/api/v2/comments/{id}`, PUT `/api/v2/comments/{id}/body`, each state of PUT `/api/v2/comments/{id}/state`, PATCH and DELETE `/api/v2/messages/{id}`, PUT `/api/v2/results/{id}/state`, PATCH `/api/v2/asks/{id}` with a question and with `asked_of`, and each state of PUT `/api/v2/asks/{id}/state`.
Each ask route sends the question and the approval request apart.
The approve-only token is sent POST `/api/v1/asks/{id}/answer` and each state of PUT `/api/v2/asks/{id}/state` alone, each with an `Idempotency-Key`.
Any state but `answered` answers it 403 APPROVE_ONLY_TOKEN with the state-gate reason that names the sent state, not the route-list or ask-kind refusal that shares that code.
Every caller is sent SRV's rows and both conversations' rows; the restricted member's tokens are sent PUB's rows too; the restricted member's tokens, the token held to SRV and the delegation are sent the thread between two people; and each caller is sent the message whose parties are absent where the head's rule refuses it.
The two tokens held to a project and the delegation send each pair a second time with a body the route's decoder refuses.
The two v1 ask-resolution kinds share one decoder-refused payload, which runs with `resolved`, not again with `retracted`.
Each pair must answer one status, code and body, with the request's own id written `{id}` in the body.
The id that no row holds must get its version's missing-row answer: 404 NOT_FOUND on `/api/v1`, 404 RESULT_NOT_FOUND for a result there, and the route's own 404 on `/api/v2`; a token held to a project gets 403 PROJECT_SCOPE, and the delegation 403 DELEGATION_ONLY_TOKEN.
On `/api/v1` the answer with the route's own body must also be the base's answer to the same request.
A `/api/v1` route that needs the person scope refuses a token held to a project 403 OAUTH_SCOPE_REQUIRED before the project check, whatever its id names.
A failed pair names the route, its version, the caller, the body and both answers, and says so where the answer names the row's author or the ask's kind.

Its `admitted-rows` subtest sends each message route to both builds for the full-member two-person comparisons and for each caller the head's read check admits to the message whose parties are absent.
The head must answer the base's status, a refusal's code and, on `/api/v1`, a refusal's body: today's 403 NOT_AUTHOR for the browser and the personal token, whose person is a full member and no party, and 403 PROJECT_SCOPE for the token held to SRV, which names no project the thread belongs to.

Its `readable-rows` subtest sends each route to both builds as the browser, the personal token, the token held to SRV and the delegation, and on the two ask routes as the approve-only token, each time for a PUB row made for that request alone on each, so no request meets a row an earlier one changed.
The head must answer the base's status, a refusal's code and, on `/api/v1`, a refusal's body.
For a named token's readable v1 ask retraction, PROJECT_SCOPE cannot stand in for passage through the project gate; a later approval-author refusal may still match the base.

Its `v1-index` subtest holds the head's `GET /api/v1` to the base's bytes.

Its `delegated-resolutions` subtest gives the person access to SRV, then resolves a new comment of SRV as the delegation, on POST `/api/v1/comments/{id}/resolve` and on PUT `/api/v2/comments/{id}/state` with `resolved`.
Both builds must answer 200 and store the comment resolved: these are the only two writes of this route list whose delegated bodies the policy admits.

Its `restricted-retractions` subtest gives the restricted member access to PUB, then sends POST `/api/v1/asks/{id}/resolve` with `kind: retracted` for a fresh question and approval request as the restricted member's project-scoped token, on both builds, and removes both grants at the end.

Its `conversation-retractions` subtest compares v1 `kind: retracted` answers on a person-scoped session's conversation-file ask and block ask, first as a full member and then as a restricted member who is a participant.
The ordinary ask is open; the block ask retains the resolved state of the legacy fixture.
The read check must admit the actual credential.
Both builds must give the same status, refusal code and v1 refusal body.
An equal `500 INTERNAL` proves only that the response is preserved, not that the mutation succeeded.

Each of `hidden-rows`, `admitted-rows` and `readable-rows` checks its complete comparison plan against the required cases before sending a request.
Its leaf subtests are named by caller, body form and row relationship, so Go's `-run` can select missing comparisons without repeating the other rows.
An empty selection fails, and each selected case must produce exactly one terminal observation.
The `delegated-resolutions`, `restricted-retractions` and `conversation-retractions` subtests also check their complete offered cases before selection and require one terminal observation for each selected case.
Their setup and proof requests run only for selected cases.
Each compared case prints one `unreadable-native-terminal` line with the case's name and both answers.
A filter that matches the root but no supported group fails; an intentional index-only run remains supported.
Selected conversation comparisons establish their actual read precondition even when `conversation-rule` is filtered out.
A setting the test reads that is missing fails it, never skips it.

`TestUnreadableRowsLiveTester` holds the same rule on the head's Dispatch alone, for more callers and more rows.
Its owner writes every row through the routes while the projects are public, and the test then writes in SQL what no route writes: a project made private, the access lists, a restricted member, and the rows and keys an older build left.
Its `hidden` subtest sends each of those routes, once for an id that no row holds and once for a row of a project its caller may not read, as the browser sign-in, a personal token, a broker token naming that project and the broker's delegation of that project, the last two with a body the decoder refuses as well, and as a restricted member's two tokens on a public project whose access list does not name them.
Each pair must answer one status, code and body, and the id that no row holds must get its version's missing-row answer.
`agent-credentials` holds the shared agent token and a service-account token of the bare issuer to the same rule, and the later subtests hold to it the results' rows, the rows whose rules read the stored row, kept Idempotency-Keys and keys in the merge base's form, short ids, and the credentials that read less than their person.
Before its pairs, `read-order` logs which writes the outer sight hold answers for each caller, read from the routes that a server without test hooks composes and the gates' conditions, and writes that list to the file `UNREADABLE_ROWS_OUTER_SIGHT_OUT` names, where it is set; those pairs must echo no `Idempotency-Key` and leave every key as it was, and every other request sent under a key must echo it, but the approve-only token's, which its gate answers before the keyed layer.
With `UNREADABLE_ROWS_OUTER_SIGHT=bypassed` the test takes its server for a build whose writes skip that hold, and holds each pair to the route's own read check instead; this script runs the mounted build alone and passes on no inherited `UNREADABLE_ROWS_` setting.
`reader`, `result-readers`, `kept-readers` and `short-readers` write each answer to a caller who may read the row to the file `UNREADABLE_ROWS_READER_OUT` names.
`approve-readers` sends the approve-only token's answers for approval requests of a private project its person reads, on `/api/v1` and `/api/v2`, with and without an `Idempotency-Key`, each paired with a full id that no row holds, and writes each answer for the approval request, the missing-id answer, to the same file.
`index` writes `GET /api/v1`'s body to the file `UNREADABLE_ROWS_INDEX_OUT` names.
`reader`, `hidden-reader`, `kept-readers`, `merge-base-keys` and `read-order/kept-keys` support route and caller filters without sending the other routes' comparison requests.
The reader leaf restores any earlier readers' writes needed for its full-run prestate; those setup responses are not comparison output or coverage.

The script runs `TestUnreadableRowsLive` and the whole of `TestUnreadableRowsLiveTester` against the head's build in one `go test`, so a build that fails one test still runs the other.
It then runs `TestUnreadableRowsLiveTester`'s `reader`, `result-readers`, `kept-readers`, `approve-readers`, `short-readers` and `index` alone, twice: against the head's build in the checkout, and against the merge base's build in the merge base's tree, into which it copies the checkout's `unreadable_rows_tester*_e2e_test.go` files.
Only `approve-readers` among them sends a request for a row its caller may not read, and both builds give it the missing-id answer.
The two reader files must be equal line for line, and the two index files byte for byte.
A step fails when `go test` fails, when a test or a subtest it runs prints no `--- PASS` line, or when its two files differ, and its FAIL line names the step.
Each `go test` gives an empty `-skip`, so a `-skip` in the caller's `GOFLAGS` leaves out no comparison of a group whose `--- PASS` line still prints.

The script builds the checkout's `envoy-dispatch` without a tag to answer the pairs, and with `-tags testhooks` for the read check alone.
`DISPATCH_BIN` and `DISPATCH_HOOKED_BIN` supply those two builds instead; the script stops where only one of them is set.
Each `go test` builds the `dev-oidc-issuer` of the tree it runs in.
The script reads the merge base of the checkout's `HEAD` with `main` from `origin`, fetches it from `origin` only if the checkout lacks it (`lib/merge-base.sh`), and builds it without a tag as the base, in a directory of its own, so `HEAD` must be on `origin` and must not be its own merge base with `main`.
Where the merge base predates the move to `cmd/dispatchd`, the script copies the tester files into, builds and tests the server's directory before the move.
It needs Go, Python 3, libpq, Git and tar.

It never runs on push or on a pull request and is not a required check.

A pass prints `--- PASS: TestUnreadableRowsLive` with its eight named subtest pass lines (`conversation-rule`, `hidden-rows`, `admitted-rows`, `readable-rows`, `v1-index`, `delegated-resolutions`, `restricted-retractions` and `conversation-retractions`) and `--- PASS: TestUnreadableRowsLiveTester` with its fourteen, from `hidden` to `approve-readers`, then `--- PASS: TestUnreadableRowsLiveTester` with the six readers' subtest pass lines twice.
Its last line is `dispatch unreadable rows e2e: PASS in <n>s: TestUnreadableRowsLive and TestUnreadableRowsLiveTester passed, and the head's readers answered as the merge base's`.
A failing local run names the failing step and prints the directory that holds its logs and its answer files.

Each negative control runs in a scratch copy, built without a tag and set as `DISPATCH_BIN`, and built with `-tags testhooks` and set as `DISPATCH_HOOKED_BIN`, and stops at the head's tests.
For a worker-removal control, disable only the outer sight hold on that route in both the normal and mutant scratch builds; otherwise it masks removal of the worker's read check.
Keep credential, project, prefix, decoder and keyed layers unchanged, and keep that shared setup patch separate from the worker-removal mutation.
Run the worker's affected pairs directly with `UNREADABLE_ROWS_OUTER_SIGHT=bypassed go -C packages/envoy test $(packages/envoy/scripts/nats-server-stamp.sh) -tags e2e,testhooks -count=1 -v -run '^TestUnreadableRowsLiveTester$/^hidden$/^v1-comment-edit$' ./cmd/dispatchd`, with the test's other required settings and the corresponding scratch build in `DISPATCH_TEST_HEAD_BIN`.
Use the same mode for the normal and worker-removal scratch builds; the wrapper unsets inherited `UNREADABLE_ROWS_*` settings, so it cannot carry this control mode.
The unmodified native proof uses neither scratch patch nor this mode.
With the head's program named for both builds (`DISPATCH_TEST_BASE_BIN` set to the file that `DISPATCH_TEST_HEAD_BIN` names, in a `go test` run without the script), `TestUnreadableRowsLive` stops before its first subtest and names the one SHA-256.
With the head built with `-tags testhooks` as `DISPATCH_BIN` too, `TestUnreadableRowsLive` stops before its first subtest and names the hook route that the head serves.
Without the read check of the comment edit's worker (`requireCommentReads` in `editCommentAs`, `packages/envoy/internal/dispatch/api/conversations/comment_actions.go`), `hidden-rows` fails on PATCH `/api/v1/comments/{id}` for the browser, the personal token and the restricted member's token, each hidden comment answered 403 NOT_AUTHOR naming its author.
The same build fails `TestUnreadableRowsLiveTester` in the same `go test`: `hidden/v1-comment-edit` fails for the browser and the personal token, the private project's comment answered 403 NOT_AUTHOR where an id that no row holds answers 404 NOT_FOUND, and the FAIL line names both tests.
Without the read check of the approve-only gate (`RequireCallerReads` in `gateApproveOnlyAskAnswer`, `approve_policy.go`), `hidden-rows` fails on POST `/api/v1/asks/{id}/answer` and PUT `/api/v2/asks/{id}/state` answered for the approve-only token under an Idempotency-Key, each hidden question answered 403 APPROVE_ONLY_TOKEN naming the ask's kind.
With the project check reading a row its caller may not read only after the decoder (`withinProjectScope` in `project_scope.go`, a second check after the decoder's row in `route_layers.go`), `hidden-rows` fails on the `/api/v2` routes for the two tokens held to a project with a body the decoder refuses, 400 against 403 PROJECT_SCOPE.
Without the read check of the message edit's worker (`requireMessageReads` in `editMessageAs`, `message_corrections.go`), `hidden-rows` fails on PATCH `/api/v1/messages/{id}`, each direct message answered 403 NOT_AUTHOR naming its author.
With every row of no project hidden from each caller who is not a party (the open viewer's terms of `PartyClause`, `packages/envoy/internal/dispatch/access/access.go`, which `MessageClause` and the sight statements read), `admitted-rows` fails: the full member's answer on the thread between two people is 404 NOT_FOUND where the base's is 403 NOT_AUTHOR.
