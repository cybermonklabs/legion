# issue-create-scope.sh

This proof checks the `issue-create` permission at both issue creation routes, `POST /api/v1/issues` and `POST /api/v2/issues`.
Each request is followed by a complete read of both public projects' issue lists.
A refusal must answer `403 ISSUE_CREATE_SCOPE_REQUIRED`, name `issue-create`, and leave both lists unchanged.
A success must answer `201`, add only the requested issue to its project, and attribute the create to the session that made it.

## Which fixture runs each check

The [receiver launcher](issue-create-receiver.md) drives (7), (8) and (10) in `--scope` mode on real Dispatch and broker processes backed by the hosted runner's loopback PostgreSQL service.
For (7) the person signs in through the fixture's OpenID Connect provider and the real `dispatch login --device` flow.
For (8) the browser session mints the agent token through Dispatch's agent-token route and the token must hold `issue-create` without `person`.
For (10) the fixture registers a fresh session for a synthetic pod of the controller's service account, but the cluster credential names a different pod.
These cases do not require a daemon launch.

## Controls

A control changes only the process it mutates, in a private source copy.
The receiver compiles one driver, runs controls (a)–(e), then runs its candidate with the same driver.
The candidate repeats the assertions used by the controls on the unmodified receiver fixture.
The controls require actual request and list evidence, not just a nonzero test exit.
The single-route controls also require the unaffected route to keep refusing.

| Control | Mutation | Required behavioral result |
| --- | --- | --- |
| (a) | `no-refusal` | `scope-create-1-v1` and `scope-create-1-v2` fail with a `201` that writes the architect's issue |
| (b) | `skip-v1`, then `v1-only` | The same assertion fails on just the bypassed route |
| (c) | `other-project` | `scope-create-5-v1` and `scope-create-5-v2` fail with a new issue in B |
| (d) | `pod-name` | `scope-create-1-v1` and `scope-create-1-v2` fail; the architect fixture receives `issue-create` and creates in A |
| (e) | `fixed-session` | `scope-create-9-fresh-v1` and `scope-create-9-fresh-v2` fail with `403 ISSUE_CREATE_SCOPE_REQUIRED`, but (4) still succeeds |

Of these patches only `fixed-session` and `pod-name` have a [build-graph check](control-patches.md), which applies and compiles the patch independently of the live proof.

## What stands in for production

The receiver substitutes a local OpenID Connect provider and Kubernetes issuer, and drives the registration HTTP requests itself.

## Run it

```sh
bash scripts/e2e/issue-create-scope.sh
```

Run from a Linux host with the prerequisites in the [receiver proof](issue-create-receiver.md).
The evidence directory, `ISSUE_CREATE_SCOPE_EVIDENCE_DIR`, keeps the receiver controls and candidate under `receiver/`.
It must not contain credentials or private keys.
