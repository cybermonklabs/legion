# The steps of a wake's routing

Read this when `skill://legion-architect/references/wake-routing.md` sends you here.
Its entries name the wake each section here answers.

## A lost session

On `session-lost` or `session-forgotten`, check the fresh agent's account of the work against the record, then send it with `envoy_publish` each decision it can no longer read.
Your own lost session: read your record and your tree's issues first.

## A full issue volume

On `volume-near-full`, sort the bytes by where they are:

- Mostly cold bytes in `scratch/tmp` or a workspace: ask the pod's roles on their topics to delete by exact path what they made and no longer need.

- Bytes warm across the clone, workspaces and caches: open a finding ask with the sizes, since `issue_volume` is the operator's.

- Carry a trimmer that switched itself off as `skill://legion-worker/references/findings.md` says.

## A pod no reader can read

On `workspace-no-reader`, the daemon keeps a pod of the issue.
What the notice says, what ends the hold, what the records hold and how a confirmation works are in `skill://legion-controller/references/workspace-notices.md#workspace-no-reader`: read it first.

1. Find each pod by its name and its UID.
   The notice names the UID, and a claim of the issue in `read_record` gives both (`locator.sandbox.name`, `locator.sandbox.podUid`).

2. Where the notice says that no role shim of the pod was asked, or names work that an earlier read found, ask no person.
   Where no role of the issue other than the reviewer runs in the pod, ask the controller to resume one, other than the reviewer, as "An agent of your tree that needs an action" in `skill://legion-architect/references/operations.md` says.
   Where the notice names work, tell a role of the issue in the pod to push it to `legion/<KEY>`.

3. Where the notice says that the role shims of the pod cannot read the workspace, and names no work, open one `dispatch ask` on your root, its question's first line `Pod release of <KEY>`.
   Name each pod by its name and UID, and quote the read that failed from the notice's `reason`.
   Say that a deletion of the pod's disk can lose work that nobody can trace.
   Say how to keep that work first: “Carrying unpushed work out of an issue's pod” in cybermonklabs/legion's `docs/kubernetes.md`.
   Give the options `Done`, the person's confirmation that the workspace of each pod named may go, together with the work a role of the issue writes in that pod after the answer, until the daemon releases the pod, and `Can't`, which keeps the pods.
   A child's own architect opens no ask: it sends the question to the architect above it with `envoy_publish`, as `skill://legion-architect` says.

4. On the person's `Done`, tell the controller with a Dispatch comment on the issue that mentions its role, so that it reads the answer and records it with the daemon.
   `<project>` is the word after `legion-` in your role token.

   ```bash
   dispatch comment --issue '<KEY>' --mention 'role:legion-<project>-controller' --body-file - <<'EOF'
   Pod release answered
   dispatch://<ROOT>/ask/<id>
   <each pod's UID, one a line>
   EOF
   ```

   On `Can't`, or on an answer that asks to keep the pod or to carry its work out first, tell nobody: the pods stay.

5. Never confirm the release, and never delete the pod or its Sandbox yourself.
   Ask the person nothing more for the same pod: the controller decides whether to confirm, to confirm again or to ask again.

6. On a notice for a different pod UID, repeat these steps.

## An owner-step

An `owner-step` goes to the issue's own architect alone.
It comes again while that architect is silent past the bound, at its pod's backstop, and when its claim runs in a session that did not have it.

## A failing owner

On a `worker-died` whose `reason` says a child's own architect failed at its acceptance, which only it is told, the daemon starts it again at each failure, or a start of it is queued.
Stop nothing at that failure.
Stop it only when it fails at each start for a cause that stays: `stop_task` its task, or, where that answers `PLAN_NOT_TAKEN`, ask a person whether to park the child, as `reason` says.
