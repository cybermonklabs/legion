# The steps of a wake's routing

Read this when `skill://legion-architect/references/wake-routing.md` sends you here; its table names the wake each section here answers.

## A lost session

On `session-lost` or `session-forgotten`, check the fresh agent's account of the work against the record, then send it with `envoy_publish` each decision it can no longer read.
Your own lost session: read your record and your tree's issues first.

## A full issue volume

On `volume-near-full`, sort the bytes by where they are:

- Mostly cold bytes in `scratch/tmp` or a workspace: ask the pod's roles on their topics to delete by exact path what they made and no longer need.

- Bytes warm across the clone, workspaces and caches: open a finding ask with the sizes, since `issue_volume` is the operator's.

- Carry a trimmer that switched itself off as `skill://legion-worker/references/findings.md` says.

## A pod no reader can read

On `workspace-no-reader`, the daemon keeps a pod of the issue that no reader could read, and does not read it again on a timer.
The project's controller gets the same notice.
What the notice and the pod's hold show, and what the controller does, are in `skill://legion-controller/references/workspace-notices.md#workspace-no-reader`: read it first.

1. Find each pod by its name and its UID.
   The notice names the UID, and a claim of the issue in `read_record` gives both (`locator.sandbox.name`, `locator.sandbox.podUid`).

2. Where no role shim of the pod was asked to read it, ask no person.
   Ask the controller to resume one role of the issue in that pod, not the reviewer, as "An agent of your tree that needs an action" in `skill://legion-architect/references/operations.md` says, because no shim was asked.
   The controller asks the person only where the read through that role also finds no reader.

3. Where a role's shim refused the read, open one `dispatch ask` on your root, its question's first line `Pod release of <KEY>`.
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

   On `Can't`, tell nobody: the pods stay.

5. Never confirm the release and never delete the pod yourself.
   Only a person's `Done` lets the pod go.
   An answer that asks to keep the pod, or to carry its work out first, lets nothing go.
   The controller decides when to confirm, and whether to confirm again or to ask again, so ask the person nothing more for the same pod.

6. A new pod UID of the issue comes with a new notice, and takes these steps again.

## An owner-step

An `owner-step` goes to the issue's own architect alone.
It comes again while that architect is silent past the bound, at its pod's backstop, and when its claim runs in a session that did not have it.

## A failing owner

On a `worker-died` whose `reason` says a child's own architect failed at its acceptance, which only it is told, the daemon starts it again at each failure, or a start of it is queued.
Stop nothing at that failure.
Stop it only when it fails at each start for a cause that stays: `stop_task` its task, or, where that answers `PLAN_NOT_TAKEN`, ask a person whether to park the child, as `reason` says.
