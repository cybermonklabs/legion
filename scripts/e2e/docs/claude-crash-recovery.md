# claude-crash-recovery.sh

- `claude-crash-recovery.sh`

  kills the Claude Code bridge with SIGKILL around a person's Send on real Claude Code 2.1.310 and 2.1.311, restores the journal's last committed image and the session's transcript as each row needs, and starts the bridge again.
  It checks that the restart hands the Send over again only on the model-response capture's proof that the restored context lacks it and every row descending from it, takes it from a row, a fold or a descendant that survives, keeps it owed while the transcript cannot be read, and otherwise leaves it undecided, with a tool effect that never runs twice.
  Manual: the daemon's `internal/claudebridge` test binary as the bridge, real Claude Code, a local stand-in for the Messages API, and no daemon, no Envoy, no launcher and no database.

Run from the checkout on Linux x86-64 with go, git, python3, sha256sum, HTTPS to `registry.npmjs.org` and a writable, absolute `TMPDIR` of 36 characters at most, since the bridge's inbox socket lies up to 71 bytes below it.

```bash
bash scripts/e2e/claude-crash-recovery.sh --out <dir>
bash scripts/e2e/claude-crash-recovery.sh --out <dir> --rows healthy-replay,unsynced-effect
```

`--out` names the evidence directory, which must be new or empty.
`--rows` takes a comma-separated list and defaults to every row.

A Legion pod runs none of it; a build Job does:

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --class build-long-ondemand --one-shot \
  --cpus 4 --cpu-request 1 --mem 4Gi --mem-request 768Mi --deadline 3000 \
  --artifacts /work/crash-artifacts --out <log> \
  --sh 'bash scripts/e2e/claude-crash-recovery.sh --out /work/crash-artifacts'
```

## What it builds and fetches

The script copies `claude-crash-recovery/crashfixture_test.go.txt` into `packages/daemon/internal/claudebridge` as `crashfixture_test.go`, builds that package's test binary with `go test -c`, and removes the copy, also when a step fails.
The copy's `TestCrashFixtureBridge` runs the bridge's own `Configure` and `Run` over the claude command line the fixture gives it, with two of `Config`'s test seams wired to a control socket.
`journalFile` fails or holds the journal's syncs on the fixture's word and keeps a copy of each image a sync committed.
`pipeRead` holds the bridge's reader of Claude Code's stdout before its syscall, so what Claude Code writes stays unread in the kernel's pipe, and copies those bytes with `tee(2)`, which leaves them there.
Two variables set two more: `CF_MANAGED_DIR` is where the bridge reads managed settings, since the account a build Job runs the fixture as cannot write `/etc/claude-code`, and `CF_REWRITE_EVERY` is how many appends the journal makes between its own rewrites.

Each negative control that changes the bridge is a patch in `claude-crash-recovery/controls/`.
For each one a row given needs (`fixture.py --controls-for <rows>`), the script applies the patch, builds `control-<name>.test`, reverts the patch and checks that the package's files are as they were.

`claude-crash-recovery/fetch-claude.py` fetches `@anthropic-ai/claude-code-linux-x64` 2.1.310 and 2.1.311 from the npm registry, checks each tarball against the registry's integrity value and each `claude` binary against its pinned SHA-256, and refuses either on a mismatch.
These are the releases `coverage-versions.json` lists, the only ones a restart replays a hand-over to.

## How a row runs

`claude-crash-recovery/fixture.py` runs each row once under each native, as a case of its own: its own Claude configuration directory, session and local Messages provider.
Claude Code runs with `CLAUDE_CODE_RESUME_INTERRUPTED_TURN=0`, and the bridge's capture forwards its model calls to the provider.
The first bridge seeds the session and takes a baseline Send, and the fixture keeps the transcript then as the baseline.
The target is a person's Send marked `take_receipts`, whose content is a token that the provider's Bash tool call appends to an effects file outside the transcript, where a row needs a tool effect.
The fixture plays the plugin at the inbox: it sends the Send's line, reads its answer, opens a receipts connection, and acknowledges each settled line.

A kill is SIGKILL of the bridge, then of Claude Code where it still runs.
Before each new bridge starts, the fixture reaps Claude Code and confirms by its pid and process start that it is gone.
The journal is then restored to the last image a sync committed, which loses every unsynced record, and the transcript to the snapshot the row names.
The fixture decides no recovery itself: it reads the bridge's answers, the journal's committed records, the restart's log lines, the transcript, the model requests the provider got, and the effects file.

## Rows

- `healthy-replay`: Claude Code is stopped with SIGSTOP before the hand-over, so the frame waits unread in its stdin, byte for byte the hand-over's line, and it sends no model request.
  The committed image holds the capture's start before the hand-over and no model answer after it.
  With the transcript cut there, the restart hands the frame over once, its line byte-identical to the first; the transcript then holds one row of the Send, with its two blocks in order and the cut's leaf among its ancestors; the next model request holds each block once, and so does the request after a later Send; the tool effect runs once.

- `unread-own`: the bridge's reader is held before the hand-over, and Claude Code's whole turn, its echo, its answer and its result, waits unread in the stdout pipe at the kill, while the journal holds the capture's model answers after the hand-over.
  With the baseline transcript, the restart answers `undecided`, hands nothing over, and Claude Code writes no row.
  With the transcript as Claude Code left it, the restart takes the Send from its row: one settled line of the exact attempt, the redelivery answered taken, and no line again once the ack is durable.
  After another kill, no line is owed, a redelivery is answered from the journal's take with a settled line of its own, and nothing is handed over.

- `unsynced-effect`: the journal fails every sync that carries a take, output, failed-write or observed-row record, so the tool effect runs once while none of the turn's records is written and the live Send is answered `take_unrecorded`; then those syncs are held, so the kill comes with their write in the file and its sync in flight.
  The capture's model answers, one with a tool use, are committed, and the restore drops the rest.
  With the baseline transcript, the restart answers `undecided`, hands nothing over and the effect count stays 1; with the transcript as Claude Code left it, the restart takes the Send from its row and runs no tool.

- `native-read-failure`: Claude Code writes the Send's row and its model request waits at the provider, so the journal holds no model answer after the hand-over and the cut would be replayed.
  A directory where a transcript file would be makes the restart's read fail: the restart records `owed`, answers `transcript_unread`, and hands nothing over and decides nothing.
  Once the transcript is readable, the restart takes the Send from its row.

- `fold-attachment`: the Send is handed over while Claude Code runs a turn of its own after a background task, with the bridge's reader held, and Claude Code folds it into that turn as a `queued_command` attachment that names the attempt.
  With the transcript from before the Send, the restart answers `undecided`; with the transcript as Claude Code left it, it takes the Send from the attachment.

- `background-response`: the Send is handed over while Claude Code's own background turn waits for its model, then the provider answers that turn with a 30 s tool call, and the kill comes while Claude Code holds the Send queued, unstarted.
  The journal holds that answer's records after the hand-over, under the hand-over's capture, and no request that carried the Send.
  With the transcript as Claude Code left it, which lacks the Send, the restart answers `undecided`, logs the model response of its capture after the hand-over as why, and hands nothing over.

- `capture-off-managed` and `capture-off-provider`: no capture starts, because managed settings set `ANTHROPIC_BASE_URL` (the bridge reads them from `CF_MANAGED_DIR`) or because `CLAUDE_CODE_USE_VERTEX` sends Claude Code's calls to Vertex, whose endpoint is the local provider.
  The cut is `healthy-replay`'s, and its hand-over names no capture.
  The restart answers `undecided`, logs that the hand-over names no capture, and hands nothing over.

- `abandoned-response`: Claude Code writes the Send's row and sends its model request; the helper holds the sync of the answer's first record, Claude Code is killed alone and reaped, and the sync then commits, so the capture's write of that answer goes to a closed connection.
  With the transcript restored without the Send, the restart answers `undecided` and logs the model response of its capture after the hand-over as why.

- `foreign-hook`: the person's own settings install a `UserPromptSubmit` hook, which logs each run and, on the Send, waits until the kill, so Claude Code sends no model request.
  With the transcript cut there, the restart hands the frame over once with the same line, its hand-over record's reason names the settings file's hook, the bridge logs the hook's second run, the hook runs again, and the transcript holds one row of the Send.

- `durable-take-loss`: the bridge's reader is held, Claude Code writes the Send's row and its model request waits at the provider; the frame's 30 s bound marks it `undecided`, and the read that follows records its take from the row.
  The held reader stands for a hand-over record that waits for its sync, during which the bridge acts on none of Claude Code's lines while bounds and reads go on; Claude Code writes a frame's echo only after the model's answer, so no take from an echo comes before every answer record.
  With the baseline transcript, the restart hands the frame over once more though the journal holds a take of it, writes no decided record, keeps the take's line as it was, and records no refusal or undecided mark after it; the transcript then holds one row with both blocks on the restored branch, and a second restart takes the Send and hands nothing over.

- `failed-read-replay`: `healthy-replay`'s cut, then a restart whose read fails (a directory where a transcript file would be): it answers `transcript_unread`, keeps the attempt owed and hands nothing over.
  A later restart reads the cut transcript, hands the frame over once more, its turn ends with one row of the Send, and a restart after that hands nothing over.

- `failed-read-take`: `durable-take-loss`'s cut, then a restart whose read fails and a later one with the baseline transcript, which hands the frame over once more with one row of the Send, the take's line kept.

- `failed-read-subagent` and `failed-read-subagent-agent`: `healthy-replay`'s cut of a person's Send, or of an agent's message, which names no Dispatch message; a restart whose read of the main and subagent files fails (a file where a project's subagents directory would be), while its read of the main file for new frames succeeds; that restart hands a later Send over, whose turn starts a subagent.
  Every subagent row comes after that restart's capture start; a later restart reads the transcript, which lacks the frame, and hands it over once more, with one row of it.

- `replay-crash`: `healthy-replay`'s cut, then a restart whose Claude Code is stopped before it answers the bridge's initialize request, so the replay goes into its stdin at the 30 s initialize bound and is never read; after the kill, the next restart hands the frame over once more, with one row of it, and a restart after that hands nothing over.

- `surviving-descendant`: the Send's turn ends with the bridge's reader held; the main transcript is restored without the Send's row and with the rows that descend from it, and the journal without its model answers after the hand-over, so only the descendants tell that the turn ran.
  The restart takes the Send, logs that the transcript holds a turn it began, and hands nothing over.

- `surviving-subagent`: the Send's turn starts a subagent, with the bridge's reader held; the main transcript is restored to the baseline with the subagent's file kept, and the journal without its model answers after the hand-over.
  The restart answers `undecided`, logs the subagent file's row as why, and hands nothing over.

- `failed-read-pending`: `healthy-replay`'s cut with a read that keeps failing: the restart, a later read on its clock and another restart each keep the attempt owed, answer `transcript_unread` and hand nothing over.

- `refused-fold`: as in `fold-attachment`, the Send D2 is handed over into Claude Code's own turn P1 after a background task, with the bridge's reader held; a hook of the person's settings refuses D2 once, P1's output follows D2's hand-over, and no row of D2 or descending from it survives.
  With the transcript as Claude Code left it, which holds the hook's drop of D2, the restart does not take D2 from P1's output, and D2 gets one safe hand-over: it is handed over once and its turn writes one row of it.

- `refused-fold-identical`: Claude Code's own turn P1 runs as in `refused-fold`, and another input with D2's exact words and a uuid of its own, as a plugin's prompt or a person's typed input carries, goes into Claude Code's stdin first; the person's hook drops it at P1's first fold point, so the transcript holds a `dropped_by_hook` removal naming that input's uuid and a block notice that quotes D2's words.
  D2 is handed over after that, P1's output follows its hand-over, and the hook holds D2 at P1's next fold point until the kill, so no row of the transcript names D2.
  The restart answers `undecided`, records no decision of D2, and hands nothing over.
  It is the control of `refused-fold`'s hand-over: a restart that ties a drop to D2 by its words fails it.

- `auxiliary-count-tokens`, `auxiliary-models`, `auxiliary-me`, `auxiliary-oauth` and `auxiliary-model-answer`: `healthy-replay`'s cut, then the fixture sends one request through the capture's listener, as Claude Code sends one of its kind: a token count, the model list, the account, the sign-in token exchange, or a model message.
  After an auxiliary answer, which the capture tells apart by method and path, the restart hands the frame over once with one row of it; after the model answer it answers `undecided` and logs that answer as why.

- `auxiliary-rewrite`: `healthy-replay`'s cut, then a token count and a model message through the capture.
  The restart answers `undecided`; filler Sends then bring the journal's own rewrite (every 8 appends, by `CF_REWRITE_EVERY`), which keeps only the model answer's first record after the hand-over; after another kill, the restart still answers `undecided`.

- `aux-first`: 20 Sends in one session, with Claude Code's nonessential traffic left on as a Legion launch leaves it.
  For each hand-over the row records the answers whose records come after it and before its turn's first model answer, which a healthy cut in that window finds: a model answer there, a title call or a path the capture does not know, bars the replay, and an auxiliary one does not.
  The row passes once each hand-over is classified; its facts give the counts.

## Negative controls

Each control removes the rule under test inside its row, after the row's claim passed, and the row then requires the claim to fail with the bridge's own outcome.

- `remove-producer-responses`, in `unsynced-effect`: the journal is restored without its response records, and the transcript to the baseline.
  The restart hands the frame over once more, Claude Code runs the tool again, and the claim fails on an effect count of 2.

- `remove-capture-start`, in `healthy-replay`: the journal is restored without `capture_start`, and the transcript to the cut.
  The restart leaves the attempt `undecided`, with no hand-over, no row and the effect count at 1, and the claim of one replay fails.

- `false-take-absent-context`, in `unsynced-effect`: the control binary, built with `controls/false-take-absent-context.patch`, takes an attempt in `recoverAttempt` whenever the restart's read succeeds.
  With the committed image and the baseline transcript, it records the attempt decided taken though the transcript holds no row of it, and the claim of `undecided` fails.

- `remove-background-response`, in `background-response`: the journal is restored without the response records after the hand-over.
  The restart hands the frame over once more with the same line, and the claim of `undecided` fails.

- `replay-without-capture`, in `capture-off-managed` and `capture-off-provider`: a hand-over that names no capture bars nothing, so the restart hands the frame over and the claim of `undecided` fails.

- `remove-abandoned-response`, in `abandoned-response`: the journal is restored without the response records after the hand-over; the restart hands the frame over once more.

- `hook-rerun-unrecorded`, in `foreign-hook`: the replay's hand-over record leaves out the hook's second run, and the claim on its reason fails.

- `take-bars-replay`, in `durable-take-loss`: a take the journal holds bars every replay; the restart takes the Send with its turn incomplete and hands nothing over.

- `failed-read-as-empty`, in `failed-read-replay` and `failed-read-pending`: a restart decides on a failed read as on the files it read before the failure, and hands the frame over while the read fails.

- `failed-read-decides-take`, in `failed-read-take`: a restart whose read fails decides the journal's take, and the later restart bars the replay on that decision.

- `every-subagent-row`, in both `failed-read-subagent` rows: every subagent row written after the hand-over counts, and the later restart leaves the frame undecided on the later turn's subagent file.

- `lost-replay-bars`, in `replay-crash`: an earlier replay bars every later one, and the restart after the lost replay hands nothing over.

- `own-row-only`, in `surviving-descendant`: the restart reads only the Send's own row and fold, and hands the frame over into a transcript that holds its descendants.

- `main-file-only`, in `surviving-subagent`: the restart reads only the main transcript file, and hands the frame over.

- `auxiliary-counted`, in the four auxiliary rows: the restart's witness counts an auxiliary answer's record as a model answer's, and leaves the frame `undecided`.

- `remove-model-answer`, in `auxiliary-model-answer`: the journal is restored without the model answer's records, and the restart hands the frame over.

- `first-response-kept`, in `auxiliary-rewrite`: the journal's rewrite keeps the first response record after a hand-over whatever its kind, so it keeps the token count's and drops the model answer's, and the restart after the rewrite hands the frame over.

- `output-takes`, in `refused-fold`: a restart takes an attempt after whose hand-over the journal holds output or a model answer, and the claim of `undecided` fails.

## Evidence and exit

The script prints its work directory, which holds the binaries, and keeps it.
The evidence directory holds `head.txt`, `tools.sha256` (the binaries, the natives and the fixture's files), `summary.txt` (each row's facts, from `claude-crash-recovery/summarize.py`), and `native-<version>/` for each native.
That holds `inputs.json` and `summary.json`, and a directory per row with `result.json` (the outcome, the failing assertion, the helper's seams the row used, each bridge generation's binary, processes, capture, restart lines and journal restore, the row's facts and each control's outcome), `timeline.jsonl` (every step, model request and answer, with monotonic and wall times), each generation's `g<n>.stderr` and `g<n>.seams/` (the helper's log of each sync and pipe act, and each committed image), and the transcript snapshots.
The script prints one `PASS` or `FAIL` line for each row and native.
Exit 0 means every row passed under both natives, 1 means a row failed, and 2 means a prerequisite was refused or a build or fetch failed.
