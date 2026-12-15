# claude-bridge-redelivery.sh

- `claude-bridge-redelivery.sh`

  runs one build of `legion claude-bridge` and acts as Envoy and as the Legion inbox client around it.
  It checks that a delivery Claude Code wrote to its transcript with no `isReplay` echo is answered as taken and never reaches the session again, and that one Claude Code neither wrote nor echoed is still answered not taken and delivered again.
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
It watches each delivery for 30 s from its first send, which holds four of those redeliveries (five sends): their delays are 1, 2, 4 and 8 s, so the sends come at about 0, 1, 3, 7 and 15 s, and the next delay, 16 s, puts the send after them at about 31 s, past the window.
It records every user message the bridge writes to Claude Code and every answer in that time.

The fake Claude Code is the driver run as `fake-claude`.
For each user message but the seed's `/rename`, it appends a row of the message's own `uuid` (type `user`, role `user`) to the session's transcript under `CLAUDE_CONFIG_DIR`, in the layout the bridge's transcript reader reads, and then answers with an `init`, an assistant line and a `result`.
It writes no `isReplay` line, as Claude Code 2.1.310 writes none for a user message that holds `<local-command-stdout>` or `<bash-stdout>`.
With `--no-transcript` it also writes no transcript row.

- Case 1 delivers two messages through the fake, one whose body holds `<local-command-stdout>…</local-command-stdout>` and one whose body holds `<bash-stdout>…</bash-stdout>`.
  Each must be answered as taken, after the `result` of the step that carried it, and written to Claude Code once in its 30 s, with no echo.

- Case 2 delivers one message through the fake with `--no-transcript`.
  It must be answered "Claude Code ended the step without taking the delivery", and the bridge must write it to Claude Code again within its 30 s.

- Case 3 delivers case 1's two bodies to the pinned Claude Code, through its tap (`claude-bridge-stop-probe.ts tap`).
  The bridge runs a script in the case's directory that starts the tap, so the bridge's `--version` probe reads the pinned Claude Code's version, not Bun's, and `trace.jsonl` records that probe's answer too.
  Each must pass case 1's conditions, the bridge must have sent it with its UUID, Claude Code's transcript must hold a row of that UUID, and the bridge must log that its transcript reader found it.

The script prints the private evidence directory and keeps it on exit, then one `PASS` or `FAIL` line for each case.
`build-inputs.txt` records the binary, its sha256 and, for case 3, the Claude Code pin.
`evidence.json` records each case's verdict and reasons, and for each delivery its sends, its answers, each user message the bridge wrote with the UUID it carried, the echoes of it, and the transcript rows of it with their `uuid`, `type`, `role` and `isMeta`.
It also records each read of the transcript the bridge logged, with the bytes it read and how long it took.
Each case's directory holds `trace.jsonl` (the timestamped stream to and from Claude Code, the inbox lines, the bridge's log and each redelivery) and copies of the session's transcript.
Exit 0 means every case passed, 1 means a case failed, and 2 means a prerequisite was refused.
Keep the evidence out of the checkout.

## Negative control

Run the same command with a `legion` built at a commit before the bridge answered an unechoed delivery from the transcript.
There cases 1 and 3 fail: that bridge answers each delivery the step did not echo not taken, and the driver, as Envoy, delivers it again within the 30 s.
Case 2 passes there too, since a delivery in neither the echo nor the transcript is not taken on both.

Case 2's own control is a `legion` built from a head whose bridge answers taken every delivery a step did not echo, whatever the transcript holds (for example, one whose `answerUnechoed`, in `packages/daemon/internal/claudebridge/native_writes.go`, answers each such delivery taken).
There case 2 fails on both of its checks: the driver's check that the delivery's first answer is "Claude Code ended the step without taking the delivery" fails, since that bridge answers it taken, and so does its check that the bridge wrote the delivery to Claude Code at least twice, since the driver, as Envoy, delivers again only a delivery that was refused.
