# Count-filters HTTP driver

`count-filters.ts` drives `c-count-filters` against a real Dispatch over HTTP, without Playwright or a browser.
It compares each count read with the actual web app rules over the same caller's `GET /api/v1/inbox` rows, for two people, P and Q.
The count reads are `GET /api/v1/me/asks/waiting-count`, `GET /api/v1/projects/{key}/asks/waiting-count` and `GET /api/v1/me/asks/by-session`, beside the unread count the Inbox number adds (`GET /api/v1/me/replies?kind=reply,agent&limit=1`, as `myRepliesCountQuery` reads it).
The rules are imported from `packages/dispatch/web/src`: `waitingOnYou` (`features/inbox/BlockedOnYou.tsx`), `tallyBySession` (`features/agents/ask-tally.ts`) and `sessionIssueKeys` (`features/agents/agent-search.ts`).
They run on each caller's actual HTTP rows, not copied rules or fixtures.

## Isolated runner and CI

From the repository root, with dependencies and contracts built and `go` on `PATH` (unless `DISPATCH_COUNT_FILTERS_BINARY` names a prebuilt binary, or `LEGION_ENVOY_STACK_BIN` names a directory holding `dispatch` built from this checkout):

```bash
DISPATCH_TEST_DATABASE_URL=<test Postgres URL> LEGION_PROOF_DEADLINE_MS=<epoch ms> bun packages/envoy/scripts/count-filters/run.ts
```

`run.ts` starts `startDispatchStack` from `packages/envoy-client/test/dispatch-stack.ts` with cookie identity and loopback-only dev sign-in.
The shared launcher starts this checkout's real Dispatch (the one in `LEGION_ENVOY_STACK_BIN`, else one it builds), owns its held port, creates and migrates an isolated database on `DISPATCH_TEST_DATABASE_URL`, waits for readiness, and stops the server and drops that database at the end.
The launcher's wait for the server to answer ends at `LEGION_PROOF_DEADLINE_MS`, the moment in epoch milliseconds by which it must serve; under Bazel's deadline the runner sets it to that deadline's end (`LEGION_DEADLINE_END`, which `bazel/sh/deadline.sh` exports) less 5 s, which a start that gives up has to stop what it started and name the server before `deadline.sh`'s TERM, and with neither variable the launcher refuses before it makes a database or starts the server.
The shared launcher gives out no database URL, so the runner reads its database's name through the stack's `readDatabase` and gives the driver that database on the `DISPATCH_TEST_DATABASE_URL` server, which is where the launcher made it.
The runner names `alice` and `bob` as the two dev sign-in logins, runs the driver in a child process, propagates its exit status, and stops the stack even when the driver fails.
Its scratch directory is under `TMPDIR` and is removed after the stack stops.
Under Bazel's deadline the runner hands the stack's shared waits that deadline's end (`LEGION_DEADLINE_END`, which `bazel/sh/deadline.sh` exports) less 5 s as `LEGION_PROOF_DEADLINE_MS`, so a drop that a backend outlives waits for that backend to leave until then, and a drop that gives up still names the backend before `deadline.sh`'s TERM; run with neither variable, such a drop fails at once, naming the backend.
No fake roster is needed.
For a negative control, set `DISPATCH_COUNT_FILTERS_BINARY` to the absolute path of an existing Dispatch binary; the launcher runs that binary on its own isolated database instead of this checkout's Dispatch, whether that one would come from `LEGION_ENVOY_STACK_BIN` or from a build.

`//packages/envoy/scripts:count_filters_typecheck` typechecks the driver.
`//packages/envoy/scripts:count_filters` runs the driver in the sandbox with Dispatch from
`//packages/envoy:envoy_stack_binaries`. Bazel supplies the binary as a runfile and starts the
test's PostgreSQL service. The test does not use the CI job's database or build Dispatch during the run.
Both targets hold the imported web rules and what they import (`//packages/dispatch:count_filters_reads`), so a change to them selects both.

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

## Direct driver inputs

To drive an isolated server already running, invoke `bun packages/envoy/scripts/count-filters/count-filters.ts` from the repository root with:

- `DISPATCH_URL`, the server's URL.

- `DISPATCH_TOKEN`, its agent bearer, or `DISPATCH_TOKEN_FILE`, a file holding it; neither is printed.

- `DATABASE_URL`, the database that server serves.

- `DEV_SIGNIN_P` and `DEV_SIGNIN_Q`, two different logins its dev sign-in route signs in.

An unset required input exits 2 before any write.
