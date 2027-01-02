# issue-create-scope.sh

This proof checks the `issue-create` permission at both issue creation routes, `POST /api/v1/issues` and `POST /api/v2/issues`.
Each request is followed by a complete read of both public projects' issue lists.
A refusal must answer `403 ISSUE_CREATE_SCOPE_REQUIRED`, name `issue-create`, and leave both lists unchanged.
A success must answer `201`, add only the requested issue to its project, and attribute the create to the session that made it.

## Which fixture runs each check

The [production kind launcher](issue-create-production-kind.md) runs the real Legion daemon, Kubernetes API, broker, listener and Dispatch.
Both projects start their own listener processes from the same listener binary.
Project A's architect and implementer launch in the same issue pod; the two controllers launch in their own pods, under their respective project's worker account.
The two repository caches request 250 millicores each so the pods can run together on the hosted runner's single node.
The real broker registers and trades the launched sessions' pod credentials.
For each role, the proof checks that `whoami` returns the session recorded by the daemon.
`BROKER_EXCHANGE_ISSUE_CREATE_PODS` names only each project's controller pod for that project's account.
This fixture drives creates (1)–(6), then both launches of (9).
The operator stops A's controller, and the controller keeper launches it again in its recorded session.
Project B's daemon runs with the controller session age limit (`controller_session_max_age_hours`) set to one second.
When the operator stops B's controller, the keeper's age rule launches it in a new session, and B's controller then creates in B.
The first relaunch must keep the session; the second must have a different one.
For writes from the pods, a client using the same broker library as `dispatch` sends the exact `POST /api/v2/issues` request, rather than letting the CLI select the API version.
Each create event for these sessions must record a proven actor.

The [receiver launcher](issue-create-receiver.md) drives (7), (8) and (10) in `--scope` mode on real Dispatch and broker processes backed by the hosted runner's loopback PostgreSQL service.
For (7) the person signs in through the fixture's OpenID Connect provider and the real `dispatch login --device` flow.
For (8) the browser session mints the agent token through Dispatch's agent-token route and the token must hold `issue-create` without `person`.
For (10) the fixture registers a fresh session for a synthetic pod of the controller's service account, but the cluster credential names a different pod.
These cases do not require a daemon launch.

The architect selects an inline sub-workflow through the real `legion` tool with neither scope.
Dispatch must create one child view of the declaring plan task, retaining its original work reference.
The owning task must keep the execution binding and the view must get no independent admission or run.
The kind launcher also boots a fresh Dispatch with the setting off and repeats (1).

## Controls

A control changes only the process it mutates, in a private source copy.
The receiver compiles one driver, runs controls (a)–(e), then runs its candidate with the same driver before the kind launcher starts.
The candidate repeats the assertions used by the controls on the unmodified receiver fixture.
The controls require actual request and list evidence, not just a nonzero test exit.
The single-route controls also require the unaffected route to keep refusing.
Control (f) runs before the clean kind arms and reuses the child-view patch from the composed workflow proof.
It must fail `inline-view-created` with a scope refusal from the binding route and no new issue.
On a tree without the sub-workflow binding route (no `scripts/e2e/controls/composed-workflows/apply-caller-create-scope.patch`), the job runs every other part and control (a)–(e), and prints `SCOPE inline-view NOT RUN` in place of the child-view assertion and control (f).
Such a run shows those parts and never records `v-issue-create-scope`: the check is recorded only from a run of a tree that has the binding route, where the child-view assertion and control (f) ran.

| Control | Mutation | Required behavioral result |
| --- | --- | --- |
| (a) | `no-refusal` | `scope-create-1-v1` and `scope-create-1-v2` fail with a `201` that writes the architect's issue |
| (b) | `skip-v1`, then `v1-only` | The same assertion fails on just the bypassed route |
| (c) | `other-project` | `scope-create-5-v1` and `scope-create-5-v2` fail with a new issue in B |
| (d) | `pod-name` | `scope-create-1-v1` and `scope-create-1-v2` fail; the architect fixture receives `issue-create` and creates in A |
| (e) | `fixed-session` | `scope-create-9-fresh-v1` and `scope-create-9-fresh-v2` fail with `403 ISSUE_CREATE_SCOPE_REQUIRED`, but (4) still succeeds |
| (f) | `apply-caller-create-scope` | `inline-view-created` fails when Dispatch refuses to create the view |

Of these patches only `fixed-session` and `pod-name` have a [build-graph check](control-patches.md), which applies and compiles the patch independently of the live proof.

## What stands in for production

The kind fixture substitutes a scripted model and a GitHub API fixture; neither supplies a Dispatch response or an agent credential.
The daemons run off-cluster with exchange tokens bound to pods of their own service accounts.
The driver uses scratch Dispatch's trusted identity header to seed issues and read back state, not for any role or controller create.
The receiver substitutes a local OpenID Connect provider and Kubernetes issuer, and drives the registration HTTP requests itself.
Keeping the first six mutation builds in the receiver avoids rebuilding a kind environment for each one, while the normal-launch assertions still run on real pods.
The child-view control stays in kind because it needs the actual plan selection and its daemon-to-Dispatch write.

## Run it

```sh
bash scripts/e2e/issue-create-scope.sh
```

Run from a Linux host with the prerequisites in the [kind proof](issue-create-production-kind.md), including a worker image built from the commit under test.
The evidence directory, `ISSUE_CREATE_SCOPE_EVIDENCE_DIR`, keeps the receiver controls and candidate under `receiver/` and the kind proof's trace under `kind/`.
It must not contain credentials or private keys.
