# claude-crash-recovery.sh

- `claude-crash-recovery.sh`

  kills the Claude Code bridge with SIGKILL around a person's Send on real Claude Code 2.1.310 and 2.1.311, restores the journal's last committed image and the session's transcript as each row needs, and starts the bridge again.
  It checks that the restart hands the Send over again only on the model-response capture's proof that the restored context lacks it, takes it from a row or a fold that survives, keeps it owed while the transcript cannot be read, and otherwise leaves it undecided, with a tool effect that never runs twice.
  Manual: the daemon's `internal/claudebridge` test binary as the bridge, real Claude Code, a local stand-in for the Messages API, and no daemon, no Envoy, no launcher and no database.

Run from the checkout on Linux x86-64 with go, git, python3, sha256sum, HTTPS to `registry.npmjs.org` and a writable, absolute `TMPDIR` of 36 characters at most, since the bridge's inbox socket lies up to 71 bytes below it.

```bash
bash scripts/e2e/claude-crash-recovery.sh --out <dir>
bash scripts/e2e/claude-crash-recovery.sh --out <dir> --rows healthy-replay,unsynced-effect
```

`--out` names the evidence directory, which must be new or empty.
`--rows` takes a comma-separated list and defaults to all six rows.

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
When the rows include `unsynced-effect`, the script also applies `claude-crash-recovery/controls/false-take-absent-context.patch`, builds the control binary, reverts the patch and checks that `recovery.go` is as it was.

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

- `healthy-replay` (row a): Claude Code is stopped with SIGSTOP before the hand-over, so the frame waits unread in its stdin, byte for byte the hand-over's line, and it sends no model request.
  The committed image holds the capture's start before the hand-over and no model answer after it.
  With the transcript cut there, the restart hands the frame over once, its line byte-identical to the first; the transcript then holds one row of the Send, with its two blocks in order and the cut's leaf among its ancestors; the next model request holds each block once, and so does the request after a later Send; the tool effect runs once.

- `unread-own` (row b): the bridge's reader is held before the hand-over, and Claude Code's whole turn, its echo, its answer and its result, waits unread in the stdout pipe at the kill, while the journal holds the capture's model answers after the hand-over.
  With the baseline transcript, the restart answers `undecided`, hands nothing over, and Claude Code writes no row.
  With the transcript as Claude Code left it, the restart takes the Send from its row: one settled line of the exact attempt, the redelivery answered taken, and no line again once the ack is durable.
  After another kill, no line is owed, a redelivery is answered from the journal's take with a settled line of its own, and nothing is handed over.

- `unsynced-effect` (rows c1 and c2): the journal fails every sync that carries a take, output, failed-write or observed-row record, so the tool effect runs once while none of the turn's records is written and the live Send is answered `take_unrecorded`; then those syncs are held, so the kill comes with their write in the file and its sync in flight.
  The capture's model answers, one with a tool use, are committed, and the restore drops the rest.
  With the baseline transcript, the restart answers `undecided`, hands nothing over and the effect count stays 1; with the transcript as Claude Code left it, the restart takes the Send from its row and runs no tool.

- `native-read-failure` (row d): Claude Code writes the Send's row and its model request waits at the provider, so the journal holds no model answer after the hand-over and the cut would be replayed.
  A directory where a transcript file would be makes the restart's read fail: the restart records `owed`, answers `transcript_unread`, and hands nothing over and decides nothing.
  Once the transcript is readable, the restart takes the Send from its row.

- `fold-attachment` (row e): the Send is handed over while Claude Code runs a turn of its own after a background task, with the bridge's reader held, and Claude Code folds it into that turn as a `queued_command` attachment that names the attempt.
  With the transcript from before the Send, the restart answers `undecided`; with the transcript as Claude Code left it, it takes the Send from the attachment.

- `background-response` (row j): the Send is handed over while Claude Code's own background turn waits for its model, then the provider answers that turn with a 30 s tool call, and the kill comes while Claude Code holds the Send queued, unstarted.
  The journal holds that answer's records after the hand-over, under the hand-over's capture, and no request that carried the Send.
  With the transcript as Claude Code left it, which lacks the Send, the restart answers `undecided`, logs the model response of its capture after the hand-over as why, and hands nothing over.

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

## Evidence and exit

The script prints its work directory, which holds the binaries, and keeps it.
The evidence directory holds `head.txt`, `tools.sha256` (the binaries, the natives and the fixture's files), `summary.txt` (each row's facts, from `claude-crash-recovery/summarize.py`), and `native-<version>/` for each native.
That holds `inputs.json` and `summary.json`, and a directory per row with `result.json` (the outcome, the failing assertion, each bridge generation's processes, capture, restart lines and journal restore, the row's facts and each control's outcome), `timeline.jsonl` (every step, model request and answer, with monotonic and wall times), each generation's `g<n>.stderr` and `g<n>.seams/` (the helper's log of each sync and pipe act, and each committed image), and the transcript snapshots.
The script prints one `PASS` or `FAIL` line for each row and native.
Exit 0 means every row passed under both natives, 1 means a row failed, and 2 means a prerequisite was refused or a build or fetch failed.
