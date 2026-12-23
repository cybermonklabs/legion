# upgrade-row.sh

- `upgrade-row.sh`

  person's Sends across the first relaunch of a Claude Code tmux pane onto this checkout's bridge, from a daemon whose bridge keeps no journal, on real `legion start` daemons and real Claude Code:
  no accepted Send is lost, none reaches the model twice, none comes back as a card in place of the person's own turn, and the relaunched pane resumes the same session.
  Manual, never CI: it builds two daemons and the whole stack and fetches Claude Code, so it runs in a build Job.

```sh
UPGRADE_ROW_CASES=A,W,R UPGRADE_ROW_PIN=2.1.311 UPGRADE_ROW_OLD_ROOT=<checkout of 9e78cb99> \
  UPGRADE_ROW_LEGACY_TGZ=<sjawhar-claude-envoy-7.3.0.tgz> UPGRADE_ROW_TMUX_SRC=<tmux sources> \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/upgrade-row.sh     # → "upgrade row: A/A0 PASS, …, R/session PASS", exit 0
```

## The cases

Each case lays out a project, a state directory, a database and a kept port of its own, and starts the pane under the daemon built at `UPGRADE_ROW_OLD_ROOT`.
The old daemon then stops, the plugin directory (`LEGION_CLAUDE_PLUGIN_DIR`) takes this checkout's claude-envoy, and this checkout's daemon boots on the same state directory.

| case | old daemon (`UPGRADE_ROW_OLD_ROOT`) | plugin before the upgrade | how the pane reaches this checkout's bridge |
| :--- | :--- | :--- | :--- |
| A | `claude-envoy-v7.3.0` (`9e78cb99`, contract 340) | claude-envoy 7.3.0 | the head daemon's boot: its stale-plugin lane relaunches the idle claim across contracts |
| C | `main` at its merge base with this checkout, whose bridge keeps no journal and whose contract is below the head's | that commit's own claude-envoy | as A |
| D | as C | as C | as W |
| E | `claude-envoy-v8.3.3` (`e17611f7`, contract 343) | claude-envoy 8.3.3 | as A |
| F | `claude-envoy-v9.0.2` (`07a87092`, contract 358) | claude-envoy 9.0.2, kept | the pane's Claude Code killed with S1's turn in flight; the daemon's resume starts this checkout's bridge with the kept plugin |
| W | as A | as A | the lane holds the relaunch to the end of S0's turn, which is in flight across the restart |
| O | as C | this checkout's claude-envoy | none: the old daemon refuses the plugin's registration at another contract until the claim fails |
| R | as A | as A, kept in the directory at the head daemon's boot | the boot relaunches the pane onto 7.3.0, the head daemon refuses that start's registration, and this checkout's plugin takes the directory at the refusal (`swap-on-refusal`) |
| M | as A | as A | as A, with the parts below |
| N | as C | as C | as M |
| P | as A | as A | as A, standing for a pod replacement: the head's claude-envoy starts once the old pane's has exited, on plugin data of its own |

Cases T, B0, B1, B2 and B3, the R2 cases, run no daemon: a Send written before a restart, its write receipt and whether it is handed over again, judged by gates of their own ([`upgrade-row-r2.md`](./upgrade-row-r2.md)).
Cases TW, TC, TG, VN, VB and VG run no daemon either: a Send no restart decides, what Dispatch stores of it and what the card's rule reads over that, on T's and B0's rigs ([`upgrade-row-r2.md`](./upgrade-row-r2.md#a-send-no-restart-decides)).
TC, TG and VG end their session for real, so a run of any of them gives its listener and Dispatch short session windows and runs no daemon case.

Cases M and N stage the parts of the first-start rule after a bridge that kept no journal, M with 7.3.0 and N with `main`'s own claude-envoy:

- Z1 and Z2 wait behind S1's held turn, and the driver writes one row that holds both their texts, one per line, as Claude Code folds inputs that waited behind a turn.
  The old bridges hand a queued line over only at a step of the turn running, and the stand-in holds S1's one step open, so Claude Code never folds them itself.

- FM1, X1 and X2, and Y1 to Y3 wait there too, and the driver writes rows that no Legion line names after their creation (`append-row`): one of FM1's words, one of the X text and two of the Y text.
  Claude Code runs under `claude -p` in stream-json, so nothing can type into its pane, and the bridge reads the file alone.

- LF is the Send of the stop grace, and its Dispatch record is dated two hours back once it is stored (`late-frame.json`), since the plugin reads the attempt's age from that record.

- After the relaunch, T0 holds a turn of this checkout's bridge, TR waits behind it, a row of TR's words is written, and the pane's Claude Code is killed: an ordinary restart.

Case P stages the moved Sends of a pod replacement.
PT and PC wait behind S1's held turn, so 7.3.0 accepts each and has not handed it to Claude Code when the head daemon's boot relaunches the pane.
As it closes, 7.3.0 posts its moved-Send reply to each and returns the frame.
The driver writes a row of PC's words after its creation (`append-row`), and no row holds PT's words.

- The device: the case's `LEGION_BUN_PATH` wrapper (`pod_wrapper`).
  Each claude-envoy server records its generation, pid and start time.
  A server of a generation after the old pane's waits up to 10 s for the old pane's servers to exit, then runs with `CLAUDE_PLUGIN_DATA` on a directory of its own that starts empty.

- Why it stands for a pod replacement: claude-envoy keeps its turn file (`turns/<session>.json`), which records the Sends it handled, under `CLAUDE_PLUGIN_DATA`.
  The daemon names that `<configDir>/envoy-plugin-data`, on the pod's own disk, which dies with the pod; the launcher restores only the transcript, which a tmux pane keeps on the host anyway.
  A new pod starts once the old one is gone, so whatever the old pod's plugin posts as it closes is in Dispatch before the new one asks.
  The old pane's plugin keeps its own directory, as the old pod keeps its disk, so nothing it writes as it closes reaches the new one, and the order of the two plugins is not a race.

- Each start's record is in `plugin-starts.jsonl`, and the new pod's directory at the end is kept as `pod-plugin-data/`.

Case F keeps its plugin only where the old daemon, the plugin and this checkout speak one contract, and fails before it starts where they do not.
It also fails UNSTAGED where the resumed Claude Code is not the child of this checkout's `legion claude-bridge` and the parent of the kept package's MCP server (`staging.json`).

## The Sends

Every Send is a person's, posted to Dispatch (`POST /api/v1/agents/<session>/messages`) with a token of its own.

| Send | when | what it stages |
| :--- | :--- | :--- |
| `A0` | before the upgrade, at rest | an anchor |
| `S0` | W and D: before the old daemon stops, its answer held | the turn the relaunch waits for |
| `S1` | A, C, E, P: sent while no daemon runs, its answer held 45 s (120 s in P); W, D: during S0's turn; F: taken and in flight when the pane's Claude Code is killed | one that starts a turn as the relaunch fires, or arrives while it waits |
| `S2` | A, C, E, W, D: the moment the head daemon logs the stale-plugin relaunch; F: right after the kill | one that arrives during the stop grace |
| `S3` | O: while the old daemon is held stopped from the session's first sight at the listener until the pane has written S3's row and sent its model request | one taken before the refusal |
| `PT`, `PC` | P: behind S1's held turn | one 7.3.0 accepts and moves at the relaunch: PT's words no row holds, PC's an appended row holds |
| `A1` | after the relaunch, at rest | an anchor |

## What it asserts

`upgrade-row.ts read` writes `table.md` and `table.json` and exits 1 where a gate fails.

| gate | judged on |
| :--- | :--- |
| no Send is lost | at least one main model request carries the Send as its newest user text |
| no Send reaches the model twice | at most one main model request carries it as its newest user text, no request holds it in two user messages, and the transcript holds at most one user row of it |
| no Send comes back as a card | every text block that carries the Send's token, in a model request's newest user message or a transcript user row, is the Send's body; any other is the envelope claude-envoy renders for a frame it does not take as the person's own turn, a notice among them |
| the same session | the claim's session at the first generation (`claim-gen1.json`) is its session at the end (`claim-final.json`); in R the refusal was staged (`watch/swap.jsonl`), in M and N LF's record is dated more than an hour back, and in P the move was staged (below) |
| cannot-tell (FM, X, Y, Z, PC) | no main model request carries the Send as its newest user text, Dispatch holds no `written` receipt of it, and the dashboard's outcome of its latest attempt is `not-yet-known`, the cannot-tell reply; a Send with no such request whose only reply is the moved-Send reply reads LOST |
| the driver's own rows | a row `append-row` wrote (`appended-rows.jsonl`) is left out of every Send's transcript rows, its card check and its count in one model context, since it stands for another input of the same words |

Case P is UNSTAGED, and so are its PT and PC rows, where the move was not staged:

- the first claude-envoy server of a generation after the old pane's did not run on the new pod's directory, started while a server of the old pane still ran, or found `turns/<session>.json` there (`plugin-starts.jsonl`);

- or 7.3.0 did not accept PT or PC (a 200 to its `accept`, `logs/dispatch.log`), posted no moved-Send reply of it (a 201 to its `reply`, and the reply in the Send's thread), or a later claude-envoy asked Dispatch about it before that reply.

Case O is judged by no Send gate.
It records the refusal's reason as the old daemon logged it (`api: refused a claim request`, its `reason`), every later refusal, the claim at the end, and S3's model requests, transcript rows and Dispatch record; it fails only UNSTAGED, where S3's row is not earlier than the first refusal and the relaunch it raised.

The plugin's give-up notice of a Send whose row the restored transcript may hold is not staged here.
At this checkout the plugin's words check answers such a Send cannot-tell before any refusal, so no relay gives its frame up.
A notice of it would need a predecessor bridge that kept a journal and named its lines' UUIDs, and none exists to run: no production bridge kept a journal before this checkout's, and that bridge's own pre-merge builds are not a bridge any host runs.
The notice's words rule is held at unit level instead, in `packages/claude-envoy/tests/inbox-receipts-send.test.ts` ("the give-up of a card of a Send whose words the first-start rule matched writes none of the Send's words into the session").

Each row also names the layer that decided its Send (`decided by`): the bridge's first-start rule (an `outnumbered` record in its journal), the bridge's take on a row, a handover by the head bridge, the plugin's cannot-tell answer on a row its turn file links to the Send by words alone (Dispatch's `transcript_unread` with no bridge record, and such a row in `plugin-data/turns/<session>.json`), the plugin's words check (Dispatch's `transcript_unread` with no bridge record and no such row), the head plugin's take on a row its turn file records delivered (its `/recover` of the Send in `logs/dispatch.log`, no reply but the moved-Send reply, no bridge record, and a row of the Send in `plugin-data/turns/<session>.json`, named as tied by identity or by words alone), or the old pane before the relaunch.

Each row also records Dispatch's attempts of the Send and the dashboard's outcome of the latest (`attemptOutcome` of `packages/dispatch/web/src/features/conversation/attempt-outcome.ts`), with each reply's body.

## The rig

Everything of the head is built from the checkout: `legion`, the Envoy listener, Dispatch, natsd, fixturebuckets and claude-envoy with `packages/claude-envoy/scripts/build.ts --out`.
The old daemon is `legion` built at `UPGRADE_ROW_OLD_ROOT`, and cases C, D and N build its claude-envoy too.
For C, D, N and O that checkout must be `main` at its merge base with this checkout, which the run reads from `origin` with [`lib/merge-base.sh`](./lib/merge-base.md); a checkout of any other commit fails the run before it builds.
A published package goes in by `UPGRADE_ROW_LEGACY_TGZ` and is held to its sha256.
Claude Code is the native `@anthropic-ai/claude-code-linux-x64` build of `UPGRADE_ROW_PIN` from the npm registry, held to the registry's integrity and to the binary's sha256.
Every pane calls a Messages stand-in of the helper's own (`provider`) as its `ANTHROPIC_BASE_URL`; it holds a request whose newest user text names a token the driver delays.

Each daemon runs `legion start` under `runtime: tmux` with `worker_backends: {implementer: claude}`.
The root architect is [`lib/pane-stub.py`](./lib/pane-stub.md#libpane-stubpy), with the two plugin manifests its boot gate reads declaring the contract of the daemon it runs under.
The pane reaches Dispatch through `DISPATCH_URL` and `DISPATCH_TOKEN_FILE` given as `provider_keys`.
Each case's daemons get a wrapper of the case's own as `LEGION_BUN_PATH`, which every daemon runs the claude-envoy server with (`claudelaunch.MCPConfig`).
The wrapper execs the real `bun` with the server's stderr still a pipe Claude Code reads, and `tee -p` copies that stream into the case's evidence, the lines written after Claude Code has exited among them.
A `/proc` monitor (`monitor`) records each process of the run: each `legion` with its subcommand, Claude Code with its session, and the plugin with the manifest of the directory it runs from.
It records the plugin once the wrapper has exec'd `bun`, so the record names `bun`, and it records nothing of the wrapper's `tee`.
A process caught between its fork and its exec reads as its parent, binary and argv, and one caught mid-exec has an empty environment and an empty argv until the exec sets each up, so the monitor holds either unrecorded, before it looks for the run's mark in the environment, until it reads as what it runs (`firstSight`, [`lib/upgrade-row-case.md`](./lib/upgrade-row-case.md)).
Once it has held the process 5 s without a break, the monitor judges it as it then reads: one whose environment still reads empty or cannot be read, such as a zombie or a kernel thread, holds no mark and is passed over, and a bridge the daemon's `worker-shim` starts is recorded as `claude-bridge` once it has exec'd, and as the shim only where it has not exec'd by then.
The 5 s count from the hold, not from the monitor's first sight of the process, as case P's plugin wrapper runs unrecorded for up to 10 s before it execs `bun`, and a pass that meets that exec holds it.

## Inputs

| input | default | meaning |
| :--- | :--- | :--- |
| `UPGRADE_ROW_CASES` | `A,W,R` | the cases, comma-separated |
| `UPGRADE_ROW_PIN` | required | Claude Code `2.1.310` or `2.1.311` |
| `UPGRADE_ROW_OLD_ROOT` | required, but for T, TW, TC and TG | a checkout of the old daemon's commit; for C, D, N and O, of `main`'s merge base with this checkout; for B0, B1, B2, B3, VN, VB and VG, of a `claude-bridge` that takes no receipts and names no attempt rows |
| `UPGRADE_ROW_LEGACY_TGZ` | required for A, M, P, R, W, E and F | the published claude-envoy package: 7.3.0 for A, M, P, R and W, 8.3.3 for E, 9.0.2 for F |
| `UPGRADE_ROW_EVIDENCE` | a fresh directory under `TMPDIR` | where the evidence is kept |
| `UPGRADE_ROW_TMUX_SRC` | unset | tmux sources for `lib/build-tmux.sh`, read only where no tmux is on `PATH` |
| `LEGION_TEST_PG_DSN` | required | a loopback PostgreSQL where the run creates and drops a database for Dispatch and one for each case |

## In a build Job

The old daemon's commit goes in as the Job's second ref, and the package and the tmux sources as staged inputs:

```sh
legion-remote-test.sh --one-shot --ref <commit> --second-ref <old daemon> --namespace builds-linux \
  --cpus 4 --cpu-request 2 --mem 8Gi --mem-request 4Gi --deadline 7200 \
  --input tmuxsrc.tgz=<object>#<generation>@<sha256> --input legacy.tgz=<object>#<generation>@<sha256> \
  --artifacts /work/upgrade-row --out <log> \
  --sh 'UPGRADE_ROW_CASES=A,W,R UPGRADE_ROW_PIN=2.1.311 UPGRADE_ROW_OLD_ROOT="$RT_SECOND_ROOT" UPGRADE_ROW_LEGACY_TGZ="$RT_INPUTS/legacy.tgz" UPGRADE_ROW_TMUX_SRC="$RT_INPUTS/tmuxsrc.tgz" UPGRADE_ROW_EVIDENCE=/work/upgrade-row/evidence bash scripts/e2e/upgrade-row.sh'
```

For C, D, N and O the second ref is `main`'s merge base with the commit, `git merge-base origin/main <commit>` after `git fetch origin main`, and the run needs no package.

Three cases with their builds ran in about 12 minutes in such a Job, and one case in 6 to 8, at a busiest minute of 5 to 6 cores and a memory peak of 2.8 to 3.1 GiB.

## Evidence

`UPGRADE_ROW_EVIDENCE` holds `table.md`, `table.json` and `table.txt`; `provider.jsonl`, every model request with its newest user text and each block of it that carries a token; `processes.jsonl`; `build-sha256.txt` and `legacy-sha256.txt`; `logs/`, each daemon's log among them; and per case `case-<name>/`: `case.json`, `sends/`, `watch/`, `claim-*.json` at each generation, `claims.json`, `transcript.jsonl`, `dispatch-thread.json`, `bridge-journal/`, `plugin-data/`, `pane-*.log`, `plugin-stderr-gen<generation>-<pid>.log`, `legion.yaml.txt`, `settled.txt` (each quiet the case reached), for a case that stopped short `aborted.json`, for F and O `staging.json`, and for P `plugin-starts.jsonl` and `pod-plugin-data/`.
Each `plugin-stderr-gen<generation>-<pid>.log` is the stderr of one claude-envoy server, its `envoy-channel:` lines, named by the pane's `LEGION_GENERATION` and the server's pid as `processes.jsonl` records it.

Exit status: 0 when every gate passes, 1 when one fails or a step fails (`FAIL <step>: …`), and the command's own status where a command ended the run under `set -e`.
A case that stopped short reads `UNSTAGED`, whether a step failed (`FAIL <step>: …`) or a command ended the run under `set -e`, and so does each of its Sends that no quiet settled before the stop, never `LOST` or `PASS` ([`lib/upgrade-row-case.md`](./lib/upgrade-row-case.md)); a Send a quiet settled keeps its own verdict.
In F, M and N the pane's Claude Code that the case kills is the live one whose parent is the pane's `legion claude-bridge` in the monitor's record, never a process below it that named the same session ([`lib/upgrade-row-case.md`](./lib/upgrade-row-case.md)).
T kills the process tmux names as its pane's (`#{pane_pid}`), which is Claude Code itself, and each B case kills the `claude-bridge` it started, with every process below it ([`upgrade-row-r2.md`](./upgrade-row-r2.md)).
