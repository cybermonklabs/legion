# issue-create-receiver.sh

`bazel test //packages/envoy/cmd/dispatchd:issue_create_receiver_test` runs the receiver against the pinned pre-migration producer, the current Dispatch server and broker, and PostgreSQL on loopback.
The shell command below also builds and runs the source mutations.

This proof runs the real Dispatch server, the real broker and the repository's `dispatch` command.
The external identity providers are local fixtures, and so are the Kubernetes issuer and the daemon's registration of each pod's session ([the controller pod and the issue pod](#the-controller-pod-and-the-issue-pod)).
No trusted identity header, stub introspection answer, shared agent credential or hand-written token row supplies a probe's authority.

## Run on a build runner

Do not run this proof in an issue pod.
Use Linux with Go from `packages/envoy/go.mod`, the repository's Bun version, Git, tar, patch, Python 3, libpq and a loopback PostgreSQL server with pgvector.
The database login must create and drop databases.
The shell entry point checks the loopback host before starting a process.
`TMPDIR` may be omitted on a hosted runner, where `RUNNER_TEMP` supplies its scratch directory.

```sh
cd /path/to/checkout
export TMPDIR=/path/to/private/scratch
export LEGION_TEST_PG_DSN='postgres://<user>:<password>@127.0.0.1:<port>/<database>?sslmode=disable'
export ISSUE_CREATE_EVIDENCE_DIR=/path/to/results/issue-create-receiver
bash scripts/e2e/issue-create-receiver.sh
```

The script builds the pre-migration producer, the receiver, the broker and one Go driver.
It reuses that driver and producer for the baseline and all seven controls, and each control replaces only the binary its patch changes: the broker for `pod-name`, the receiver for the others.
The hosted runner's 120-minute outer limit accommodates compilation and all eight cases, each independently bounded by `-test.timeout 12m`.
Go uses `GOCACHE` and `GOMODCACHE` when supplied, otherwise caches below `TMPDIR`.
Missing `node_modules` runs `bun install --frozen-lockfile --ignore-scripts`.
No container, deployed service or outside credential is needed.

`BASE_COMMIT` selects the compatible producer; the script's default is the commit before this receiver's migration.
The script builds the producer from that commit's `./cmd/dispatchd`, or from the server's directory before the move where the commit predates the move to `cmd/dispatchd`.
That binary must support the real consent and personal-token APIs but must not carry migration `20261211035406`.
The driver reads the actual migration table before and after the upgrade and refuses a producer that already applied it.
`BASE_BIN`, `DISPATCH_BIN` and `BROKER_BIN` can supply existing executables instead of building those programs.
The controls still build their own Dispatch binary, or for `pod-name` their own broker binary, from this checkout's sources.

For prebuilt binaries, the build commands are:

```sh
cd /path/to/checkout
# The producer tree is an archive of BASE_COMMIT, not a checkout changed by the proof.
pkg=./cmd/dispatchd
[ -d /path/to/producer/packages/envoy/cmd/dispatchd ] || pkg=./cmd/dispatch
go -C /path/to/producer/packages/envoy build -buildvcs=false -tags testhooks -o /path/to/bin/dispatch-base "$pkg"
go -C packages/envoy build -buildvcs=false -tags testhooks -o /path/to/bin/dispatch-head ./cmd/dispatchd
go -C packages/envoy build -buildvcs=false -o /path/to/bin/broker ./cmd/cipherd
BASE_BIN=/path/to/bin/dispatch-base DISPATCH_BIN=/path/to/bin/dispatch-head BROKER_BIN=/path/to/bin/broker \
  bash scripts/e2e/issue-create-receiver.sh
```

`--baseline-only` runs the matrix without source controls and explicitly does not report the whole approved check.

`--scope` runs the receiver part of the [issue-create scope proof](issue-create-scope.md).
It builds one Go driver, runs the source controls, then uses that driver to repeat their assertions on the unmodified receiver and to run the person, agent-token and unnamed-pod cases.
It uses the loopback PostgreSQL service and does not start kind or build a pre-migration producer.

## Credentials and operations

`TestIssueCreateReceiverLive` uses `storetest.Empty` and `startDispatchProcessWith`, the same socket-holding process helper the two-build suite uses.
An older real server migrates the empty database first.
The fixture signs a browser in through `/auth/start`, a local OIDC provider and `/auth/callback`.
The actual `dispatch login --device --scope person,p0` command then obtains a separate credential through the broker's real device grant and Dispatch's real consent lookup and approval routes.
Broker introspection must report exactly `person` and `p0`, without `approve` or `issue-create`.
All person create probes use this consented credential, never the browser's complete model scope set.
Safe `whoami` reads record the browser, consented CLI, p0-only personal token, issue-pod and controller identities and scope sets.
They must identify the same person, and the consented CLI credential must hold exactly `person` and `p0`.

The same person's real OIDC browser session mints the personal tokens through `POST /api/v1/me/agent-tokens` on the older server.
This is intentional: that API requires `person` and `approve`, whereas a consented CLI sign-in cannot hold `approve`.
The API creates all five old writing-token scope sets: empty, `person`, `person` plus `approve`, `p0` alone, and all three old scopes.
The p0-only token is the personal-token create probe.
No setup statement inserts or updates `agent_tokens`.

## The controller pod and the issue pod

One project's controller pod and its issue pods run as one Kubernetes service account, and only the controller may create issues.
The broker's `BROKER_EXCHANGE_ACCOUNTS` lists that account once, for project `RCVR` and the person, with no fixed session.
`BROKER_EXCHANGE_ISSUE_CREATE_PODS` names the controller's pod, `legion-rcvr-controller`, for that account.
That is the name the daemon gives project `rcvr`'s controller pod (`SandboxName(claim.ControllerToken("rcvr"))` in `packages/daemon/internal/runtime/sandbox`); the issue pod is `legion-rcvr-rcvr-1`, the name the daemon gives the pod of issue `RCVR-1`.

A local issuer signs each pod's tokens, one for the registration audience and one for the exchange audience, with the claims the Kubernetes API server signs into a token bound to a pod (`Claims` in Kubernetes' `pkg/serviceaccount/claims.go`): `iss`, `sub`, `aud`, `iat`, `nbf`, `exp`, `jti`, and under `kubernetes.io` the namespace, and the service account, the pod and its node, each by name and uid.
The broker reads the pod's name and uid from `kubernetes.io` → `pod`, where the API server writes them.
The proof needs no cluster: for an account `BROKER_EXCHANGE_ACCOUNTS` lists, the broker decides from the token's signed claims and the pod's registration alone and reads nothing from the cluster, so the proof runs on a hosted runner with no container.

No daemon runs, because the daemon launches pods only through a cluster's API and this proof has no cluster; [`issue-create-production-kind.sh`](issue-create-production-kind.md) runs the real daemon on a kind cluster.
The client registers each pod's session as the daemon's registrar does, at `POST /v1/oauth/exchange/pod-sessions` under the registrar's own token, with the body the daemon sends (`podSessionBody` in `packages/daemon/internal/cipher/client.go`): the pod's registration token, the session name, the thumbprint of the role's own key and the launch generation.
The daemon never registers a session without a thumbprint, and the broker grants `issue-create` only on a registration bound to the key the trade proves.
Each pod's role then exchanges its exchange-audience token through the production client, proved with its own key, and the real `dispatch` command trades the same way.
The supplied role or session label alone gives no authority.

Broker introspection must report exactly `issue-create` for the controller and no OAuth scope for the issue pod.
Both `whoami` reads must name project `RCVR`, with those same scope sets.
The controller's credential creates in `RCVR` under every setting.
With enforcement on, the issue pod is refused in `RCVR`.
With enforcement on, the controller is also refused in `RCVO`, a second public project, with 403 `ISSUE_CREATE_SCOPE_REQUIRED` and a reason that names another project.
With enforcement unset or off, the controller's credential creates in `RCVO` too: its token may write in another public project, and only enforcement holds its creates to its own.
A broker that does not read `BROKER_EXCHANGE_ISSUE_CREATE_PODS` grants the controller no scope, so the controller's assertions fail against it; `BROKER_BIN` runs the proof against such a broker.

## The matrix

The receiver and broker are both restarted for unset, `off`, `on` and `yes`.
Every started receiver handles each credential over direct HTTP v1, direct HTTP v2 and an actual spawned `dispatch issue --external` command.
Each path has a root and a child operation in `RCVR`, and the controller has one root operation in `RCVO` on each path, for 81 matrix creates.
Every operation is followed by an issue-list read, including unexpected successes in a mutation run.
The recorder reports the actual CLI HTTP response without changing its credential or DPoP proof.
The direct HTTP calls target the backend socket, with DPoP proofs for the configured canonical origin, as Dispatch's production verifier permits.
Refusals must be 403 `ISSUE_CREATE_SCOPE_REQUIRED`, name `issue-create`, and leave the issue list and durable issue, parent-link, graph-node, graph-tuple, external-link and event counts unchanged.
Successes must be 201 and add exactly one issue with the requested parent.
The invalid `yes` boot must exit nonzero within 15 seconds, name `DISPATCH_ISSUE_CREATE_SCOPE` and never log that it is serving.

Before the upgrade and after it, the driver reads every `agent_tokens` row's id, name and scopes, with no filter.
The two complete arrays must match.
Neither probe setup nor baseline execution grants `issue-create` to a personal token.

## Controls

Each patch under `scripts/e2e/testdata/issue-create-receiver-*.patch` changes one production decision in a private source copy.
The script restores that copy before applying the next patch.
The `backfill` patch also sets the pin of migration `20261211035406` in each baseline that covers it to the SHA-256 of the file it makes, since the store refuses a covered file whose text its pin does not name.
A control must fail the actual real-process test at its named assertion and retain the unrelated public-project read.
A build failure, missing assertion, skip or harness error does not count.
Only `backfill`, `pod-name` and `unknown-off` have a build-graph test: a pull request that changes one of their patches, this driver or the code a patch applies to applies and builds that patch, with no run ([control patches](control-patches.md)).
Only the drivers apply the other patches, when they run.

| Patch | Required failed assertion |
| --- | --- |
| `v1-only` | `ASSERT on-p0-only-v2-root FAIL` |
| `owner` | `ASSERT on-p0-only-v1-root FAIL` |
| `unknown-off` | `ASSERT yes-refuses-before-serving: startup did not terminate within 15s` |
| `no-person` | `ASSERT on-person-v1-root FAIL` |
| `backfill` | `ASSERT migration-preserves-every-token-scope: before and after differ` |
| `other-project` | `ASSERT on-controller-other-project-v1-root FAIL`, and its record with status 201 |
| `pod-name` | `ASSERT on-issue-pod-v1-root FAIL`, and `ASSERT issue-pod-real-credential-scopes ok=false` with the scopes `["issue-create"]` |

`other-project` removes the refusal of an `issue-create` credential that names another project than the create's, so the controller's create in `RCVO` succeeds.
`pod-name` is a broker control: the broker grants `issue-create` to every pod of an account `BROKER_EXCHANGE_ISSUE_CREATE_PODS` lists, whatever the pod's name, so the issue pod holds the scope and creates.
The second part of those two rows is the control's cause: it keeps a create that fails for another reason from counting.

The v1-only patch moves the ordinary create refusal into the v1 handler and leaves the outage check in the common handler.
The actual CLI posts external creates to v1, so this mutation still refuses them; v2 exposes the missing common refusal.
The evidence retains the actual CLI refusals rather than manufacturing a second bypass.
The actual command chain is `packages/envoy-client/bin/dispatch.ts` → `runDispatchCli` in `src/dispatch-cli.ts` → `executeDispatchTool` in `src/dispatch-execute.ts` → the issue command handler in `src/dispatch-commands/issues.ts` → `DispatchClient.issue` in `src/dispatch-http.ts` → `POST /api/v1/issues`.
`--external` adds the body's `external` member; it selects no different HTTP route.

## Evidence and cleanup

`ISSUE_CREATE_EVIDENCE_DIR` contains the baseline and control logs, complete before/after scope reads and credential-checked process output for every boot.
Each create's record includes its status, error code, whether the refusal names the scope, durable counts and the issue list after that operation.
The script prints the exact failed assertion for each control.
It records no credential, cookie, private key, token-mint body or secret-bearing configuration.

Private scratch is separate from the artifact directory, mode 0700, with secret files mode 0600.
The Go driver sends configuration on stdin, and the CLI reads its own private login and token files.
Raw child diagnostics are withheld on failure too.
Before exporting process logs, the driver checks token/key shapes and the actual private credential inventory.
A failed credential-safety check withholds that output and fails the run.
The shell removes its exact private scratch directory on success or failure, after process cleanup.
A force-killed runner still needs its normal scratch-volume teardown.

No runtime pass or mutation result follows from adding this driver.
A result requires the baseline and all seven behavioral controls to run on the receiver head.
