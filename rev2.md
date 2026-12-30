**Review of `988ba579`, second and last list.** It follows [the first list](https://github.com/cybermonklabs/legion/pull/14750#issuecomment-8145879944), and is sorted by the causes that the architect named on INFRA-8612. "Run" means that a test of mine fails at this head, and its control passes. "Read" means that I followed the code and ran nothing. Each point blocks the approval unless its heading says otherwise.

New tests, in `/legion/scratch/tmp/rev14750/zz/`: `zz_rev_codex` and `zz_rev_volume`. Both run in `packages/claude-envoy/tests/`.

### Cause 1: what counts as the same message

- **Managed Codex, a kept handoff (run: X2).** After a restart, the same attempt under another event id does not find it, so the agent gets the words and a card. The base looked by message. A card whose payload is shown as text also loses its `take` (`claude-record-delivery.ts:709`; read).
- **Codex, the upgrade (run: X4).** Today's release writes a managed queue run with a client id and no `take`. `legacyQueueRuns` skips such a run. The row then belongs to no message, and its frame waits for ever.
- **Codex, a quoted label (run: X3).** Where the hook's own record is lost, a message that quotes another message's label counts as that message, and the quoted one never shows.
- **Codex, a slow save (run: X6).** The 30 seconds for a queued message start before its run is saved. If the save waits longer than that, the row is not found, and the message shows again after a restart.
- **Claude Code, the terminal's store from today's release (read).** `user-turn-router.ts:755` takes a row by event id alone, and does not compare the words.

### Cause 2: the store's three states

- **A lost record on a kept volume (run: `zz_rev_volume`).** The launcher puts its placeholder back as a file with one empty line. Each start then reads "Initialized host record metadata is missing", and the session gets no mail.
- **The saved record can shrink (read).** A local record file that is shorter or different replaces the saved one whole (`launcher/claude.go:525-541`). Handled messages, commands and follows go with it.

### Cause 3: the effect before the record

- **A step that ended without saying whether it took the message (read).** R10: "the message then stays open until the process ends". The bridge answers "not taken" (`bridge.go`, `errNotTaken`), the client gives the frame back, and the message comes again as a card in the same process. `TestNativeUnnamedResultEndsStartedInputNotTaken` expects this.
- **Oh My Pi, commands (read; structure).** It decides and saves command states itself (`envoy.ts:2627, 3062, 3562, 4101`), beside the shared layer that Claude Code and Codex use. After the same kill, Claude Code runs an accepted command and Oh My Pi refuses it. **Fix:** pass `command` to the shared layer, and only read the old receipt.

### Cause 4, new: a Stop does not ask every place that can hold a message (read)

- **The plugin's own queue to the bridge.** After a reconnect, a message waits in `legion-inbox.ts` (`held`) until the bridge has named its abilities. The plugin already counts it as handed over. A Stop in that moment misses it, and the words go to Claude Code after the Stop.
- **A note that is already written.** `claude-record-delivery.ts:1016` reports an id as withdrawn when no save of it is under way. That is also true where nothing was saved.

**What has to hold:** a message has one owner at each moment. A Stop asks all owners, and says "not run" only after a save.

### Cause 5, new: who follows a topic is decided in several places

- **Oh My Pi, a role that moved away, while a subagent follows a topic (read).** The shared consumer still owes mail on the ended role topic. `envoy.ts` checks only the current follows, answers `done`, and the mail does not show.
- **Oh My Pi, the ended role topic goes too early (read).** `drained` in `consumer-delivery.ts` trusts that later mail has arrived. But the listener can give a message back and go on (`frameGiveBack`, `session_relay.go`). The topic is then removed, and that message is lost.
- **Follows of two processes** (group 9 of the first list).
- **The rule itself is written three times (structure):** `host/records.ts:886` (only tests read it), `claude-record-takeover.ts:385` and `pi-envoy/src/record-takeover.ts:347`.

**Fix:** one fold and one "is this mail for the main conversation?" in `host/`, used by all.

### On its own

- **A command whose result is not known (read).** `recorded-takes.ts` leaves it out after its final reply was posted, so the answers list names it for ever. `README.md:101-105` says that it counts.
- **The old delivery path (structure).** Codex cannot reach it, as far as I can trace (`codex-server.ts:1469`): delete it there. The architect lets it stay on Claude Code for the QA override. But 23 test files start the server without records, so they test the path that production does not take. Let them use records.

### Proof that is due and cannot fail, or is missing (read)

1. **The late Stop through the bridge** asserts nothing (`host-records-transitions.ts:186-216`). The run where the message still waits in Envoy does not exist.
2. **A new session on Claude Code** is a second host with an id of its own, not `/new` or `/clear` in the running one (`host-records-scenarios.ts:607-616`).
3. **An old pod that saves between the replacement's two reads** has no run in a pod.
4. **A Retry with an id and key of its own,** and one event to two sessions of one program, have no run on Claude Code or Codex.

### Due with the pin of Oh My Pi, not now (read)

A Stop during the read before the accept (`envoy.ts:4323`); more messages go to the harness while a card's save waits; a journal that is replaced under the same session id keeps the old writer.

### Smaller

- The save socket has no bound on requests and their total size, and `replaceContent` can panic on a file that is not UTF-8. The transcript could do that before too.
- A resume opens a second database connection while it holds the first (`launcher.go:892-910`).
- The keeper's confirmed prefix stays after a reconnect inside the same connection object.
- The description's 250 ms on Oh My Pi bounds the sign-off, not the saves.
- Codex: a rollout that is gone counts as "never shown" (run: X1).
- Codex: a queue run whose message was shown as a card later stays open, and can take the row of a later message with the same words (read). That message then shows once too often.
- `docs/kubernetes/selecting-the-store.md` still describes the old keeper.

**What I looked at and do not ask for:** a launcher of today's release that saves late (its own old behaviour), a Stop with an older plugin (today's bridge answers the same way there), and a Codex refusal during shutdown that is not saved. An earlier version of this comment listed that last one. The architect's decision on INFRA-8612 accepts it: with equal words, the oldest open run counts as shown.

