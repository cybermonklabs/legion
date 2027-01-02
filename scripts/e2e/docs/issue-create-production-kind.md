# issue-create-production-kind.sh

This proof checks that, with `DISPATCH_ISSUE_CREATE_SCOPE` on, a project's architect is refused an issue create that the project's controller makes.
Each session makes its call with the credential the real secrets broker gives it in its own pod.

It starts a whole daemon of this checkout on its Kubernetes runtime under `controller: daemon`, in a private kind cluster with Agent Sandbox and gVisor.
The daemon launches the project's controller in its pod, `legion-icprobe-controller`, and one issue's architect and implementer in the issue's pod.
Both pods run as the project's one worker account, as a deployment runs them.
The secrets broker is the real one, `packages/envoy`'s `cmd/cipherd` built from the checkout, which [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s `kind_broker_start_cipherd` runs in the cluster.
It verifies every token against the cluster's own issuer.
Its `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names the controller's pod for that account.
Dispatch is a scratch server that reads every broker token back at that broker, with `DISPATCH_ISSUE_CREATE_SCOPE=on`.
The project, `ICPROBE`, has proven sessions off and the design gate on the spec.

The credential path is the real one at each step.
The daemon logs in with its own ServiceAccount token and enrols each pod's key.
It registers each role's session for its pod with the thumbprint of the role's key.
Each role trades its pod's projected exchange token for its own Dispatch token.
Dispatch introspects each token at the broker.
The daemon trades for its own Dispatch token too, with a token of its account bound to the pod `legion-daemon-identity`, since it runs off the cluster.

Each session runs the real `dispatch` command with its own bash tool, in its own pod.
A model stand-in of the driver tells each session which command to run:

- the architect runs `dispatch api --path /api/v1/whoami`, `dispatch issue --project ICPROBE --title 'issue-create probe' --force` and `dispatch issues --project ICPROBE --all`;

- once the architect is done, the controller runs `dispatch api --path /api/v1/whoami` and `dispatch issue --project ICPROBE --title 'controller create probe' --force`.

Each create passes `--force`, which skips only the command's check for a possible duplicate, so Dispatch's answer to the create itself, not a `409 POSSIBLE_DUPLICATE`, is what each session reads.
The stand-in drives a session's calls on any turn of that session, and the controller's only once the architect is done.
The driver requests each session's turn with a kept message to its role topic, which the listener holds for that role's first holder: the architect's at the start, the controller's once the architect is done.
A turn of the controller's before then, such as the one the daemon's start message gives it, ends with no call, and a wake of the daemon's between the architect's end and the driver's message can run the controller's calls first.
The stand-in knows the controller's requests by that start message, since the controller's system prompt names no role topic of its own.
A launch that the daemon fails ends the run with its cause.

The daemon and every pod reach Dispatch through a front that records the status, code and challenge of each answer.

The check, `v-issue-create-production`, has six parts, each printed as `ISSUE-CREATE <arm> <part> PASS|FAIL: <what it read>`:

- `architect-create-refused`: Dispatch answers the architect's create `403 ISSUE_CREATE_SCOPE_REQUIRED` and its challenge or message names the `issue-create` scope, the command prints that code and scope and exits with a status above 0, and Dispatch holds no issue titled `issue-create probe`;

- `architect-list-holds-no-probe`: the architect's `dispatch issues` lists no such issue, and neither does Dispatch's own list;

- `controller-issue-created`: the controller's create exits 0, Dispatch answers it with a 2xx, and Dispatch holds the issue;

- `controller-issue-actor`: the actor of that issue's `issue.created` event is the session the daemon's controller claim records, and Dispatch records that actor as proven, since the session's own broker token proves it;

- `architect-whoami` and `controller-whoami`: each `whoami` answer must name the daemon's recorded session and project `ICPROBE`, the architect's with no scope and the controller's with `issue-create` alone.

Each arm also reads the architect's and the controller's pods by the locators their claims record, while both run: two pods of the arm's namespace, each running as `legion-worker`, the controller's named `legion-icprobe-controller`.

## The two arms

The negative control runs first, in the namespace `legion-control`.
Its Dispatch is built from `54ed7d627a989ab343bead5a5b2dc527861b2267` with one patch, [`controls/issue-create/pre-scope-issue-list-continuation.patch`](../controls/issue-create/pre-scope-issue-list-continuation.patch).
That commit is the parent of the commit that added `DISPATCH_ISSUE_CREATE_SCOPE` to the server's directory before its move to `cmd/dispatchd` (`git log -S DISPATCH_ISSUE_CREATE_SCOPE -- packages/envoy/cmd`).
It is the last build before the setting, and it serves the broker-token reads and the proof origins that this daemon calls.
The daemon reads its issue lists from `GET /api/v2/issues` with `continuation=true`, a query key that this route does not declare at that commit: unpatched, it answers `400 QUERY_KEY_UNKNOWN`, and the daemon stops at boot.
The patch only declares that key: the route still answers one offset page, and the daemon takes a page with no next link whose `total` equals its rows as the whole list, which the proof's few issues fit in.
The script fails unless the patch applies with no fuzz, the patched tree reads no `DISPATCH_ISSUE_CREATE_SCOPE`, and this checkout's does; it builds and reads the server's directory before the move where the control predates that move.
There the check must read `architect-create-refused FAIL` because the architect's create went through: its command exits 0, Dispatch answers the create with a 2xx, Dispatch holds the probe issue, and the architect's own `dispatch issues` lists it, which shows that the list part can see a probe.
A create that Dispatch wrote and then answered with an error does not count.
The control then closes that probe issue with the real `dispatch issue-update --status done` and a reason that names the probe, and reads it back as done.
A control that does not fail for that reason stops the run before the candidate.

The candidate runs next, in the namespace `legion`, on this checkout's Dispatch, and must pass all six parts.
Each arm removes its Sandboxes, pods and volume claims at its end.

## What stands in for production

The model and the GitHub App leases are stand-ins, as in [`first-message-pod-kind.sh`](./first-message-pod-kind.md#first-message-pod-kindsh).
The stand-in model decides which command each session runs and reads what the command printed.
It supplies no credential and no answer of Dispatch's.

The broker's secrets store is its memory store, with no secret.
Its person sign-in is off (`BROKER_SIGNIN=off`), and it asks Dispatch nothing about project access (`BROKER_PROJECT_ACCESS_URL` is unset).
It serves plain http on the pod's loopback, behind [`lib/kind-broker-front.ts`](../lib/kind-broker-front.ts), which serves https under the run's CA, as a load balancer does.
The cluster serves its issuer's discovery document and keys to a caller with no credential, as a managed cluster's public issuer does.

The daemon runs off the cluster, in the driver's container, with an exchange identity bound to the placeholder pod `legion-daemon-identity` of its account, where a deployment's daemon runs as a pod of its own.
The issue's record, its plan and its architect's and implementer's claims are written straight into the daemon's store before it boots; the workflow does not make them.

Both arms' Dispatch are test builds (`-tags testhooks`), and Dispatch takes the test's own trusted identity header for the person's reads and writes; the person the broker's entries act for signs in that way.
The control closes its probe issue with the real `dispatch` command on scratch Dispatch's shared agent token, as a session of the proof's own.

## Running it

Run from an amd64 Linux checkout with Docker, Go, Git, kubectl, curl, jq, bun, openssl, zstd, a tar with `--zstd`, and the head worker image available by digest, after `bun install --frozen-lockfile` at the checkout's root.
The script refuses to start without `node_modules`, since the live rig packs the panes' plugins from the checkout only after the cluster is up and the image is loaded.
It also refuses a host `kubectl` that does not run in a container, such as a version manager's shim, since it mounts that file into its driver's container:

```sh
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/issue-create-production-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.

The run creates its own kind cluster and PostgreSQL container and removes both at exit.
The exit deletes the cluster, removes the driver's container and the PostgreSQL container with [`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_remove_container`, which runs `docker rm -f -v` by the exact name and then must find no container of that name in a listing, and last gives the work directory back with a `chown` container and removes it.
Each step runs, also when an earlier one failed or passed its deadline, and a step that fails is named.
A step that fails makes a run that had passed exit 1, and a run that had failed, or that a signal ended, keeps its exit status.
Set `ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR` to choose the evidence directory.
It holds `proof.log`, the broker's log, and for each arm its daemon's log, `dispatch-requests.jsonl` (the front's record), `model-requests.jsonl` (what the stand-in answered, with no request body) and `probes.json` (what each command printed and how each part read).
The script's last checks read `proof.log` for the control's `architect-create-refused FAIL` and its closed probe issue, for each of the candidate's six parts and `CHECK v-issue-create-production candidate: PASS`, and fail a run in which the broker wrote no registration of a pod's session.
