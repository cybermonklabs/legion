# backlog-freeze-single.sh

```sh
. "$state/env.sh"                                                     # single-node-env.sh up/compose "$state"
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> --label <label> --control
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> --label <label> --positive
bash scripts/e2e/backlog-freeze-single.sh --candidate <rev> --model standin --queue standin   # a debug run
```

The single-node proof of the backlog freeze, the check `v-backlog-freeze` of INFRA-3570's Verification as its v115 words it.
Two real agents of one issue write, each in its own working copy: the first in a turn whose command adds a line with the time to a file each second, the second in a background job that does the same.
The task's pull request is in a test repository's merge queue, and a person moves the issue to backlog through the real `dispatch` CLI.
30 seconds after the move, no line with a time more than 10 seconds after the move is in either file, the issue's sessions have ended, the store holds nothing new for the issue, and the pull request is still in the merge queue at its place.

The driver is `TestBacklogFreezeSingleNode` in `packages/daemon/internal/daemon/backlog_freeze_single_live_test.go` and `backlog_freeze_single_modes_live_test.go` (`-tags e2e`).
It reuses the kind driver's person's move (`moveFreezeIssueToBacklog`), outbox ledger, polls and judge (`judgeBacklogFreeze`), and judges the five clauses of v115 (`freezeVerdictV115`); the slot is read as evidence alone.

## The runs

Each run is [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)'s `live_rig_proof` over a tree of its own: the candidate's tree, taken with `git archive`, with this checkout's harness files (`harness_files` in the script) laid over it.

| run | tree | what it must read |
| :--- | :--- | :--- |
| `control` | the candidate with `scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch` applied (`patch --fuzz=0`): the backlog stop cuts no turn, so only the end of each session stops its writers | a verdict line that says `background-writer=FAIL`, and no `verdict=INCONCLUSIVE` |
| `positive` | the candidate itself | a verdict line that says `verdict=PASS` |

Run the control first.
The script prints each run's verdict line, `BACKLOG-FREEZE-VERDICT check=v-backlog-freeze@v115 run=<label>-<run> model=… queue=… verdict=… move=… read=… in-turn-writer=… background-writer=… sessions-end=… no-save=… queue-place=…`, then its last line.
It exits 0 when the control fails at the background writer and the positive passes, 1 otherwise, and 2 on a refused input.

## The two modes and their debug stand-ins

| input | the check of record | a debug run |
| :--- | :--- | :--- |
| `--model` | `gateway`: real Oh My Pi agents on the model gateway (`LEGION_E2E_MODEL_KEY_COMMAND` or `LEGION_E2E_MODEL_KEY_FILE`, `LEGION_E2E_MODEL_BASE_URL`); their work is the plan's two tasks, p (implementer) and q (tester alone), with no need between them; whether the in-turn command was the turn's own call at the move is read from the agent's transcript | `standin`: the driver's scripted model, which gates and holds the two turns |
| `--queue` | `github`: the test repository the caller names (`BACKLOG_FREEZE_GITHUB_REPO`, `BACKLOG_FREEZE_GITHUB_TOKEN_FILE`, `BACKLOG_FREEZE_GITHUB_RULESET`; no file of this repository names one); a preflight refuses the run unless the ruleset is active on the default branch with the merge method, at least 2 entries, a 2-minute wait and the required check named; the pull request is opened on a branch named for the run, queued with `enqueuePullRequest` at its head once the check passed, read before the move and at the read, taken out of the queue right after, and closed with its branch at the end; the daemon's GitHub calls go there with the same token | `standin`: the GraphQL stand-in, which never advances on its own |

In the GitHub mode a dequeue by the token's login after the run's own enqueue is a write the judge fails the queue clause on; before the enqueue, the driver queues the pull request and takes it out once, and the seam must see that removal (`controlRead`).
A pull request that merged, left the queue or moved to another head by the read is `INCONCLUSIVE`.

The token file is read afresh at each call: a caller whose token source hands back a token minted earlier replaces the file during the run.

## Evidence

`SINGLE_NODE_STATE/evidence/<label>/` holds `run-info.txt` (the candidate, this checkout's revision and any harness file not committed, the model and queue, and what built each service) and a `live_rig_proof` evidence directory for each run.
Each holds the rig's files (`transcript.log`, `proof.log`, `daemon.log`), `backlog-freeze-verdict.txt`, `backlog-freeze-verdict.json`, `backlog-freeze-readings.json`, `backlog-freeze-agents.json`, both writers' streamed files, `dispatch-events.json`, `agent-briefs.txt`, both agents' transcripts (`transcripts/`), each pane's last screen (`panes/`), the panes before the move and at the read (`tmux-panes.txt`), every process still running a writer's command at the read (`writer-processes.txt`), the git server's `origin.log`, and in the GitHub mode `github-preflight.json`, `github-calls.log` (method, path, status; never the token) and `github-cleanup.txt`.

## What it does not exercise

The issue pod, gVisor and the Sandbox runtime's writer stop; the published worker image; production's Dispatch, Envoy and NATS deployments and their grants (the compose file's NATS takes no credential); a multi-node Envoy.
