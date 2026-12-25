# claude-bridge-redelivery.sh

- `claude-bridge-redelivery.sh`

  runs one build of `legion claude-bridge` and acts as Envoy and as the Legion inbox client around it.
  It checks that a delivery Claude Code wrote to its transcript with no `isReplay` echo is answered as taken and never reaches the session again, and that one Claude Code neither wrote nor echoed stays undecided and owned, written once, until a `prompt_check` result names it, and is then not taken and written once more, under a row id of the bridge's own.
  It also checks that the line behind such an undecided line goes past it 30 s after the bridge left it undecided, and that the undecided line is then told that whether it arrived cannot be told and is never written again.
  Manual: a fake Claude Code of the driver's own for cases 1 and 2, the worker image's pinned Claude Code and a real model for case 3, and no daemon, no Envoy and no database.

Run from the checkout with bun, sha256sum, a writable, absolute `TMPDIR` short enough for the bridge's Unix socket, and a `legion` binary built from the commit under test.
Case 3 also needs bunx and a model key file (default `/var/run/model-gateway-key/key`, or set `CLAUDE_BRIDGE_REDELIVERY_MODEL_KEY_FILE`) and, for a gateway, `ANTHROPIC_BASE_URL`.
The key's value is not an argument or an evidence field.
The default model is `claude-haiku-4-5`; `CLAUDE_BRIDGE_REDELIVERY_MODEL` can name the same model on another route.

```bash
(cd packages/daemon && go build -o "$TMPDIR/legion-head" ./cmd/legion)
bash scripts/e2e/claude-bridge-redelivery.sh --legion "$TMPDIR/legion-head" --label head --cases 1,2,3
```

`--cases` defaults to `1,2`, the two cases that need no model.

The driver writes each delivery on one inbox connection, as the plugin's notifier does (`createInboxNotifier` in `packages/claude-envoy/src/legion-inbox.ts`), with an id and a native UUID that stay the same on every redelivery.
It reads the answers in the order it wrote the lines.
After each refusal it writes the same line again after the delay Envoy's listener asks the server for (`relayNakDelayFor` in `packages/envoy/cmd/listener/session_relay.go`): 1 s after a frame's first delivery, doubling with each delivery, up to 30 s.
A marked line, a person's Send as claude-envoy writes it (`message`, `take_receipts` and `rehand_uuid`), that the bridge answers `undecided` or `take_unrecorded` is held, as claude-envoy holds its frame, until a line of the receipts connection decides it: a `refused` line counts as the refusal, and a `settled` or `transcript_unread` line ends the hold.
It watches each delivery for 30 s from its first send, which holds four of those redeliveries (five sends): their delays are 1, 2, 4 and 8 s, so the sends come at about 0, 1, 3, 7 and 15 s, and the next delay, 16 s, puts the send after them at about 31 s, past the window.
It records every user message the bridge writes to Claude Code, every answer and every receipts line in that time.

The fake Claude Code is the driver run as `fake-claude`.
For each user message but the seed's `/rename`, it appends a row of the message's own `uuid` (type `user`, role `user`) to the session's transcript under `CLAUDE_CONFIG_DIR`, in the layout the bridge's transcript reader reads, and then answers with an `init`, an assistant line and a `result`.
It writes no `isReplay` line, as Claude Code 2.1.310 writes none for a user message that holds `<local-command-stdout>` or `<bash-stdout>`.
The first message of each text that holds `REDELIVERY-DROPPED-` gets no row: the fake dropped it, and it runs that text when it comes again under another UUID, as Claude Code runs a line again only under a UUID it has not read.
A file `prompt-check-<uuid>` that the driver leaves in the case's directory has the fake write the `result` Claude Code 2.1.310 writes of a line it refused at its prompt check: `user_message_uuids` holding that UUID alone, `num_turns` 0, and the `prompt_check` error.

- Case 1 delivers two messages through the fake, one whose body holds `<local-command-stdout>…</local-command-stdout>` and one whose body holds `<bash-stdout>…</bash-stdout>`.
  Each must be answered as taken, after the `result` of the step that carried it, and written to Claude Code once in its 30 s, with no echo.

- Case 2 runs the fake three times, and opens in each launch the receipts connection claude-envoy opens, reading `transcript_unread` and `rehand` lines; the driver acknowledges each line on it, as claude-envoy does.
  Each line goes once the bridge has answered the one before it, as claude-envoy writes lines, or 5 s after it, where the bridge leaves a line's request pending.
  The fake drops the first line of each launch.
  Five seconds after the last line's answer, or after its 5 s wait where none came, the driver has the fake write the `prompt_check` result that names that first line.

  The marked path, the first launch: a person's Send, marked, and then a second marked Send.
  Before the result, the first must be answered `undecided` once and written to Claude Code once, under its own UUID, with no echo and no transcript row of that UUID; the second must be answered `undecided` and not written, since the queue waits behind the first, for 30 s at most.
  After it, the bridge must send one `refused` line of the first that names the drop `prompt_check`: the not-taken answer of a line it has answered `undecided` already.
  The driver, as claude-envoy, rejects the frame on that line, and, as Envoy, delivers the same line again.
  The bridge must announce a row id of its own on one `rehand` line, which the driver acknowledges, write the redelivery once under that row id after it, and answer it taken under that row, by the answer's `row_uuid` or the `settled` line's.
  The second must be written once and taken.

  The unmarked path, the second launch: an agent's message, a line with no mark.
  Before the result it must get no answer, its request left pending, and be written to Claude Code once, under its own UUID, with no echo and no transcript row of that UUID.
  After it, it must be answered "Claude Code ended the step without taking the delivery" naming the drop `prompt_check`, and the driver, as Envoy, delivers it again.
  The bridge must write the redelivery once under a row id of its own, with no `rehand` line, and answer it taken.

  On both paths Claude Code's transcript must hold one row of the redelivery's row id.

  The bound path, the third launch: as the marked path, but the fake never names the first line, so nothing decides it, and the driver watches each line for 50 s from its first send.
  The first must be answered `undecided` once and written to Claude Code once, under its own UUID, with no transcript row of that UUID.
  It must then get one `transcript_unread` line, and no `settled` or `refused` line: with that line claude-envoy posts the cannot-tell reply and hands the frame over no more.
  Once that line comes, the driver, as Envoy, delivers the first line once more, which must be answered `undecided` and not written.
  The second must be answered `undecided` while it waits, written once, between 29 and 40 s after the first's `undecided` answer, since the queue waits behind the first for 30 s from when the bridge left it undecided, and taken.

- Case 3 delivers case 1's two bodies to the pinned Claude Code, through its tap (`claude-bridge-stop-probe.ts tap`).
  The bridge runs a script in the case's directory that starts the tap, so the bridge's `--version` probe reads the pinned Claude Code's version, not Bun's, and `trace.jsonl` records that probe's answer too.
  Each must be answered as taken, written to Claude Code once in its 30 s with no echo, and sent with its UUID, and Claude Code's transcript must hold exactly one row of that UUID.
  The bridge's journal must hold one take of it, on its own row or on a `result` that names it alone, and that take's `row`, which names the row a take rests on where that is not the delivery's own, must be absent or the delivery's UUID.
  Its answer may come before its step's `result`: Claude Code reports the frame started, so the bridge reads the transcript for its row while the step is open, about once a second, and takes the frame once a read finds that row, since a take's own evidence decides it whenever that evidence arrives and the step's end is only the latest the answer may come.
  The bridge may also take it on Claude Code's `result` that names it alone, before any read of the transcript finds that row.
  Either way the answer comes after that evidence.
  A take on its row is answered after the bridge's write of the delivery to Claude Code and no earlier than the row's own `timestamp` in the transcript: the driver's times and that `timestamp` read one clock to the millisecond, that of the machine the driver, the bridge and Claude Code run on.
  A take on a `result` is answered after Claude Code wrote a `result` whose `user_message_uuids` is exactly the delivery's UUID, by the order of the lines of `trace.jsonl`, since the answer can come in the same millisecond as that `result`.
  The journal rewrites itself after every 256 appends, dropping each record of a delivery settled for good, and nothing bounds the records a model's answers make, so a run can reach that rewrite.
  Where the journal holds no record of a delivery and its `seq` numbers skip some, the driver reads the delivery's takes from the bridge's log line `Envoy delivery <id> is taken: its <evidence>`, which names no row.
  The pin is the one `packages/daemon/docker/claude-code/package.json` names; to run case 3 on another release, change that pin in the checkout first.

The script prints the private evidence directory and keeps it on exit, then one `PASS` or `FAIL` line for each case.
`build-inputs.txt` records the binary, its sha256 and, for case 3, the Claude Code pin.
`evidence.json` records each case's verdict and reasons, and for each delivery its sends, its answers and the line of the first in `trace.jsonl`, the time and line of the first `result` that names it alone, each take of it the bridge's journal holds with its evidence and `row` (or, after a rewrite, each its log names, `takesFrom` saying which), its receipts lines, each user message the bridge wrote with the UUID it carried, the echoes of it, and the transcript rows of it with their `uuid`, `type`, `role`, `isMeta` and `timestamp`.
It also records each read of the transcript the bridge logged, with the bytes it read and how long it took; for case 2, the time the driver asked for the `prompt_check` result, the unmarked path's directory and reads under `agent…` fields, and the bound path's under `bound…` fields.
Each case's directory holds `trace.jsonl` (the timestamped stream to and from Claude Code, the inbox and receipts lines, the bridge's log and each redelivery) and copies of the session's transcript; case 2's unmarked path has its own directory, `case-2-agent`, and its bound path `case-2-bound`.
Exit 0 means every case passed, 1 means a case failed, and 2 means a prerequisite was refused.
Keep the evidence out of the checkout.

## Negative control

Run the same command with a `legion` built at a commit whose bridge does not read the transcript for a delivery its step did not echo.
There cases 1 and 3 fail: that bridge answers each delivery the step did not echo not taken, and the driver, as Envoy, delivers it again within the 30 s.

Case 2's control is a `legion` built from a head whose bridge answers errNotTaken a delivery that the read after its step does not find, though the row may still come (for example, one whose `answerUnechoed`, in `packages/daemon/internal/claudebridge/native_writes.go`, answers each such delivery not taken whether or not Claude Code dropped it for good).
There case 2 fails: on both paths the read after the dropped line's step answers it not taken before any `prompt_check` result, and the marked Send after it is written before that result.

The bound path's control is a `legion` built from a head whose queue waits behind an undecided line until the next start, rather than letting later lines go past it 30 s after the bridge left it undecided.
There case 2 fails: on the bound path the first line gets no `transcript_unread` line and the second is never written.

Case 3's journal clause's control is a `legion` built from a head whose bridge answers a delivery taken without recording its take (for example, one whose `answerTaken`, in `packages/daemon/internal/claudebridge/evidence.go`, answers every delivery at once).
There case 3 fails in a run whose journal never rewrites itself: each delivery is answered taken, but the bridge's journal holds no take of it.
After a rewrite the clause reads the take from the bridge's log line instead, which such a bridge may still print, so a run that reaches a rewrite can pass under this control.

Case 3's time tie's control is a `legion` built from a head whose bridge answers a delivery taken at its hand-over and records that take on its row (for example, one whose `handTo`, in `packages/daemon/internal/claudebridge/bridge.go`, takes each frame on its row as soon as it writes it).
There case 3 fails: each delivery is answered taken, with one take on its row, before the `timestamp` of its row in the transcript.
