# force-start.sh

- `force-start.sh`

  Runs `TestForceStartRunningStack` with `-tags e2e` against one real Dispatch API/web app, broker, JetStream bus and full daemon.
  It composes the broker fixture of [`dispatch-broker.sh`](dispatch-broker.md) with the existing sandbox runtime, Kubernetes-controller stand-in, real launchers and scripted shimwire agents.
  The first accepted decision comes from the broker-proven own-project daemon.
  Every successful surface must also deliver the actual first prompt with a persistent request, act, decision, permit, task and entry.
  A queued task alone does not pass.

## Running it

Run only in an isolated remote build Job.
Set `TMPDIR`, `LEGION_TEST_PG_DSN`, `LEGION_E2E_FORCE_START_BROWSER` (an installed Chromium executable) and `LEGION_E2E_FORCE_START_OUT` (non-secret artifacts).
Then run `bash scripts/e2e/force-start.sh`.
The harness sets `BROKER_TEST_DATABASE_URL` to the isolated test DSN.
Dispatch gets a new database from `LEGION_TEST_PG_DSN`, not `DISPATCH_TEST_DATABASE_URL`.
The script builds the web app and `legion`, then runs `GOGC=20 GOMAXPROCS=2 go test -p=1 -parallel=1 -tags e2e -count=1 -timeout 45m -v -run '^TestForceStartRunningStack$' ./internal/daemon` from `packages/daemon`.
The Go fixture builds the real Dispatch and listener binaries through `internal/testbuild`.
The daemon boots under `dispatch_token_broker` on its own pod identity: `AGENT_SECRETS_URL`, `AGENT_SECRETS_MACHINE_IDENTITY=kubernetes` and `AGENT_SECRETS_MACHINE_TOKEN_FILE`, which names a projected token of the broker rig's daemon exchange account.
It gives the token it trades to Dispatch and to the listener, which takes broker tokens.
There is no model-provider credential or deployed-service input.

## The bus and its restarts

Without external bus settings, the script starts a `nats-server` of its own, with JetStream on, listening on `127.0.0.1` alone, and with its own persistent JetStream directory.
It runs the binary `LEGION_E2E_FORCE_START_NATS_SERVER` names, an absolute path, or the `nats-server` on `PATH` when that is unset.
Before any build, it refuses a missing binary and one whose `--version` names no release or a release older than 2.15.3, the oldest server `packages/daemon/internal/testnats` runs its tests on.
A prerelease of 2.15.3 counts as older, as it does in `testnats`.
With an external bus, set `LEGION_TEST_NATS_URL`, `LEGION_TEST_NATS_MONITOR_URL` and `LEGION_E2E_FORCE_START_NATS_RESTART` together.
The restart executable must keep that isolated server's ports and JetStream store.
`force-start-nats.sh` implements that lifecycle for a script-owned server.
The test pauses the actual durable consumer rather than acknowledging and discarding events.
It covers each daemon, Dispatch, broker and bus restart before a decision, after its commit but before publication, and after publication.

## The surfaces it drives

Cookies drive the issue page and API.
Each personal or broker token drives the API, `dispatch force-start` and `legion issue force-start`, with or without the scope.
The `broker-reader` case asks the real broker to narrow a registered role's trade to `read`.
Its API identity must show `read` without `force-start`, and the API and both commands must refuse writes with `READ_ONLY_TOKEN`.
The shared and direct pod credentials remain unscoped, with no read-only variant.
The page driver tests both issue-page implementations and the outline page's Conversation route.
Every page order requires its own signed-in cookie identity and reads the actual `/auth/whoami` permission answer.
No cookie stands in for a token, and no page request receives a bearer or DPoP credential.
Granted cookies show the control, while ungranted cookies hide it.
The revoked-grant rows first show the control, delete that person's stored grant, then refresh the page and require the control to disappear.
The older-server rows remove only `force_start` from a real granted `/auth/whoami` response and require the control to stay hidden.
This is the driver's only response change, and every operation request remains real.
The failed-read rows first show the control, then abort permission reads after a stale-query focus refetch.
The control must disappear while the signed-in shell retains the earlier cached answer.
Each token credential instead proves `/auth/whoami` refusal without cookies and its own `/api/v1/whoami` scopes.
The driver uses no browser-suite reset fixture.
The signal source is the race-safe test-owned `forceStackSignals.read`, installed through the admission reader, not a production signal collector.
The pages, the API and both commands are driven by `packages/dispatch/e2e/force-start-driver.ts`, which the Go test runs with `bun` inside the `@legion/dispatch-e2e` workspace, where `@playwright/test`, the broker client and the issue-page helpers resolve.
A driver that fails to start or stops early puts its real error in `go-test.log`, with each token, cookie, sign-in code and private key it holds withheld.

## What it keeps

Upload only `LEGION_E2E_FORCE_START_OUT`.
Browser cases write desktop and phone PNGs, post-action PNGs, HTTP traces and the actual result.
Other files retain command stdout, stderr and exit codes, first prompts, exact grants, owner boot logs, capacity snapshots, daemon and HTTP traces, intake pauses and restart decisions.
Cookies, tokens, private keys and token hashes stay out of those files.
Credentials are minted inside the Job in private temporary directories outside the output directory.
The older-build row, global List and Board controls, and production observation remain separate proofs.
