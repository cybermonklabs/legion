# claude-crash-recovery.sh

- `claude-crash-recovery.sh`

  kills the Claude Code bridge with SIGKILL around a person's Send on real Claude Code 2.1.310 and 2.1.311, starts a fresh workspace in which the launcher's own restore brings back the session's transcript and the bridge's journal from the PostgreSQL session table, and starts the bridge again.
  It checks that the restart hands the Send over again only on the model-response capture's proof that the restored context lacks it and every row descending from it, takes it from a row, a fold or a descendant that survives, keeps it owed while the transcript cannot be read, and otherwise leaves it undecided, with a tool effect that never runs twice.
  Manual: `legion claude-bridge` built from the checkout for every row that needs no injected fault, and the daemon's `internal/claudebridge` test binary with seams for the rest; the launcher's keeper; the role plugins and the claude-envoy server beside Claude Code, with an Envoy listener on NATS; a local stand-in for the Messages API; no daemon and no Dispatch.

Run from the checkout on Linux x86-64 with go, git, bun, sha256sum, curl, HTTPS to `registry.npmjs.org` and a writable, absolute `TMPDIR` of 36 characters at most, since the bridge's inbox socket lies up to 71 bytes below it.
`LEGION_TEST_PG_DSN` names the PostgreSQL server that holds the session table, and `LEGION_TEST_NATS_URL` the NATS server the listener uses; a build Job's sidecars set both.

```bash
bash scripts/e2e/claude-crash-recovery.sh --out <dir>
bash scripts/e2e/claude-crash-recovery.sh --out <dir> --rows healthy-replay,unsynced-effect
```

`--out` names the evidence directory, which must be new or empty.
`--rows` takes a comma-separated list and defaults to every row.

A Legion pod runs none of it; a build Job does:

```sh
legion-remote-test.sh --ref <commit> --namespace builds-linux --class build-long-ondemand --one-shot \
  --cpus 4 --cpu-request 1 --mem 6Gi --mem-request 2Gi --deadline 3000 \
  --artifacts /work/crash-artifacts --out <log> \
  --sh 'bash scripts/e2e/claude-crash-recovery.sh --out /work/crash-artifacts'
```

The rows that fail Claude Code's own transcript write (`lost-write-probe`, the `owned-` rows, `taken-unsaved` and `taken-unsaved-owed`) need `/dev/shm` to be a tmpfs of a bounded size, which gVisor's is not: run them with `--class build-nosandbox`.

## What it builds and fetches

The script builds `legion` from the checkout, whose `claude-bridge` is the bridge of a release row.
It builds the test binary of `packages/daemon/internal/claudebridge` with `go test -c -tags e2e`, whose `e2e` build tag compiles in [`crashfixture_test.go`](../../../packages/daemon/internal/claudebridge/crashfixture_test.go).
That file's `TestCrashFixtureBridge` runs the bridge's own `Configure` and `Run` over the claude command line the fixture gives it, with the journal's store opened from the environment as `legion claude-bridge` opens it, and with two of `Config`'s test seams wired to a control socket.
`journalFile` fails or holds the journal's syncs on the fixture's word, either from the start (`CF_FAULT`, since a start's own repair runs before the control socket can be dialled) or once a sync that carries a take has committed, and keeps a copy of each image a sync committed.
`pipeRead` holds the bridge's reader of Claude Code's stdout before its syscall, so what Claude Code writes stays unread in the kernel's pipe, and copies those bytes with `tee(2)`, which leaves them there.
Where `CF_COPY_STDOUT` is set, the reader instead reads that stdout through a pipe of the helper's own, which first appends each byte to `native.stdout` in the helper's directory, so the copy holds every byte before the bridge reads it, and the bridge reads on unheld.
The helper also wraps the journal's store, so it can hold the bridge once the store has appended a take, before the bridge answers on it, or keep a batch that carries a lost-row repair's record, answer it with an error and refuse every append after it.
`CF_MANAGED_DIR` sets one more: where the bridge reads managed settings, since the account a build Job runs the fixture as cannot write `/etc/claude-code`.

It builds the test binary of `packages/daemon/internal/launcher` the same way, which compiles in [`crashkeeper_test.go`](../../../packages/daemon/internal/launcher/crashkeeper_test.go).
That helper runs the launcher's keeper of a Claude Code session in a start's order: for a resume, the lookup of the transcript's row, then the restore of the transcript, the phase-reminder record and the bridge's journal from their rows, then a save of the transcript every 2 s until it is killed.
It also reads one row of the table, and writes one as a save that held those bytes would leave it.

Each negative control that changes the bridge is a patch in `claude-crash-recovery/controls/`.
For each one a row given needs (`fixture.ts --controls-for <rows>`), the script applies the patch, builds the bridge that row runs on, `control-<name>.test` for a seam row or `legion-<name>` for a release row, reverts the patch and checks that the package's files are as they were.
A control that needs a seam of the helper is built as `control-<name>.test` for a release row too, and that row runs its control's generations on it.

It builds the Envoy listener and `fixturebuckets` from `packages/envoy`, provisions the NATS server with the buckets a listener copies, and starts the listener on it with a token of its own.
It builds the claude-envoy plugin from the checkout with `packages/claude-envoy/scripts/build.ts`, after `bun install`.

`claude-crash-recovery/fetch-claude.ts` fetches `@anthropic-ai/claude-code-linux-x64` 2.1.310 and 2.1.311 from the npm registry, checks each tarball against the registry's integrity value and each `claude` binary against its pinned SHA-256, and refuses either on a mismatch.
These are the releases `coverage-versions.json` lists, the only ones a restart replays a hand-over to.
Where a row given runs a generation under strace (`fixture.ts --traced <rows>`), `claude-crash-recovery/fetch-strace.sh` fetches Debian's strace and the libraries it needs as the Job's account, checked against apt's signed index, and runs it through the system's loader, so a traced program inherits no library path of strace's.

## How a row runs

`claude-crash-recovery/fixture.ts` runs each row once under each native, as a case of its own: its own Claude configuration directory, session and local Messages provider.
Claude Code runs with `claudelaunch.Argv`'s command line for the implementer: the plugin root and the implementer's `legion`, `superpowers` and `compound-engineering` plugins as `--plugin-dir`, the MCP document `claudelaunch.MCPConfig` gives, whose one server is claude-envoy's `dist/envoy-channel.js` under bun, and a system prompt file.
Its environment names the listener, its token and the NATS server, so the server registers the session and connects to the bridge's inbox, and the session table, so the bridge's journal store writes each record to its row.
It also runs with `CLAUDE_CODE_RESUME_INTERRUPTED_TURN=0`, and the bridge's capture forwards its model calls to the provider.
The first bridge seeds the session and takes a baseline Send, and the fixture keeps the transcript then as the baseline.
The target is a person's Send marked `take_receipts`, whose content is a token that the provider's Bash tool call appends to an effects file outside the transcript, where a row needs a tool effect.
The fixture plays the plugin at the inbox: it sends the Send's line, reads its answer, opens a receipts connection, and acknowledges each settled line.
The claude-envoy server delivers nothing, since no Dispatch sends to the listener; a restart that hands over a frame the fixture did not send fails the row's setup.

Before each bridge starts, the launcher's keeper of the session runs, and it saves the transcript on its own clock while the bridge runs.
A kill waits until a save holds every complete line of the transcript and the journal's row holds every record the bridge committed, then is SIGKILL of the keeper, then of the bridge and of Claude Code where it still runs.
Before each new bridge starts, the fixture reaps Claude Code and confirms by its pid and process start that it is gone.
The new bridge starts in a fresh workspace: the old configuration directory goes into the evidence, a new one holds the launch's own files alone, and the keeper's restore brings back the transcript and the journal from their rows, which hold what a committed save held, and no unsynced record.
Where a row names another transcript or journal, the fixture writes it into the row first, as a save that held it would leave the row.
The launcher keeps no other file of the session, so where a row needs a subagent's file, the fixture places it after the restore, as a relaunch into the same pod keeps its disk; a read fault is placed there too.
The fixture decides no recovery itself: it reads the bridge's answers, the journal's committed records, the restart's log lines, the transcript, the model requests the provider got, and the effects file.

## The bridge each row runs on

Every row that needs no injected fault runs on `legion claude-bridge`: `healthy-replay`, `capture-off-provider`, `foreign-hook`, `failed-read-replay`, `failed-read-pending`, `failed-read-subagent`, `failed-read-subagent-agent`, `replay-crash`, the five `auxiliary-` rows of one answer, `auxiliary-rewrite`, `aux-first`, `taken-at-answer`, the four `reoffer-` rows, `stop-window`, `undecided-pass`, `running-turn`, `steady-traffic`, `stop-check-window`, `hooks-disabled-input`, the five `fold-` rows of a running turn's fold, the `settle-` rows, `lost-write-probe`, the `owned-` rows, `taken-unsaved`, `taken-unsaved-owed` and the two `stalled-take-` rows.
Claude Code's own stdout is not kept for these: the released bridge has no seam to copy it, so each row keeps the bridge's log lines of what that stdout said, the journal, the transcript and every model request.
A lost write is an outside fault on the released bridge: the transcript's path is swapped, atomically, for a symbolic link to a copy of the file on a filled `/dev/shm`, so each batch Claude Code opens the path for fails with ENOSPC, as on a full disk, while a reader of the path reads the copy; the path is swapped back after the turn.
The rest run on the test binary, each for a fault no release path reaches, or for Claude Code's own stdout:

- `unread-own` (`arm_pipe`, `snapshot_pipe`): the held reader keeps Claude Code's whole turn unread in the stdout pipe at the kill, as a hand-over record waiting for its sync holds the bridge's loop.

- `unsynced-effect` (`fail_evidence`, `hold_evidence`): the journal's syncs fail, then hang, for the records of the turn's rows alone while the capture's records are synced; no outside act fails one sync of the journal's file and not another.

- `native-read-failure` (`arm_pipe`): the held reader keeps the bridge from recording a take of the echo before the kill, while Claude Code's row of the Send exists.

- `fold-attachment` (`arm_pipe`): the held reader keeps the fold's lines unread, so the bridge records nothing of them before the kill.

- `background-response` (`arm_pipe`, `snapshot_pipe`): the held reader keeps the bridge from seeing Claude Code's own turn begin, so it hands the Send over while that turn waits for its model.

- `capture-off-managed` (`CF_MANAGED_DIR`): Claude Code reads managed settings from `/etc/claude-code`, which the build Job, running as uid 1000, cannot write; a guest with root reaches the fault on the released bridge.

- `abandoned-response-relaunch` and `abandoned-response-fresh` (`hold_response`, `release_response`): the sync of the answer's record must still be in flight when Claude Code exits, and a release bridge's sync ends long before any outside kill can be placed in it.

- `durable-take-loss`, `durable-take-unread`, `durable-take-unread-agent`, `durable-take-stalled` and `failed-read-take` (`arm_pipe`): the held reader stands for a hand-over record waiting for its sync while the reads of the transcript that take the frame from its row run.

- `surviving-descendant` (`arm_pipe`, `snapshot_pipe`) and `surviving-subagent` (`arm_pipe`): the held reader keeps the bridge from recording anything of the turn's lines while the turn runs.

- `refused-fold` (`arm_pipe`, `snapshot_pipe`) and `refused-fold-identical` (`arm_pipe`): the held reader keeps P1's lines and the drop unread, so the journal holds no record of them at the kill.

- `taken-before-answer` (`hold_after_take`): the bridge answers a take in the journal writer's pass that appended its record, so no outside act places a kill after the store holds the take and before the answer.

- `taken-incomplete-failed` (`fail_evidence_after_take`) and `taken-incomplete-held` (`hold_evidence_after_take`): the take's sync commits, then the next sync of the turn's records fails or is in flight at the kill, while the capture's records are synced; Claude Code shows its echo and its first answer line back to back, so no outside kill falls between the take's record and the output's.

- The start of an `owned-` row's `-interrupted` variant (`hold_repair`) and of its `-unanswered` variant (`fail_repair_store`): a start writes the repair's record within microseconds of its rows, before Claude Code starts, so no outside kill lands between them, and no outside act makes the session table keep that record and answer it with an error.

- `stop-check-send` (`CF_COPY_STDOUT`): the row asserts on each pin by the stopped step's result line, which only Claude Code's stdout holds; the helper keeps that stdout in `native.stdout` and the bridge reads it unheld, as a release bridge does.

Wherever the reader is held, a release bridge would read Claude Code's stdout at once and its journal's syncs would end at once, so no outside act keeps the bridge from acting on Claude Code's lines while they are written.
A held reader does not stop the bridge's reads of the transcript, which take a started frame from its row while its step is open, from its first model request on.
Where that take of the target committed before the kill, `unread-own`, `fold-attachment`, `surviving-descendant` and `surviving-subagent` restore the journal without the batch that holds it and every record after it, as a kill between the row's write and that batch's append leaves the store.

The control `answer-before-take` of `taken-at-answer` runs on the test binary (`hold_take`): its take record, written after its answer, must stay unwritten until the kill at that answer, and a release bridge's sync of it ends long before any outside kill can be placed in it.

## Rows

- `healthy-replay`: Claude Code is stopped with SIGSTOP before the hand-over, so the frame waits unread in its stdin, byte for byte the hand-over's line, and it sends no model request.
  The journal's row holds the capture's start before the hand-over and no model answer after it.
  With the transcript cut there, the restart hands the frame over once, its line byte-identical to the first; the transcript then holds one row of the Send, with its two blocks in order and the cut's leaf among its ancestors; the next model request holds each block once, and so does the request after a later Send; the tool effect runs once.

- `unread-own`: the bridge's reader is held before the hand-over, and Claude Code's whole turn, its echo, its answer and its result, waits unread in the stdout pipe at the kill, while the journal holds the capture's model answers after the hand-over.
  With the baseline transcript, the restart answers `undecided`, hands nothing over, and Claude Code writes no row.
  With the transcript as Claude Code left it, the restart takes the Send from its row: one settled line of the exact attempt, the redelivery answered taken, and no line again once the ack is durable.
  After another kill, no line is owed: the journal holds the client's durable ack of the settled line, so a redelivery is answered taken from the journal's take with no settled line, and nothing is handed over.

- `unsynced-effect`: the journal fails every sync that carries a take, output, failed-write or observed-row record, so the tool effect runs once while none of the turn's records is written and the live Send is answered `take_unrecorded`; then those syncs are held, so the kill comes with their write in the file and its sync in flight.
  The capture's model answers, one with a tool use, are committed, and the restore drops the rest.
  With the baseline transcript, the restart answers `undecided`, hands nothing over and the effect count stays 1; with the transcript as Claude Code left it, the restart takes the Send from its row and runs no tool.

- `native-read-failure`: Claude Code is stopped for the hand-over, every read of the transcript fails from then until the kill (a directory where a project's transcript file would be), and Claude Code, resumed, writes the Send's row while its model request waits at the provider.
  The read that request starts would take the Send from its row while its step is open, as in `durable-take-loss`, so the cut keeps the reads failing: the journal holds no take, no undecided mark and no model answer after the hand-over, and the cut would be replayed.
  The fault ends after the kill.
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

- `abandoned-response-relaunch` and `abandoned-response-fresh`: Claude Code writes the Send's row and sends its model request; the helper holds the sync of the answer's first record, Claude Code is killed alone and reaped, and the sync then commits.
  The bridge, stopping after Claude Code's exit, cancels that batch's store append, so the capture holds the answer and the record is in the journal's file alone; the transcript is restored without the Send.
  A restart reaches it by one of two paths.
  A relaunch into the same pod keeps the file, whose record the bridge's open sends to the store (`-relaunch`): the restart answers `undecided`, logs the model response of its capture after the hand-over as why, and hands nothing over.
  A new pod restores the journal from the store, which lacks the record (`-fresh`): the first answer after a hand-over reaches Claude Code only once its record is in the store, so this one never did, and the restart hands the Send over once more, its turn writes one row of it, and the abandoned answer is in no transcript.

- `foreign-hook`: the person's own settings install a `UserPromptSubmit` hook, which logs each run and, on the Send, waits until the kill, so Claude Code sends no model request.
  With the transcript cut there, the restart hands the frame over once with the same line, its hand-over record's reason names the settings file's hook, the bridge logs the hook's second run, the hook runs again, and the transcript holds one row of the Send.

- `durable-take-loss`: the bridge's reader is held, Claude Code writes the Send's row and its model request waits at the provider; the read that request starts, about 1 s after it, records the Send's take from its row while its step is open, since the bridge takes a started frame on its transcript row, and no undecided mark comes before that take.
  The held reader stands for a hand-over record that waits for its sync, during which the bridge acts on none of Claude Code's lines while bounds and reads go on; Claude Code writes a frame's echo only after the model's answer, so no take from an echo comes before every answer record.
  With the baseline transcript, the restart hands the frame over once more though the journal holds a take of it, writes no decided record, keeps the take's line as it was, and records no refusal or undecided mark after it; the transcript then holds one row with both blocks on the restored branch, and a second restart takes the Send and hands nothing over.

- `durable-take-unread`: `durable-take-loss`'s cut with every read of the transcript failing from the hand-over on (a directory where a project's transcript file would be), so no read decides the Send while its step is open and its 30 s bound marks it `undecided`.
  Its pass bound tells the Send's client that whether it arrived cannot be told, with an owed mark of the Send.
  The reads keep failing 5 s past the mark, past the read the last read before the bound left armed 1 s ahead, and nothing takes the Send meanwhile.
  Then the fault ends, with no later Send, and the read the bridge starts for that owed mark, on its own clock that backs off from 1 s, takes the Send from its row, after the mark: the bridge logs that read after the fault's end and before the take.
  Everything after the cut is `durable-take-loss`'s claim.

- `durable-take-unread-agent`: `durable-take-unread`'s cut on an agent's message, the line with no mark the plugin writes for a card, which no owed mark keeps once its bound passes.
  It is undecided at its bound, nothing takes it while the reads fail, and once they recover a read the bridge starts on its own clock takes it from its row; its delivery is answered taken once, and it is handed over and written to the transcript once.
  Its claims are of the cut alone: no restart's claim follows them.

- `durable-take-stalled`: `durable-take-loss`'s cut with the transcript's read stalled in its open (a FIFO where a project's transcript file would be) rather than failing: the bound marks the Send `undecided` while that read stalls, and once the FIFO is closed the stalled read, or the one queued behind it, takes the Send from its row, after the mark.
  Everything after the cut is `durable-take-loss`'s claim.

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
  The restart answers `undecided`; filler Sends then bring the journal's own rewrite, after 256 appends, which keeps only the model answer's first record after the hand-over; after another kill, the restart still answers `undecided`.

- `aux-first`: 20 Sends in one session, with Claude Code's nonessential traffic left on as a Legion launch leaves it.
  For each hand-over the row records the answers whose records come after it and before its turn's first model answer, which a healthy cut in that window finds: a model answer there, a title call or a path the capture does not know, bars the replay, and an auxiliary one does not.
  The row passes once each hand-over is classified; its facts give the counts.

- `taken-before-answer` and `taken-at-answer`: an agent's message whose body holds `<local-command-stdout>…</local-command-stdout>`, which Claude Code writes no echo of, is taken on its turn's result, which names it alone, after its turn reached the model.
  The bridge is killed once the journal's file and the session table hold the take and before the bridge answers (`-before-answer`), or at once when its answer reaches the fixture (`-at-answer`).
  The restart restores the journal the session table held and a transcript without the message's row.
  Before it replays or repairs anything of the message, it logs that it takes the message with its turn incomplete on the journal's take, answers its redelivery taken, hands nothing over, starts no turn, records the take decided with its row not found, and keeps the handover's exact line.

- `reoffer-hook-block`, `reoffer-hook-drop`, `reoffer-stop-cancel` and `reoffer-stop-prompt-check`: in one session, three times, Claude Code shows a sign that a frame left its queue unrun, a sign after which it never runs that line.
  A `UserPromptSubmit` hook of the person's own settings blocks a person's Send at its own turn's start (`-hook-block`), or drops it at a fold point of Claude Code's own turn for a finished background task, where it waited queued (`-hook-drop`).
  The Send reaches that queue as the next step of a Send whose turn runs a 5 s tool while the 3 s task ends, since a release bridge hands nothing over while it sees Claude Code's own turn run.
  In `-stop-cancel` the Send waits so, and a Stop's cancel and interrupt reach a Claude Code stopped with SIGSTOP, so the Stop answers `not_taken` at its 1 s bound and gives back what it took, and Claude Code, continued, drops the Send at the cancel.
  In `-stop-prompt-check` the person's hook holds an agent's message, and a Stop during the hook ends its turn before its prompt is checked, which Claude Code reports with a result that names it with no turn and a `prompt_check` error.
  The fixture plays the plugin: it reads and acknowledges each receipts line, a `rehand` line at once, and, as Envoy, delivers the line again after a not-taken answer or a `refused` line.
  Each time the frame goes to Claude Code once more under a row id of the bridge's own, announced on a `rehand` line first for a person's Send, and runs once: one transcript row, under that row id, and no row under the frame's own uuid; no model request holds the frame's text twice; its take answers the line's own id, naming the row for a person's Send and no row for an agent's message, whose row no client is told of; and the bridge writes nothing more of it.

- `stop-window`: person's Sends of plain text, of a `<local-command-stdout>` body and of a `<bash-stdout>` body, each stopped 0, 50 and 200 ms after its hand-over record, and one of each not stopped.
  One case runs with the transcript's reads working; for the rest a directory where a transcript file of the session would be makes every later read fail, so only Claude Code's stdout decides.
  Each decision is compared with the next model request, a later Send's, before any redelivery: a Send answered taken is in it once, with a take record of positive evidence, one transcript row of its uuid and one hand-over; one withdrawn, not taken or undecided is not in it; one not taken goes to Claude Code once more when it is delivered again, and the request after that holds it once.
  The row records each case's answers, the Stop's answer, the take records, the transcript's rows and queue rows of the Send, and the bridge's log lines of it, and lists each decision no stopped case reached as unrun.

- `undecided-pass`: a person's Send goes into the stdin of a Claude Code stopped with SIGSTOP, so it reports no state of it; a later Send 3 s after is answered `undecided` and kept unwritten until the earlier one's 30 s evidence bound, counted from its hand-over, ends, then goes past it, behind it in the stdin, 30 s after it, no earlier than that bound but for 10 ms of measurement error between the two hand-over records' times, and within 1 s of the bridge's own slack after it (the loop's turn on the bound's end and the later hand-over record's append), and the earlier one is handed over once only.
  Once Claude Code continues, the request that carries the later Send holds it once and the earlier one at most once, and the later Send gets its settled line.

- `running-turn`: a person's Send whose turn runs a 100 s tool; a later Send 3 s after is neither handed over nor refused for 70 s, past the 30 s bound and its pass; a Stop then stops the turn and the earlier Send is answered taken.
  The Stop withdraws the later Send, which waited in the bridge's queue, so it is never handed over and the next request holds the earlier Send once and the later one not; a later Send the Stop did not withdraw is handed over once the stopped turn ends, its request holding each Send once.

- `steady-traffic`: a person's Send every 1.5 s for 60 s, every fourth starting a 3 s background task; the provider answers in 1 s, and a turn Claude Code runs for its own finished task in 4 s, so Sends wait in Claude Code's queue while those turns' results, which name no Send, come first.
  No Send that Claude Code takes, by its own row, a fold or a row under a row id of the bridge's own, is answered not taken or refused on its receipts line; each is answered taken, at once or on its settled line; and none has two rows.
  The row needs one Send at least that waited while another turn's result came.

- `stop-check-window`: Stops timed from the prompt check, which on 2.1.310 and 2.1.311 comes about 5 s after a Send's hand-over: Claude Code leaves the Send in its queue that long, takes it out (the transcript's `dequeue` row), runs the `UserPromptSubmit` hooks on it and sends its model request some 35 ms later; it writes the `dequeue` row to the transcript some 100 ms after the time the row names.
  The provider takes 1 s over each model answer, as a model does, so a Stop after the check lands while Claude Code waits for it.
  First with Legion's hooks alone: a person's Send of plain text and of each tag-shaped body, stopped 0, 50 and 200 ms after the fixture sees the `dequeue` row, which lands each Stop after the check, and 300 ms after its model answer began, an answer that is a 3 s tool call, so the turn still runs; one case with the transcript's reads working, the rest with every read failing, so only Claude Code's stdout decides.
  Then, after a restart with a `UserPromptSubmit` hook of the person's own settings that records the moment it runs on a prompt and lasts 1.5 s on the case's input, and with the transcript's reads working, since with every read failing a Stop refuses an agent's message unwritten and decides nothing of it unless the stopped step's result names the message alone with the `prompt_check` error, agent's messages, lines with no mark, stopped 0, 50 and 200 ms after that hook began, so inside the check, and as it ends, and 300 ms after their answer began.
  Each decision is compared with the next model request as in `stop-window`, a fold of the input counted as well as its row, an agent's message left pending counted as undecided; and no input answered taken is handed over again within 30 s of its take.
  The row records each case's moments (the hand-over, the check seen, the model request, the answer's start, the Stop), its answers and the Stop's, and lists, for Sends and for agent's messages, each decision no stopped case reached as unrun.

- `stop-check-send`: `stop-check-window`'s person's hook, and a person's Send stopped as that hook begins on it, inside the prompt check, with every read failing; a later Send goes by the ordinary rules, handed over within 30 s of the first Send's answer while reads still fail, and answered taken, and the next model request is compared with the first Send's decision.
  The row reads the stopped step's result line from the copy of Claude Code's stdout (`native.stdout`), and what else it asserts on each pin follows from that line.
  Where the line names the Send alone in `user_message_uuids`, with `num_turns` 0 and the `prompt_check` error, the Send is not answered not taken, which would have Envoy deliver it again after the person's Stop; the Stop's settlement withdraws it on that result, with no read, and its answer names the Send, after the journal committed the Send's withdrawal; and the bridge never hands the Send over again, also when its line is delivered again, which is answered withdrawn.
  Where the line carries no `user_message_uuids`, nothing proves Claude Code did not take the Send, and a read that finds no row of it is absence, which proves no non-take: the Send is answered undecided at its bound, 30 s after its hand-over at the earliest; it is never shown withdrawn, by its answer, the Stop's answer, a refused receipts line or the journal, while every read fails or after the row takes the read fault away and a later Send's step reads the transcript; and the bridge hands it over once.
  A result line of any other shape fails the row.

- `hooks-disabled-input`: managed settings set `disableAllHooks`, so no hook runs, Legion's included; the build Job's account cannot write `/etc/claude-code`, so the setting reaches Claude Code through its own policy-tier flag, `--managed-settings`, and the bridge reads managed settings only for the capture's bypass, which `disableAllHooks` does not touch.
  `stop-window`'s cases with every read failing, a person's Send of plain text and of each tag-shaped body, not stopped and stopped 0, 50 and 200 ms after its hand-over record, each decision compared with the next model request; the transcript holds no row of a hook's run.

- `fold-running-tool`: a person's Send of plain text and of each tag-shaped body waits in Claude Code's queue behind its own turn for a finished background task, as in `reoffer-hook-drop`, and Claude Code folds it into that turn at the end of its first tool call; every read of the transcript fails.
  Each decision is compared with the next model request, where a fold reaches the model after Claude Code's words "The user sent a new message while you were working:".

- `fold-identical`: two person's Sends of the same words, each folded so into one of Claude Code's own turns in turn: each is decided on its own evidence, under its own fold row, and the request after both holds the words twice, once in each fold.

- `fold-plugin-prompt`: an agent's message, the line with no mark the plugin writes for a card, runs as a prompt of its own; then a person's Send of the same words is folded so: the Send is decided on its own evidence, and the request after it holds the words once as that prompt and once as the fold.

- `fold-task-notice`: a person's Send whose words are those of Claude Code's own notice of a background task that finished earlier, as its model got them, is folded so into its turn for another finished task: the Send is decided on its own evidence, and the request after it holds those words once as the native notice and once as the fold.

- `fold-refused-undecided`: a `UserPromptSubmit` hook of the person's own settings, not Legion's, drops the folded Send (the transcript's `dropped_by_hook` removal), with every read of the transcript failing, so only Claude Code's stdout tells, and it shows nothing of the Send: the Send is answered `undecided`, a later Send is answered taken, and its model request lacks the undecided one.
  The row is the refusing-hook fixture of an undecided fold; it shows no such fold in Legion's own launch.

- `settle-result-before-final`: a person's Send of each tag-shaped body, which Claude Code echoes not, with every read failing: its turn's result names it alone with one turn, and Claude Code writes its `completed` state after that result, as `testdata/e6-soak-310.jsonl` shows of 2.1.310.
  It is answered taken on that result, after its take's record and well before any 30 s bound, and nothing later, its `completed` state or 35 s with nothing more, changes the take; the next model request holds it once.

- `settle-final-no-result`: `fold-refused-undecided`'s cut, with every read failing: the folded Send the person's hook drops gets a final state, and no result names it, since its turn never ran and nothing more is sent.
  30 s after that final state the bridge answers the Send `undecided`, logging that no result named it within 30 s of its final state, and the next model request lacks it.
  A hook that answers `continue: false` is no such case: Claude Code echoes that Send with its started state, which takes it.

- `lost-write-probe`: each method of losing a write, the filled `/dev/shm` and `/dev/full`, holds the transcript's path while a Send's whole turn runs, with strace of the bridge as the witness, then a later Send.
  A method works where Claude Code's own threads' writes of the path failed, Claude Code lives on and the file holds no row of the Send; the later Send is taken by the same Claude Code.
  Under `/dev/full` every reader of the path reads zeros without end, so only `/dev/shm` is used by the rows below.

- `owned-turn-start`, `owned-unnamed-answer`, `owned-fold`, `owned-folds` and `owned-killed-turn`: the named test `a Legion-owned recovery record preserves a lost write through every consumer`, one fixture each.
  The lost write holds a Send's row, its answer's Bash call, the tool's result and the closing answer (`turn-start`); a Send whose closing answer names no message id (`unnamed-answer`); a Send folded as a `queued_command` attachment at a tool result of the turn Claude Code runs for its own finished background task, with the task's notice, the call, the result and the closing answer (`fold`); that fold beside a second task's notice folded at the same result (`folds`), since the released bridge hands one Send over at each turn's end; or the rows Claude Code writes as it resumes a turn a kill cut during its tool call, with the next Send's rows (`killed-turn`).
  The session goes on with a later Send, then a kill, the launcher's restore and the start's repair of the lost rows from the journal's observed rows.
  Claims: each lost row is back once, labelled as Legion's, under the uuid and with the content of Claude Code's failed write, an answer with the message id its line named and, where it named none, with a display id and no made-up one (`repair`); a repaired row whose parent the transcript holds rests on it (`branch`); the walk by parent from the later Send's row reaches the repaired rows, in order, with no cycle (`continuity`); each lost Send gets one settled line and none after its ack (`settled`); a probe Send's next model request carries the lost turn as the live session carried it, once, in order, with no made-up notice and no tool call twice (`resume`); the launcher's save holds each repaired row once (`save`); a later restart writes nothing again, hands nothing over, and the claims hold again (`later`).
  The row records each row of the failed write that Claude Code never shows on its stdout, which no source the repair reads keeps: a hook's error note, the token reminder, the turn's closing stop-hook summary and a cut turn's synthetic answer.
  Claude Code rests the later Send's row on that stop-hook summary, so the `continuity` walk steps past a missing parent only where Claude Code's own failed write, decoded from strace's buffer, shows it as one of those four kinds, and goes on from the parent that row names; any other missing parent ends the walk.
  Continuity is judged also through native resume and its next model request (`resume`).
  Each fixture has a `-interrupted` variant, whose start is killed while the sync of the repair's record is held and whose next start finishes the repair with each row once, and a `-unanswered` variant, whose session table keeps the repair's record, answers it with an error and refuses every append after it, so that start's capture cannot start and its Claude Code calls its model directly.

- `owned-late30`: the ordinary lost `turn-start`, with writes restored and 30 s elapsed after the lost turn ends before the later Send.
  The fixture checks the later row is at least 30 s after the last lost row, then uses the same kill, launcher restore and native resume.
  It requires one Legion gap row: a system/informational row at level info, `isMeta: false`, nonempty string content holding one short true sentence, and uuid5 under namespace `ac30e1cd-f0c8-4d4b-b17e-33c77f2ee981` of the later Send's uuid.
  The gap names the later Send's missing native parent, rests on the latest earlier row (first in file order on a tie), and is timed 1 ms before the later Send.
  The loader's walk steps from that Send to the gap and through every repaired row in order.
  The log names the gap once and `repair_done` includes its uuid.
  The next request holds every lost block once, in order, then the later Send, and none of the actual repaired gap row's text or Legion labels.
  A Legion last-prompt row is the final line only where the native checkpoint/descent rule would resume before the newest conversation row.

- `owned-persistent`: every append fails from the lost turn until the kill, with no restoration of the path while Claude Code lives.
  Only after SIGKILL does the fixture free the filled tmpfs and put back the original path, then the launcher restores the session before the repair runs.
  The evidence records that actual restored transcript and whether it has an older checkpoint followed by a native row whose parent no source keeps.
  The next request must hold every lost block once, in order.
  Gap rows appear only for qualifying surviving native rows whose nearest earlier row is more than 5 s away, and the leaf row appears only where the native leaf rule would resume before the repaired conversation.
  With no surviving later row the expected shape has neither gap nor Legion leaf.
  Both fixtures keep the launcher's save, second restart and second resumed-request comparisons.

- `owned-task-notice` and `owned-plugin-prompt`: a turn with no hand-over whose write is lost: Claude Code's own turn for a finished background task, or an agent's message sent through the Envoy listener.
  The bridge records no observed row of a turn with no hand-over, so the restart brings none of it back, and `owned-task-notice` fails, naming the rows the session lost.
  In a Legion launch the claude-envoy server writes an agent's message into the bridge's inbox, so the bridge hands it over and records it, and `owned-plugin-prompt` stops at its setup, naming that hand-over: only claude-envoy's mod in a session with no bridge inbox submits it as a prompt without `asUser`.

- `taken-incomplete-failed` and `taken-incomplete-held`:
  a person's Send whose answer calls Bash, the tool's result held so the turn never ends;
  the take's sync commits, then every later sync of the turn's records fails (`-failed`) or the first of them is in flight at the kill (`-held`), while the capture's records of the model's answers are synced.
  The tool runs once; the restart gets the journal the store held and the transcript from before the Send.
  It replays nothing and runs no tool again, takes the Send with its turn incomplete, on the capture's model response after the hand-over, and the offer of the Send again carries the report whose words, as Dispatch's `takenText` gives them, are "Taken by the session;
  the session stopped before this turn finished.
  The session may have started tools that Legion could not record.
  The restarted session's history does not hold this message."

- `taken-unsaved`: the Send's turn shows a Bash call and reaches its own result while every write of the turn to the transcript fails; the start after the kill writes the turn back from the journal's observed rows, and the restart takes the Send from that row, written once, and hands nothing over.

- `taken-unsaved-owed`: `taken-unsaved`'s turn, then the start's own write of the lost rows fails too, the restored transcript's path pointing at its copy on the filled `/dev/shm`, so the repair stays owed.
  The restart replays nothing and takes the Send with its turn incomplete, on the output record that names Bash;
  the report reads "Taken by the session; its transcript record was not saved.
  It may have started these tools: Bash.
  The restarted session's history does not hold this message."
  No fault of the journal's syncs builds this cut:
  the turn's observed rows go in the batch that carries its output record, so a fault that loses the rows loses the record that names Bash.

- `stalled-take-start` and `stalled-take-delta`: a person's Send whose model answer reaches Claude Code as far as its `message_start`, or through its first block's delta, and then stalls; Claude Code has written the Send's row by then and shows no line of it on stdout until the first block ends.
  The journal takes the Send within 1.5 s of the model request, while the answer still stalls: the row comes up to 64 ms after the request, the read the request starts can miss it, and the next comes one 1 s read gap later.
  The Send is answered taken, and once the answer goes on the transcript holds one row of it.

## Negative controls

Each control removes the rule under test inside its row, after the row's claim passed, and the row then requires the claim to fail with the bridge's own outcome.
An `owned-…-ctl-…` row is a control of its own: it runs its fixture with the control and passes once the control breaks the claim it names.

- `remove-producer-responses`, in `unsynced-effect`: the journal is restored without its response records, and the transcript to the baseline.
  The restart hands the frame over once more, Claude Code runs the tool again, and the claim fails on an effect count of 2.

- `remove-capture-start`, in `healthy-replay`: the journal is restored without `capture_start`, and the transcript to the cut.
  The restart leaves the attempt `undecided`, with no hand-over, no row and the effect count at 1, and the claim of one replay fails.

- `false-take-absent-context`, in `unsynced-effect`: the control binary, built with `controls/false-take-absent-context.patch`, takes an attempt in `recoverAttempt` whenever the restart's read succeeds.
  With the journal's row at the kill and the baseline transcript, it records the attempt decided taken though the transcript holds no row of it, and the claim of `undecided` fails.

- `remove-background-response`, in `background-response`: the journal is restored without the response records after the hand-over.
  The restart hands the frame over once more with the same line, and the claim of `undecided` fails.

- `transcript-never-takes`, in `unread-own`: a restart takes no attempt from a row of the restored transcript, so with the transcript as Claude Code left it the restart leaves the Send undecided, and the claim of a take from its row fails.

- `fold-unread`, in `fold-attachment`: a restart's read counts no `queued_command` attachment as a row of the input it names, so the restart leaves the folded Send undecided, and the claim of a take from the attachment fails.

- `replay-without-capture`, in `capture-off-managed` and `capture-off-provider`: a hand-over that names no capture bars nothing, so the restart hands the frame over and the claim of `undecided` fails.

- `remove-abandoned-response`, in `abandoned-response-relaunch`: the journal's file and row lose the response records after the hand-over; the restart hands the frame over once more.

- `false-take-absent-context`, in `abandoned-response-fresh`: the restart takes the Send while the restored transcript holds no row of it, and the claim of one hand-over fails.

- `hook-rerun-unrecorded`, in `foreign-hook`: the replay's hand-over record leaves out the hook's second run, and the claim on its reason fails.

- `take-bars-replay`, in `durable-take-loss`, `durable-take-unread` and `durable-take-stalled`: a take the journal holds bars every replay; the restart takes the Send with its turn incomplete and hands nothing over.

- `untold-owed-no-reread`, in `durable-take-unread`, after the second restart and before `take-bars-replay`, on a new Send after a restart into the second restart's session and a baseline turn: the owed mark of a Send its pass bound told nothing keeps no re-read of the transcript, so no read the bridge starts for it takes the Send once the reads recover, and the claim fails.
  It runs before `take-bars-replay` because that control's generation leaves a take whose row is lost, and the reads the bridge keeps up for it could take the new Send.
  The baseline turn comes first because the bridge hands a resumed Claude Code no frame until it answers the bridge's initialize request.

- `no-undecided-reread`, in `durable-take-unread-agent`, on another agent's message after a restart and a baseline turn: the bridge keeps no re-read of the transcript for an undecided frame, so no read takes the agent's message once the reads recover, and the claim fails.
  The patch removes that re-read, so it applies only to a bridge that has it.

- `failed-read-as-empty`, in `native-read-failure`, `failed-read-replay` and `failed-read-pending`: a restart decides on a failed read as on the files it read before the failure, and takes or hands the frame over while the read fails.

- `failed-read-decides-take`, in `failed-read-take`: a restart whose read fails decides the journal's take, and the later restart bars the replay on that decision.

- `every-subagent-row`, in both `failed-read-subagent` rows: every subagent row written after the hand-over counts, and the later restart leaves the frame undecided on the later turn's subagent file.

- `lost-replay-bars`, in `replay-crash`: an earlier replay bars every later one, and the restart after the lost replay hands nothing over.

- `own-row-only`, in `surviving-descendant`: the restart reads only the Send's own row and fold, and hands the frame over into a transcript that holds its descendants.

- `main-file-only`, in `surviving-subagent`: the restart reads only the main transcript file, and hands the frame over.

- `auxiliary-counted`, in the four auxiliary rows: the restart's witness counts an auxiliary answer's record as a model answer's, and leaves the frame `undecided`.

- `remove-model-answer`, in `auxiliary-model-answer`: the journal is restored without the model answer's records, and the restart hands the frame over.

- `first-response-kept`, in `auxiliary-rewrite`: the journal's rewrite keeps the first response record after a hand-over whatever its kind, so it keeps the token count's and drops the model answer's, and the restart after the rewrite hands the frame over.

- `output-takes`, in `refused-fold`: a restart takes an attempt after whose hand-over the journal holds output or a model answer, so the restart takes D2 from P1's output and the claim of one safe hand-over fails.

- `hook-removal-decides-nothing`, in `refused-fold`: a restart decides nothing on a hook's removal of a Send from Claude Code's queue, so it leaves D2 undecided on P1's output, hands nothing over, and the claim of one safe hand-over fails.

- `answer-before-take`, in `taken-before-answer` and `taken-at-answer`: the bridge answers a take before its record is durable; with that record's sync held, the kill comes at the answer, so the journal holds no take, the restart does not list the message taken, and the claim fails.

- `rehand-same-uuid`, in the four `reoffer-` rows, after a restart and one more sign: the bridge writes the frame again under the uuid Claude Code read, which Claude Code skips, so the frame never runs again and the claim of a row id of the bridge's own fails.

- `result-never-takes`, in `stop-window`, after a restart, with reads failing: a result that names a Send alone with a turn takes nothing, so a `<local-command-stdout>` Send that ran is not answered taken while the next model request holds it, and the comparison fails.

- `frame-bounds-one-second`, in `undecided-pass`, after a restart: a frame's evidence bound and pass bound are 1 s, so the later Send goes past the earlier one seconds after it, below the window, and the claim fails.

- `release-during-turn`, in `running-turn`, after a restart: the bridge hands a queued frame over while a turn runs, so the later Send goes to Claude Code during the running turn, and the claim of a wait for that turn fails.

- `foreign-result-ends-step`, in `steady-traffic`, after a restart: a result of another turn ends a queued Send's step, and the read after it answers a Send it finds no row of not taken; a Send that waited behind Claude Code's own turn is answered not taken and then taken by Claude Code, and the claim fails.

- `prompt-check-takes`, in `stop-check-window`, after a restart, with reads failing: a `prompt_check` result takes the input it names, so an agent's message stopped 50 ms into the person's hook is answered taken while the next model request lacks it, and the comparison fails.

- `result-never-takes`, in `hooks-disabled-input` and in `settle-result-before-final`, after a restart: a `<local-command-stdout>` Send taken on its result alone is not answered taken while the next model request holds it.

- `result-never-takes`, in the four `fold-` rows of a kept fold, after a restart, with one more fold: Claude Code echoes a fold with no started state, which takes nothing, and the result of the turn it was folded into names it alone with a turn; under the control that result takes nothing, so the fold is not answered taken while the next model request holds it.

- `absence-not-taken`, in `fold-refused-undecided`, after a restart, with one more dropped fold: a frame no evidence decides by its bound is answered not taken, and the claim of `undecided` fails.

- `final-waits-for-result`, in `settle-final-no-result`, after a restart: a frame with a final state waits for a result with no bound, so the dropped fold is not answered within 100 s, and the claim fails.

- `parents-from-order`, in `owned-turn-start-ctl-parents-from-order`, `owned-fold-ctl-parents-from-order` and `owned-folds-ctl-parents-from-order`: a lost row's parent is the row Claude Code showed before it, so a repaired row rests on that row though the transcript holds the parent Claude Code gave it, and the `branch` claim fails.
  It has no row on `owned-killed-turn`: on both pins, each repaired row of that fixture rested on the row Claude Code showed before it or on a row the repair wrote, so the control changes no parent there.

- `repair-as-new-leaf`, in `owned-turn-start-ctl-new-active-leaf`, `owned-fold-ctl-new-active-leaf`, `owned-folds-ctl-new-active-leaf` and `owned-killed-turn-ctl-new-active-leaf`: the repair rests its first row on the transcript's last row, so the walk by parent from the later Send's row comes round to it again and the probe's request carries the lost turn after the later Send, and the `continuity` and `resume` claims both fail.

- `false-native-id`, in `owned-unnamed-answer-ctl-false-native-id`: the repair gives an answer whose line named no message id one made from its display id, and the `repair` claim fails.
  It has no row on `owned-fold`, `owned-folds` or `owned-killed-turn`: on both pins, every answer those fixtures repaired named its message id (no repaired row got a `display_id`), so the control has no answer to give one.

- `duplicate-on-retry`, in `owned-turn-start-interrupted-ctl-duplicate-retry`, `owned-fold-interrupted-ctl-duplicate-retry`, `owned-folds-interrupted-ctl-duplicate-retry` and `owned-killed-turn-interrupted-ctl-duplicate-retry`: the repair writes every recorded row without reading the transcript for it, and the finishing start's `repair` claim fails.

- `owned-turn-start-ctl-keeper-old-transcript`: the later restart's restore brings back the transcript from before the repair and drops the journal's row, as a keeper that kept neither would, so the repaired rows are in no transcript and the `later` claim fails.

- `owned-turn-start-ctl-no-tool-result`: the later restart's transcript lacks the repaired tool result while the Send keeps its row; the start writes the result back, and the `later` claim of no second repair fails.

- `turn-ended-always`, in both `taken-incomplete-` rows: a report of a take with its turn incomplete says the turn reached its own result, so the words read that the transcript record was not saved, and the claim fails.

- `held-take-incomplete`, in `taken-unsaved`: a restart takes a taken Send with its turn incomplete even where the restored transcript holds its row, and the claim of a take from the row the start wrote back fails.

- `turn-ended-never`, in `taken-unsaved-owed`: a report of a take with its turn incomplete never says the turn reached its own result, so the words read that the session stopped before the turn finished, and the claim fails.

- The `stalled-take-` rows have no patch: a bridge that reads no transcript row of a started Send while its step is open takes it only at its echo, once the answer goes on, and fails them.

- `stop-check-send` has no patch either: on a native whose stopped step's result names the Send alone with no turn and the `prompt_check` error, a bridge that answers the Send not taken on that result fails the row, and so does one whose Stop waits for a read before it settles, which answers the Stop at its bound naming nothing and the Send `transcript_unread` at its own bound.
  On a native whose result carries no `user_message_uuids`, neither fault changes what the row sees.

- For the pre-gap-head control, run `owned-late30,owned-persistent` with the new fixture against the product before the gap writer.
  The driver must exit 1 on `owned-late30`'s behavioral assertions, not on a build or setup error.
  Then `fixture.ts --gap-head-results <evidence> --head <pre-gap-head>` checks each pin's actual failures: no gap row exists, and the next request lacks the lost blocks while keeping the later Send and its answer.
  For `owned-persistent` the checker records the restored shape: with the older-checkpoint/missing-parent shape the resumed-request comparison must fail; without that shape the row must pass and the checker reports no killed control.
  Copy only the fixture (`claude-crash-recovery/*.ts`) and its driver, `claude-crash-recovery.sh`, from the combined head; the bridge and every other product file remain those of the pre-gap head.
  The driver builds and hashes its two helpers as `_test.go` files in their packages (`claudebridge/crashfixture_test.go`, `launcher/crashkeeper_test.go`), but the pre-gap head keeps them only as `.go.txt` copies under `scripts/e2e/claude-crash-recovery/`: place those copies in their packages as `_test.go` files, never the combined head's, whose helpers the pre-gap product was never built with.

## Evidence and exit

The script prints its work directory, which holds the binaries, and keeps it.
The evidence directory holds `head.txt`, `tools.sha256` (the binaries, the natives, the fixture's files and the claude-envoy server), `envoy-listener.log`, `summary.txt` (each row's facts, from `claude-crash-recovery/summarize.ts`), and `native-<version>/` for each native.
That holds `inputs.json` (every binary's SHA-256 and each row's bridge) and `summary.json`, and a directory per row with `result.json`, `timeline.jsonl` (every step, model request and answer, with monotonic and wall times), each generation's `g<n>.stderr`, `g<n>.seams/` (the keeper's log, and in a seam row the helper's log of each sync and pipe act and each committed image, and in `stop-check-send` `native.stdout`, Claude Code's stdout as the bridge read it) and `g<n>.config/` (the configuration directory at the kill), and the transcript snapshots.
`result.json` holds the outcome and the failing assertion; the row's bridge, `legion claude-bridge` or `bridge.test`, and for a seam row the seams and why no release path reaches its fault; the helper's seams it used; for each generation its binary, processes, capture, the launcher's restore (the files it restored and what was placed after it), the claude-envoy server under Claude Code and the listener's sessions, the restart lines and the journal at the kill; the row's facts; and each control's outcome.
The script prints one `PASS` or `FAIL` line for each row and native, with the row's bridge.
Exit 0 means every row passed under both natives, 1 means a row failed, and 2 means a prerequisite was refused or a build or fetch failed.
