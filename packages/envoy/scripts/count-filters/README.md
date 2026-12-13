# Count-filters HTTP driver

`count-filters.ts` drives `c-count-filters` against a real Dispatch over HTTP, without Playwright or a browser.
It compares each count read with the actual web app rules over the same caller's `GET /api/v1/inbox` rows, for two people, P and Q.
The count reads are `GET /api/v1/me/asks/waiting-count`, `GET /api/v1/projects/{key}/asks/waiting-count` and `GET /api/v1/me/asks/by-session`, beside the unread count the Inbox number adds (`GET /api/v1/me/replies?kind=reply,agent&limit=1`, as `myRepliesCountQuery` reads it).
The rules are imported from `packages/dispatch/web/src`: `waitingOnYou` (`features/inbox/BlockedOnYou.tsx`), `tallyBySession` (`features/agents/ask-tally.ts`) and `sessionIssueKeys` (`features/agents/agent-search.ts`).
They run on each caller's actual HTTP rows, not copied rules or fixtures.

## Isolated runner and CI

From the repository root, with dependencies and contracts built and `go` on `PATH` (unless `DISPATCH_COUNT_FILTERS_BINARY` names a prebuilt binary):

```bash
DISPATCH_TEST_DATABASE_URL=<test Postgres URL> bun packages/envoy/scripts/count-filters/run.ts
```

`run.ts` starts `startDispatchStack` from `packages/envoy-client/test/dispatch-stack.ts` with cookie identity and loopback-only dev sign-in.
The shared launcher builds this checkout's real Dispatch, owns its held port, creates and migrates an isolated database on `DISPATCH_TEST_DATABASE_URL`, waits for readiness, and stops the server and drops that database at the end.
The shared launcher gives out no database URL, so the runner reads its database's name through the stack's `readDatabase` and gives the driver that database on the `DISPATCH_TEST_DATABASE_URL` server, which is where the launcher made it.
The runner names `alice` and `bob` as the two dev sign-in logins, runs the driver in a child process, propagates its exit status, and stops the stack even when the driver fails.
Its scratch directory is under `TMPDIR` and is removed after the stack stops.
No fake roster is needed.
For a negative control, set `DISPATCH_COUNT_FILTERS_BINARY` to the absolute path of an existing Dispatch binary; the launcher runs that binary on its own isolated database instead of building this checkout.

The existing `envoy-session-stall` job runs two Bazel targets of `packages/envoy/scripts/BUILD.bazel` in its step **Run the reached session-stall suites with Bazel**: `count_filters_typecheck` typechecks this program, and `count_filters` runs `run.ts`.
The step fails when one fails and prints the log of each target that failed; the job keeps each target's `test.log`.
Both targets hold the imported web rules and what they import (`//packages/dispatch:count_filters_reads`), so a change to them selects the same job.
The `envoy-go-checks` unit excludes `count_filters` because it has no test Postgres.
It excludes `count_filters_typecheck` because `envoy-session-stall` already runs that check.

## Seed, reads and verdict

The driver signs P and Q in through the dev sign-in route and reads their canonical logins from `/auth/whoami`.
As the bearer, it creates public projects Y and X, each with P as its default assignee, so P owns both (`projects_owner_from_default`) and Q owns neither.
In Y it seeds an open ask waiting on P and one waiting on Q, each by a session; an answered ask; the closed issue's ask, open until its issue closes and withdrawn by the close; an open ask whose turn is a session's; and, for each person, one unread thread and one dismissed thread.
In X it seeds an open ask waiting on P and one waiting on Q through its issue's assignee, each by a session.
It writes everything while X is public, since the bearer acts for no person and sees no private project that does not list it.
No route writes project visibility or its access list, so parameterized Bun SQL makes X private and lists P in one transaction on the server's own database, with the statement `access.SetVisibility` makes and the row `access.AddPrincipal` writes.
The driver reads X back and refuses the seed unless X is private, P owns it and is listed, and Q is neither an owner nor a listed person or member of a listed group.
It also checks that P's access row stores `added_by` as a JSON object containing P's intended user actor, not a JSON string.

As each person it reads `GET /api/v1/inbox`, alone and with `?project=` of each project, `GET /api/v1/me/replies?kind=reply,agent` with `limit=1` and without, and the three count reads.
As Q it also reads `GET /api/v2/projects/{key}/issues` of X.
Before the parity assertions it prints one complete `RECORD:` line saying whether Q's Inbox lists an ask of X, with the request and the answer's rows of X.
An exposure is recorded as data, not hidden or used to weaken parity.
Every output line names the people by letter alone.
Each passing check prints `PASS: <step> <what>`, and the first failure prints `FAIL: <step> <what>: <observed>` and exits 1:

- `1`: each count read that answers equals the browser rules over that caller's Inbox rows (of that project, for a project's count), and each unread count equals the total of that caller's whole read of `/api/v1/me/replies`.

- `2`: the answered ask, the closed issue's ask and the dismissed threads count nowhere.

- `3`: Q's read of X's count answers the status and code Q's read of X's issues answers.

A seed it cannot write, or one that would prove nothing (an ask in the wrong state or a thread that was never unread), fails before the `RECORD:` line.
A read that gets no answer fails at `FAIL: read <request>: <observed>`.
The projects and sessions are named after the moment the driver starts.
The driver removes nothing itself: a private project changes what every reader of that server reads, so use an instance of its own, as the isolated runner does.

Parity does not prove that a caller can see an ask's project.
The API test `TestDispatchRLSReadsWritesAndSearch/condition16_inbox_and_counts` checks populated Inbox and count answers under the request role for an owner, a directly listed full member, a separately grouped full member and an unlisted reader.
It covers document asks, hidden issue joins, v1 historical reads and current v2 asks.
`TestInboxAndCountTagsFollowTheirReadersSight` checks that tags change with the reader's sight, and that a hidden project's count has the missing project's 404 answer.
`TestAgentRosterReadsFollowTheirReadersSight` checks both roster reads and their tags on both API versions, including an unchanged reader's tag after only a hidden session changes state.

## Direct driver inputs

To drive an isolated server already running, invoke `bun packages/envoy/scripts/count-filters/count-filters.ts` from the repository root with:

- `DISPATCH_URL`, the server's URL.

- `DISPATCH_TOKEN`, its agent bearer, or `DISPATCH_TOKEN_FILE`, a file holding it; neither is printed.

- `DATABASE_URL`, the database that server serves.

- `DEV_SIGNIN_P` and `DEV_SIGNIN_Q`, two different logins its dev sign-in route signs in.

An unset required input exits 2 before any write.
