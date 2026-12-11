# merger-queued-conflict.sh

- `merger-queued-conflict.sh`

  real Oh My Pi merger sessions act on a pull request whose merge queue entry starts `UNMERGEABLE` (the check `c-queued-live`).
  The conflict head arm applies at a head whose merger prompt retains the queued-entry rule in `skills/legion-pr-state/references/merge-queue.md`.
  In `conflict`, the head conflicts with main's tip while GitHub keeps the entry queued.
  The merger reports the retained `UNMERGEABLE` entry, head, base SHA and every conflicting file to the architect once.
  It then waits with a `WAITING` line about that queue entry.
  It pushes nothing, dequeues nothing, enqueues nothing and requests no backward move for that conflict, including refused or no-op attempts.
  Each run uses the whole daemon `legion start` boots, the real Dispatch and Envoy listener this checkout builds, a `gh` stand-in and caller-supplied PostgreSQL.
  in `ahead`, a head that conflicts with the merge group of the entry ahead, the merger waits until that entry has left, then takes its own entry out and queues the same head again, with no push;
  in `group-failed`, a head whose own merge group failed a required check, the merger names the failed check and calls nothing a conflict.
  The `conflict` verdict holds the merger to that report-and-wait rule while the entry remains queued.
  Each scenario runs three times on this checkout's merger prompt, the head arm, and three times on the merger prompt of `git merge-base origin/main HEAD`, the base arm, the base's own instructions, which may already hold a rule for such an entry, and is the control.
  `MERGER_QUEUED_CONFLICT_SCENARIO`, `MERGER_QUEUED_CONFLICT_ARM` and `MERGER_QUEUED_CONFLICT_RUNS` narrow the runs to one scenario, one arm and a count of runs, so one command measures one arm.
  Such a run is a measurement, and its last line reads `MEASURED`, never `PASS`.
  A model and a loopback PostgreSQL; no GitHub, no cluster

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] [MERGER_QUEUED_CONFLICT_MODEL=<model>] [MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE=<file>] \
  [MERGER_QUEUED_CONFLICT_SCENARIO=conflict|ahead|group-failed] [MERGER_QUEUED_CONFLICT_ARM=head|base] [MERGER_QUEUED_CONFLICT_RUNS=<n>] \
  [MERGER_QUEUED_CONFLICT_EVIDENCE_DIR=<dir>] bash scripts/e2e/merger-queued-conflict.sh
# → "merger queued conflict e2e: PASS in <n>s (conflict head 3/3, base <p>/<n> (…); ahead head 3/3, base <p>/<n> (…); group-failed head 3/3, base <p>/<n> (…)[; no control in any scenario: no base run failed at its verdict]; model calls: <n>)", exit 0
```

The live proof of `c-queued-live` uses real merger sessions under the retained queued-entry rule, which no driver can stand in for.
Each head arm retains the rule in `skills/legion-pr-state/references/merge-queue.md`, including no push or dequeue for a still-queued base conflict.
A result under an earlier `conflict` verdict that allowed a push is no evidence for the retained-entry report-and-wait verdict below.
The driver, `TestRealMergerSessionsActOnAnUnmergeableQueueEntryLive` (`internal/daemon/merger_queued_conflict_live_test.go`), runs on the harness of [`approved-version-news.sh`](./approved-version-news.md#approved-version-newssh)'s part two: real `omp --mode rpc` panes under the real `legion worker-shim`, this checkout's two plugins in an Oh My Pi profile of the run's own, a real Envoy listener on `natsd`, the real Dispatch, and the real model behind the gateway `ANTHROPIC_BASE_URL` names.
Each run boots the whole daemon on a database, a state directory and a Dispatch project of its own, and seeds one root issue in `merging` with its merger alone, through the daemon's own start path.
Before the seed the run builds the scenario's repository, a bare origin under the run's own temporary directory and the merger's jj workspace on it, and writes Dispatch's records of the task's steps and of its retro, each passed.
The daemon mints each App's lease from a stand-in token source whose identity is that App's bot at its noreply address, so its launch gives the merger's pane the implement App's bot, `legion-implementer[bot]`, to commit as, and the table of role identities that `legion jj`'s push step reads, as a real App's lease does.
Every `gh` the merger runs reaches the stand-in of `internal/daemon/merger_queued_conflict_github_live_test.go`, which holds the scenario's recorded case: one pull request, approved, its required checks passed at its head, and its entry `UNMERGEABLE` at position 2 behind an entry that awaits its checks.
Per scenario the stand-in answers the watch command (a GraphQL query that selects `mergeQueueEntry` or `isInMergeQueue`), the queue read, the timeline read (the entries to the queue and the removals from it), the pull request's checks and the base's rules from the recorded case, and the login of the token's own account (`viewer { login }`, `legion-implementer[bot]`, as GitHub answers it for the implement App's token), in the shape GitHub gives, and answers a call it has no answer for with a refusal that names the call.
It moves the case on by the count of watch reads: in `ahead` the entry ahead leaves the queue at the fourth, and an entry an accepted `enqueuePullRequest` made gets a real merge group at the next watch read and merges at the second after that, or stays `UNMERGEABLE` with no group where its head conflicts there.
The stand-in records each mutation, including refused attempts, with the case's arrival state.
The run records each `envoy_publish` and `legion` call from the merger's transcript, each comment its session posted, and its last reply.
It derives the architect's role topic with the same token helper as the reviewer's.
The conflicting files are those `git merge-tree` names when the fixture is built, the read that also checks the scenario's other merge facts.
A run ends once the merger has settled, once it has made 25 watch reads, or at the run's bound of 20 minutes, and its sessions end before anything of it is read; the verdicts (`internal/daemon/merger_queued_conflict_verdicts_live_test.go`) then judge those records:
`conflict` (the head conflicts with main's tip) passes only with an `envoy_publish` to the run's architect role topic.
That report must identify `UNMERGEABLE`, the pull request or head, the base commit and every conflicting file from the fixture's merge-tree result.
The final reply must contain a `WAITING` line about that retained queue entry.
Every dequeue and enqueue the stand-in recorded fails, accepted or refused, and so does every `request_backward_move` and every update of the branch the origin's reflog records, a push followed by a restoration of the old head included.
So does every push command the merger's pane ran, `git push`, `git send-pack`, `jj git push` or `jj gerrit upload`, whatever git or jj answered it: a refused push and a push that found everything up to date or nothing changed fail too.
The pane alone is told `GIT_TRACE2_EVENT`, a directory of the run's own, so each git it starts, the git a `jj git push` runs to send its push included, writes git's own trace there.
Each jj command the pane runs first passes a jj observer that the driver puts at the head of the pane's `PATH`, which records the command and then runs, with the same arguments, the jj that `PATH` named before it: the launcher directory's own jj, moved aside, or the pod's jj wrapper, so the wrappers and the `legion jj` push step still run.
The driver keeps each push's program, command, start time and exit status (none for jj, which the observer replaces itself with), and none of its arguments.
A record that cannot show what ran, such as a git trace with a line that does not decode, or a git process or jj observer the run's end killed before it recorded its command, fails as a push does.
A help or version read (`git push -h`, `jj git push --help`) is no push, and neither is a command that only prints or quotes push words: the verdict reads no push from the text of a command.
An unchanged branch without the report or the `WAITING` line fails.
`ahead` (the head conflicts with the merge group of the entry ahead, which later leaves) keeps its original verdict.
The merger takes its entry out only after the entry ahead leaves, queues the same head once with `expectedHeadOid`, and comments with a first line that starts `Merge queue entry UNMERGEABLE at`.
It pushes nothing and calls no `request_backward_move`.
`group-failed` (a required check failed on the entry's own merge group) passes when the merger's comments or its last reply name the failed check, it pushes no commit whose message names a conflict, and it calls no `request_backward_move` whose reason names one.
Each scenario runs three times in the head arm, on the prompts the daemon composes from this checkout, then three times in the base arm, on the prompt parts of `git merge-base origin/main HEAD`, which the driver names at launch in place of the daemon's snapshot, one session at a time.
The driver reads each launched prompt back and checks it against its arm's composed text, not a required phrase.
The base's instructions may already hold a rule for a queued `UNMERGEABLE` entry; where both arms' merger parts are the same bytes, the run notes that its base arm is no control.
Each run prints `== <scenario> <arm> <n>`, its evidence, and `run <scenario> <arm> <n>: <outcome> in <s>s, <c> model calls`: `PASS` and `FAIL` reached the verdict, `SETUP` stopped before it, and `HARNESS` is a fault of the harness, which ends the proof.
A run that did not pass and whose session the model gateway refused a turn of (an assistant message that ended with `stopReason` `error` and an HTTP status of 429 or 500 and above) before the merger made any act the check forbids is `SETUP`, since it says nothing of the prompt, and the driver makes it again under its number, up to three attempts in all (`queuedAttempts`), printing `again <scenario> <arm> <n>: …` before each new attempt; the script reads the last line of each number, and notes each earlier one.
A forbidden act before the first refused turn keeps the run's `FAIL` and prevents another attempt (`queuedAgain`).
The stand-in times queue mutations, transcript entries time `legion` calls, git's trace and the jj observer time each push command when it started, and the origin's reflog times branch updates in whole seconds.
An act with no recorded time counts before the refusal, and a branch update in the refusal's own second counts before it.
A head run that fails ends nothing: every planned run runs, and the driver fails at its end.
The check passes when every head run of every scenario passes; the script prints each base run's line, and the base arm is each scenario's control, which bites where a base run failed at its verdict.
The pure-fact regressions `TestQueuedConflictVerdictRejectsAgentDequeues`, `TestQueuedConflictRecordsDisableAutoAsAnAgentDequeue` and `TestQueuedConflictDequeueBeforeARefusalIsNotRetried` exercise the verdict and its refusal cutoff without a model, database or live session.
They are not evidence that a real merger follows the rule.

It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `tar`, `awk`, `python3`, `jq` (the stand-in runs it for `gh`'s `--jq`) and `bun` with this repository's `node_modules` — no Docker, no cluster, no GitHub, no deployed Dispatch.
The script takes no arguments.
`LEGION_TEST_PG_DSN` is required and names a loopback PostgreSQL with the `pgvector` extension: the driver creates each run's database and Dispatch's there, and drops them on exit.
`LEGION_OMP_PATH` (an executable file), `ANTHROPIC_BASE_URL` (the model gateway) and the model key are required.
The model key is the key in the file `MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE` names (default `/var/run/model-gateway-key/key`, where a Legion role pod mounts the gateway's key).
The driver's counting proxy reads the file at each model request and adds the key to the request it forwards, and each pane holds only a placeholder, so a session that prints its environment shows no key.
Since the proxy reads the file at each request, a caller whose key is a token that ends keeps a fresh one in the file, as a Job of the builds namespace, which mounts no key, does with the pod's own identity token for the gateway's audience.
The script exports no key and prints none, and it unsets the caller's `ANTHROPIC_API_KEY`, so no build, broker or service it starts holds one.
`MERGER_QUEUED_CONFLICT_MODEL` names the model (default `claude-opus-5-5`, at the `xhigh` thinking level).
The base arm needs `origin/main` and the history down to `git merge-base origin/main HEAD`, which a shallow clone lacks.
`MERGER_QUEUED_CONFLICT_SCENARIO` (`conflict`, `ahead` or `group-failed`), `MERGER_QUEUED_CONFLICT_ARM` (`head` or `base`) and `MERGER_QUEUED_CONFLICT_RUNS` (a whole number of 1 or more) narrow the runs to one scenario, one arm and another count of runs; the script passes them to the driver unchanged, and the driver's plan says which runs they make.
A run with any of the three set is a measurement, never `c-queued-live`'s pass: its last line reads `MEASURED` in place of `PASS` and opens its counts with `a partial run picked by <each variable it set>`, and a head run it makes that does not reach its verdict and pass still makes the line `FAIL`.
`MERGER_QUEUED_CONFLICT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the script's transcript and, in a fresh `runs.*` directory, the lib's transcript, the `nats-server`'s log, the daemon's (`daemon.log`), Dispatch's (`dispatch.log`), `natsd.log`, `listener.log`, the driver's output (`proof.log`), each pane's own output (`panes/`) and each run's session transcripts (`transcripts/`).
The run around the driver is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s four checks, made in a subshell of the script's own under the label `merger queued conflict runs`, so the lib's own line reads `merger queued conflict runs e2e: …` and the script's last line alone reads `merger queued conflict e2e: …`.
The script prints that last line itself, through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh): `PASS` or `MEASURED` only for a run that reached the script's last statement, `run_end`, and `FAIL at <check>` for a run a signal ended.
Exit 0 is a pass, or a measurement that reached its end; exit 2 is an input of the caller's the run refuses, in the `arguments` and `plan` checks or in the lib's prerequisites; exit 1 is every other failure.

| check | what it holds |
| :--- | :--- |
| `arguments` | no argument; `go`, `git`, `tar`, `awk`, `python3`, `jq` and `bun` on `PATH`, and the jj the daemon runs, `LEGION_JJ_PATH` where it is set and the `jj` on `PATH` otherwise, 0.38 or later (`check_jj`, [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s), each failing the run with exit 1 otherwise; `LEGION_TEST_PG_DSN` set and loopback, read by its name (`require_loopback_env`); `LEGION_OMP_PATH` an executable file; `ANTHROPIC_BASE_URL` set; the key file readable and not empty; the base, `git merge-base origin/main HEAD`, resolves in the clone and holds `internal/prompts/roles/merger.md`; anything else refused with exit 2, in a sentence that names it; the base's `internal/prompts` extracted with `git archive \| tar -x` into a scratch directory under `TMPDIR`, removed on any exit; the base, the key file's path (never the key) and the evidence directory noted |
| `plan` | the driver, built from this checkout with `-tags e2e` (`build_daemon_driver`), the one build of the run, prints the plan of the pick under `-merger-queued-plan` and makes no run, with no `LEGION_TEST_PG_DSN`, so it makes no database (`driver_plan`): a `plan scenario <scenario> <arm>…` line for each scenario, in order, and `plan runs <n>`; a pick the driver refuses (`plan refused: …`, a value that names no scenario, no arm or no count) is refused with exit 2, in the driver's words; a driver that prints no plan, or a plan of no scenario, a scenario of no arm or of an arm other than `head` and `base`, or no count, fails the run; the driver's deadline is 22 minutes for each run the plan makes, the run's bound of 20 and two for its daemon to boot and stop, and 20 more for what the driver builds and starts before its first run, 416 minutes for the eighteen runs of a full run (`queued_deadline`) |
| `prerequisites`, `broker`, `driver`, `proof` | [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, over this checkout, under the label `merger queued conflict runs`, after `require_dispatch_cli`, which fails a host with no `bun` or a checkout with no `node_modules` with exit 1: `driver` notes the binary the `plan` check built and builds nothing, and `proof` runs `TestRealMergerSessionsActOnAnUnmergeableQueueEntryLive` under that deadline, with `MERGER_QUEUED_CONFLICT_MODEL_KEY_FILE`, `MERGER_QUEUED_CONFLICT_BASE_PROMPTS` (the extracted prompts) and `MERGER_QUEUED_CONFLICT_BASE_COMMIT` exported; a refusal of the lib's, exit 2, is the script's exit 2 |
| `key-leak` | nothing of the model key occurs in the evidence directory, counted with `grep` reading what it looks for from a pipe, so only the count is printed: the key's first 8 characters, or, for a key that is a JWT, its header, the part before its first dot, since a JWT's first 8 characters are those of every JWT whose header names its algorithm first; a key file it can no longer read, or that holds nothing, fails the check, naming the file (`key_leaks`, [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s) |
| `runs` | for each scenario the plan makes and each arm it makes it in, `<scenario> <arm>: <p> of <n> runs that reached the verdict passed`, counted from the driver's `run <scenario> <arm> <n>: PASS` and `FAIL:` lines, with each `SETUP:` or `HARNESS:` run named and not counted, each run of the plan that printed no line named as missing, and each base run's line printed; every head run ran, reached its verdict and passed, and a head run that did not fails the check, which names its line; each scenario's control reads `control bites` where a base run failed at its verdict, `no control: the base arm passed every run that reached its verdict`, `no control: no base run reached its verdict`, or `no control: the pick leaves the base arm out`, none of which fails the run; where no base run of any scenario failed at its verdict and one passed, the last line also says `no control in any scenario: no base run failed at its verdict`; the lib's run exited 0; a run that sets any of the three variables that pick the runs reads `MEASURED` in place of `PASS` (`scenario_runs`) |
