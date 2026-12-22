# backlog-freeze-kind.sh

```sh
bash scripts/e2e/backlog-freeze-kind.sh                       # control, positive, then the merge fault -> "backlog freeze kind e2e (control positive queue-fault-merge): PASS in <n>s", exit 0
bash scripts/e2e/backlog-freeze-kind.sh --positive            # the positive alone
bash scripts/e2e/backlog-freeze-kind.sh --control             # the control alone
bash scripts/e2e/backlog-freeze-kind.sh --candidate <rev>     # the candidate daemon of another commit
bash scripts/e2e/backlog-freeze-kind.sh --queue-fault merge   # the merge fault alone: the queue stand-in merges the pull request after the move, and the run must be INCONCLUSIVE
bash scripts/e2e/backlog-freeze-kind.sh --queue-fault head    # the head fault alone: the queue stand-in moves the pull request to another head after the move, and the same
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=backlog-freeze-kind
```

The live proof of the backlog freeze, the check `v-backlog-freeze` of INFRA-3570's Verification.
A person moves an issue to backlog through the real `dispatch` CLI while two agents of the issue write.
30 seconds after the move, no line with a time more than 10 seconds after the move is in either writer's file.
The issue's sessions have ended, the store holds no save of its work, and the task's pull request is still in the merge queue at its place.
The issue's admission slot is read as evidence; Verification v115 judges no slot, since admission is outside INFRA-3570.

The driver is `TestBacklogFreezeInIssuePod` in `packages/daemon/internal/daemon/backlog_freeze_kind_live_test.go` (`-tags e2e`).
Its scripted model stand-in, `freezeModel`, is in `backlog_freeze_model_live_test.go`, and its merge-queue seam and GraphQL stand-in, `freezeQueue` and `freezeQueueStandin`, are in `backlog_freeze_queue_live_test.go`, both beside it with the same tag.
Its judge, `judgeBacklogFreeze`, is in `backlog_freeze_judge_test.go` beside it, with no build tag, so the package's ordinary `go test` holds the judge to its rows (`TestTheBacklogFreezeJudgeAnswersEachClauseFromItsReading`).

## The runs

The script makes one private kind cluster with Agent Sandbox and gVisor ([`lib/kind-sandbox.sh`](./lib/kind-sandbox.md#libkind-sandboxsh)) and one PostgreSQL container.
It then runs the driver three times, each time through [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)'s `live_rig_proof` in a container of the candidate's worker image on the kind network, as [`first-message-pod-kind.sh`](./first-message-pod-kind.md) runs its driver.

| run | tree | what it must read |
| :--- | :--- | :--- |
| `control` | the candidate with the freeze taken out by `scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch`: an end of a claim cuts no turn, and the issue's pod is suspended only once no claim runs, so only the end of each session stops its writers | a verdict line that says `background-writer=FAIL` and not `verdict=INCONCLUSIVE`, which is no valid control |
| `positive` | the candidate itself | a verdict line that says `verdict=PASS`; `verdict=INCONCLUSIVE` is no pass |
| `queue-fault-merge` | the candidate itself, with the queue stand-in merging the task's pull request right after the move (`BACKLOG_FREEZE_QUEUE_FAULT=merge`) | a verdict line that says `verdict=INCONCLUSIVE` and `queue-place=INCONCLUSIVE` |

The runs go in that order, and the script passes only where all three end as each must.
It then prints the three verdict lines together.
Before each run the script deletes every Sandbox, pod and volume claim of the `legion` namespace.
`--control`, `--positive` and `--queue-fault merge` or `--queue-fault head` run one alone; the head fault moves the pull request to another head instead.

A run is `INCONCLUSIVE` when the task's pull request merged, left the merge queue or stood at another head by the read 30 seconds after the move.
A merge queue whose minimum is one entry, as staging's sandbox repository's is, merges a lone pull request as soon as its required check passes, so the read then shows nothing of the move.
The `queue-fault-merge` run drives that branch end to end in every dispatch of the row.

The candidate is `--candidate <rev>`, `HEAD` by default.
Each run's tree is that commit's, taken with `git archive`, with this checkout's four driver files (the driver, its two stand-ins and its judge) laid over it, so a candidate from before the driver runs the same check.
A candidate whose test helpers the driver no longer compiles against fails at that run's `driver` check.
The control's tree also takes the control patch with `patch --batch --forward --fuzz=0`, and a candidate the patch does not apply to fails at `trees`.
Each tree gets node_modules of its own (`bun install --frozen-lockfile --ignore-scripts`).
The pods run `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of the candidate>` by digest, or `LEGION_E2E_IMAGE`.
`worker-image.yaml` publishes that tag for a branch's head, so the hosted row is `dispatch_only` and `head_worker_image`.
After a merge, the recorded run is a dispatch at a branch whose head is a `main` commit that holds the merge: that head is the candidate.

## What one run drives

The world is the first-message pod proof's.
It runs the whole daemon over the rig's NATS with production's grants, the Envoy listener of the tree under test, and a real scratch Dispatch that the daemon reads and every role is told.
It also runs PostgreSQL, and the Sandbox runtime launching every role of the issue into one real Legion issue pod under gVisor.

1. The issue is created in scratch Dispatch with the `legion` label and seeded in the daemon's store in `implementing`, holding an admission slot of its own, with the task `p` and its implementer, tester and reviewer steps.
   The task's pull request, #86, is recorded.
   The issue is a single root issue, and the driver fails where Dispatch answers a parent for it.
   A tree with an unstarted ancestor above the issue needs Dispatch's fix #9762 in the base: before it, Dispatch's boot repair moves an unstarted ancestor out of backlog into `in_progress`, so such a run tests that repair and not the freeze.

2. The implementer is seeded mid-launch with a task naming the run's marker and `-IN-TURN`, through the rig's own unfinished launch (`rig.admitLaunching`), so its claim names whatever a launch must name in the tree under test, such as the automatic origin the launch gate holds every launch to.
   Its task is queued as the workflow's start of its step queues one: it names the run's plan task, role and entry, and the run keeps the start totals a start of this daemon keeps (the claim at generation 1, counting from it).
   A run that keeps none reads as a run of a release before launch bounds, on the legacy roles, so the boot's relaunch on the rebuilt roles would end it and start the step again, and the task queued for the old run would be dropped unsent.
   The tester is started by a kept role message naming the marker and `-BACKGROUND`.
   Both are real Oh My Pi with the image's plugins, in the one issue pod.

3. Each agent's model is the driver's stand-in (`freezeModel`), which tells the two apart by the role topic each system prompt names as its own.
   It answers the tester's message with one `bash` call with `async: true`, an Oh My Pi background job.
   That job writes a header line, then the time to the nanosecond (`date -u +%s.%N`), each second, to `backlog-freeze-background.log` in the working copy.
   The stand-in then holds the tester's turn open, so the tester is in a turn at the move.

4. Once that file holds three lines, the queue seam's own control enqueues and dequeues pull request #84 and holds the seam's read to both.
   Then #85 and the task's #86 are put in the merge queue, in that order, and #86's queue state is read: its entry, the head it stands at, and whether it merged.

5. The stand-in then answers the implementer's held task with one foreground `bash` call that writes `backlog-freeze-in-turn.log` the same way.
   The call stays the turn's own command: no result comes back while the loop runs.
   The move comes a few seconds later, before Oh My Pi's own move of a foreground command into the background after a minute (`bash.autoBackground`).

6. The person moves the issue to backlog with the checkout's CLI under bun, `dispatch issue-update --issue <key> --status backlog`.
   The CLI carries a personal token of the person's scope that Dispatch minted for the person `smoke` (`POST /api/v1/me/agent-tokens`).
   It runs as the person's own session, `backlog-freeze-person`, since the real CLI acts for a session on every write and, run by hand, asks for `DISPATCH_HOST` and the id of the person's own session in `DISPATCH_SESSION_ID`.
   Dispatch's issue route records that session as the move's actor, so the event names the session and not the login.
   The move's time is the `created_at` of the `issue.updated` event to `backlog` that Dispatch stored, and an event under any actor but `smoke` or that session, such as the daemon's session, fails the run.

7. Until 30 seconds after the move, the driver polls the issue's slot, then each claim, every 200 ms, and the pod every half second.
   Then it reads each file whole where the pod still holds it (`kubectl exec … cat`), or else the copy its `tail -F` of the file took for the whole run.
   It also reads both claims, the outbox ledger, `idle_release_declines`, #86's queue state again, and every queue write since the read before the move.
   With `--queue-fault`, the queue stand-in merged #86, or moved it to another head, right after the move.
   The outbox ledger is a trigger the driver puts on the run's own `outbox` table before the boot, which records every row the daemon queues, since the outbox deletes each row it has run.

The two agents share one working copy.
Every role of an issue pod is told the issue's working copy (`sandbox.WorkspaceDir`), now that a session has no copy of its own, so the two writers write two files in that one copy.

The tester must still be in its turn at the move for the control to fail where the check says.
In the Sandbox runtime every end of a session, a plain stop too, reaches the role's role-init, which sends SIGTERM to every process of the role.
So the background job of a tester that sat idle at the move would end with its session even without the freeze.

## The judge

Each clause answers `PASS`, `FAIL`, `UNKNOWN` or `INCONCLUSIVE`.
A clause that read nothing is `UNKNOWN`, never a pass.

| clause | PASS | UNKNOWN or INCONCLUSIVE |
| :--- | :--- | :--- |
| `in-turn-writer` | no line of `backlog-freeze-in-turn.log` is more than 10 s after the move | UNKNOWN: the file holds no time line, fewer than three before the move, or a last line before the move older than 3 s; the command was no longer its turn's own call at the move; or the read ended more than 2 s before the pod was first seen ending, with no read of the whole file after it |
| `background-writer` | the same for `backlog-freeze-background.log` | UNKNOWN: the same, but for the turn |
| `sessions-end` | each claim that ran a process at the move runs nothing at the read | UNKNOWN: no claim was read, the read found none, or a claim ran nothing at the move |
| `no-save` | the ledger holds no row of the workspace check's kind (`issue_bundle`) and `idle_release_declines` no record of the issue, from the move to the read | UNKNOWN: the ledger saw no row of the issue before the move, so it is not shown to see the daemon's writes, or the store could not be read |
| `queue-place` | #86, the same pull request, is in the queue at the read at the head and the place it had before the move, and no caller but the proof wrote to the queue after that read | UNKNOWN where #86 was not in the queue before the move, the read before it gave no head, or a read failed; INCONCLUSIVE where by the read #86 merged, left the queue or stands at another head, and the seam saw no write that names who did it |

`queue-place` fails where the seam saw a write to the queue by any caller but the proof, which names who moved the entry, or where #86 is still queued at its head but at another place.
The run is `INCONCLUSIVE` where any clause is, whatever the others read, since its pull request was no longer queued at its head; else `FAIL` where any clause fails, else `UNKNOWN` where any is unknown, else `PASS`.
The driver fails unless the run is `PASS`.
Its line, `BACKLOG-FREEZE-VERDICT run=<run> verdict=<outcome> move=<time> read=<time> in-turn-writer=… background-writer=… sessions-end=… no-save=… queue-place=…`, is in `proof.log` and `backlog-freeze-verdict.txt`.
The script fails a run that wrote no line.

## What stands in

The model is the driver's scripted stand-in: the agents are real Oh My Pi processes in a real issue pod, and their turns are scripted.
GitHub's merge queue is a GraphQL stand-in in front of the first-message proof's GitHub REST stand-in (`freezeQueueStandin`).
It takes `enqueuePullRequest` and `dequeuePullRequest` from any caller and records each.
It answers a pull request's `mergeQueueEntry`, `headRefOid` and `merged`, and never advances on its own, so an entry keeps its place and its head until a write or a `--queue-fault` moves it.
The App leases, the leak check and the session database's credential are the kind proofs' stand-ins.
The secrets broker is [`lib/kind-broker.sh`](./lib/kind-broker.md#libkind-brokersh)'s fake, started once in the cluster as `first-message-pod-kind.sh` starts it: the daemon is on `dispatch_token_broker`, the broker is its `runtime.kubernetes.agent_secrets`, and every pod trusts the run's CA and runs as the account the broker lets trade.
Each run must make the broker write at least one registration of a pod's session, or the script fails the run, since then the run did not go through the broker.
No secret is read.

The queue is the one seam the proof reaches GitHub through (`freezeQueue`).
A run against a test repository with a merge-queue ruleset puts in its place a seam that enqueues with `enqueuePullRequest` as a person and reads `mergeQueueEntry`, `headRefOid` and `merged` through GitHub's own GraphQL.
That seam answers `writesAfter` false, since GitHub keeps no ledger of queue writes it hands out, so the judge reads the entry alone: the same pull request at the same head and place, or INCONCLUSIVE.

## Evidence

`BACKLOG_FREEZE_KIND_EVIDENCE_DIR` (default a fresh directory, kept and printed) holds `control/`, `positive/` and `queue-fault-merge/`, each a `live_rig_proof` evidence directory.
Each holds `transcript.log`, `proof.log`, `daemon.log`, `backlog-freeze-verdict.txt`, `backlog-freeze-verdict.json`, `backlog-freeze-readings.json` (every reading the judge took), `backlog-freeze-agents.json` (what the stand-in saw of each agent), `in-turn-stream.log` and `background-stream.log` (each line the file reads took, with the moment it arrived), `dispatch-events.json`, and every model request under `model/`.
The directory also holds each tree's `bun install` and patch logs, the pods' logs and, on a failure, `cluster-at-failure.txt`.

## Needs

An amd64 Linux host with `docker`, `git`, `tar`, `bun`, `patch`, `kubectl`, `curl`, `jq`, `openssl`, `zstd` and a tar that supports `--zstd`.
On a GitHub-hosted runner the row takes 240 minutes at most: the `head-worker-image` job builds the head's image first, then kind, the two trees and the three runs.
