# backlog-freeze-single.sh

```sh
. "$state/env.sh"                                                     # single-node-env.sh up "$state"
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev>           # the control, then the positive
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> --positive
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> --label bfreeze-single-<UTC stamp>
```

The single-node proof of the backlog freeze, the check `v-backlog-freeze` of INFRA-3570's Verification.
A person moves an issue to backlog through the real `dispatch` CLI while two agents of the issue write.
30 seconds after the move, no line with a time more than 10 seconds after the move is in either writer's file.
The issue's sessions have ended, the store holds no save of its work, its admission slot returned once its sessions ended, and the task's pull request is still in the merge queue at its place.

It is [`backlog-freeze-kind.sh`](./backlog-freeze-kind.md) on one machine, with the daemon's production tmux runtime in place of the Sandbox runtime.
The driver is `TestBacklogFreezeSingleNode` in `packages/daemon/internal/daemon/backlog_freeze_single_live_test.go` (`-tags e2e`).
It reuses the kind driver's scripted model (`freezeModel`), merge queue stand-in (`freezeQueueStandin`), outbox ledger, person's move (`moveFreezeIssueToBacklog`), polls and judge (`judgeBacklogFreeze`, `backlog_freeze_judge_test.go`).

## The runs

Each run is [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)'s `live_rig_proof` over a tree of its own: the candidate's tree, taken with `git archive`, with this checkout's three driver files laid over it.

| run | tree | what it must read |
| :--- | :--- | :--- |
| `control` | the candidate with `scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch` applied (`patch --fuzz=0`) | a verdict line that says `background-writer=FAIL`, and no `verdict=INCONCLUSIVE` |
| `positive` | the candidate itself | a verdict line that says `verdict=PASS` |

The control runs first.
The script prints each run's verdict line, `BACKLOG-FREEZE-VERDICT run=<label>-<run> verdict=… move=… read=… in-turn-writer=… background-writer=… sessions-end=… no-save=… slot-returns=… queue-place=…`, then its last line.
It exits 0 when the control fails at the background writer and the positive passes, 1 otherwise, and 2 on a refused input.

## What one run drives

1. The rig (`startFirstMessageRig`): its nats-server with production's grants, this checkout's Envoy listener, a real scratch Dispatch the daemon reads and every pane is told, and PostgreSQL.
2. A git server of the run's own over TLS (`serveUpgradeOrigin`) holding `octocat/Hello-World`'s `master` and the issue's branch `legion/<KEY>`; the daemon's `git_base_url` names it, and the GitHub REST stand-in answers the same commits.
3. The daemon, booted in the driver with the tmux runtime as a shared-box deployment builds it (`tmux.New` on `tmuxOptions` and `resolveLaunchers`), its private server `tmux -L legion-<project token>` under `SINGLE_NODE_TMUX_TMPDIR/<label>-<run>`. The daemon provisions the issue's working copy from the git server.
4. The issue, seeded in `implementing` with an admission slot of its own and its implementer mid-launch with the marker's task; the tester started by a kept role message. Both are real Oh My Pi panes with this checkout's plugins; the model is the driver's stand-in, which answers the tester with an `async: true` bash call and holds its turn open, and the implementer with a foreground bash call that stays its turn's own. Both write the time each second to a file of the issue's one working copy.
5. The task's pull request, #86, is put in the stand-in's merge queue behind #85, and read.
6. The person moves the issue to backlog with the checkout's CLI under bun, with a personal token of the person scope the scratch Dispatch minted for them. The move's time is the stored event's `created_at`.
7. Until 30 seconds after the move the driver polls the slot and both claims every 200 ms; then it reads both files whole, both claims, the outbox ledger, `idle_release_declines`, the queue entry and every queue write since the read before the move.

Under this runtime the backlog stop of a claim in its turn is `StopWriters`: `supervise/end.go`'s end with `cutsWriters`, `supervise/writefirst.go`'s call of `runtime.WriterStopper`, and `runtime/tmux/tmux.go`'s stop with `fast` set, which kills the pane with no shutdown frame and no stop grace.

## Evidence

`SINGLE_NODE_STATE/evidence/<label>/` holds `run-info.txt` (the candidate, this checkout's revision and any of its driver files not committed), each tree's patch and `bun install` logs, and a `live_rig_proof` evidence directory for each run.
Beside the rig's own files (`transcript.log`, `proof.log`, `daemon.log`, `nats.log`, `panes/`), each holds `backlog-freeze-verdict.txt`, `backlog-freeze-verdict.json`, `backlog-freeze-readings.json`, `backlog-freeze-agents.json`, `in-turn-stream.log` and `background-stream.log`, `dispatch-events.json`, every model request under `model/`, the git server's `origin.log`, the private server's panes before the move and at the read (`tmux-panes.txt`), and every process still running a writer's command in the working copy at the read, with its process group and session (`writer-processes.txt`).

## What stands in, and what only staging or kind shows

The model is the driver's scripted stand-in, so the agents' commands are fixed.
GitHub's merge queue is the GraphQL stand-in, which never advances on its own; GitHub's real queue, its place and its merge groups are not exercised.
The issue pod, gVisor and the Sandbox runtime's writer stop (role-init's SIGTERM of every process of the role) are not exercised; the published worker image is not run.
