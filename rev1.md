**Review of `988ba579`, first list: each fault below blocks the approval.** I sent it before my verdict, so that one new head can answer all of it. "Run" means that a test of mine fails at this head. "Read" means that I followed the code and ran nothing.

The tests are in this issue's pod, in `/legion/scratch/tmp/rev14750/zz/`. `zz_rev_claude` and `zz_rev_quiet` run in `packages/claude-envoy/tests/`, and `zz_rev_client` in `packages/envoy-client/src/host/`. More part reviews are in `../reports/`. I still check their other points, and send those that hold.

### 1. A pod that was replaced keeps its relay connection (read)

R8's design says: "the old pod's saves are refused. Its host then stops its transport." The keeper answers `stale-owner` (`claude-keeper.ts:155`), but `claude-host-records.ts` turns each answer that is not `ready` into `unavailable`. `claude-record-delivery.ts` then waits and tries again, as in an outage. **Fix:** keep "another pod owns this session" as an end of its own, and stop the registration and the relay on it.

### 2. A message shows while the save of the one before it fails (run: C3)

R2: "While the store does not answer … the host handles nothing." In `record-delivery.ts` only the delivery whose save failed waits. A second, unrelated message is shown meanwhile. **Fix:** one hold for the whole session, from the first failed save until the store answers.

### 3. After a crash, a repeat is judged by a stricter rule than in normal work

- **One mark over all keys (run: F4).** `card-correlation.ts` hashes every key of a message together. After a kill between the line and its record, the same event by its other route has another mark, and shows again. Codex uses the same mark.
- **The 72 hours start again (run: F5).** A recovered record takes the time of the recovery as the time the agent saw the message. A Retry at 73 hours is then hidden. All three hosts do this.
- **The same attempt shows again (run: C7).** A second attempt that is hidden at 71 hours leaves no record. The same attempt shows at 73 hours. R2 calls it "a repeat for as long as the record lasts".

**Fix:** search the lines by each key that can name a repeat, keep the line's own time, and record the attempt that was hidden.

### 4. One message can hide another

- **By event id alone in the terminal (run: F1).** `mod-writer.ts` remembers what it wrote by event id. Two senders' messages under one id give one line.
- **By a copy that shows to nobody (run: `zz_rev_quiet`, Claude Code; read: Oh My Pi).** A quiet event that comes first on an issue topic is recorded as handled. The session's own copy of it then never shows. At the base it shows.
- **By a payload that is the same (run: C6).** `frame-identity.ts` takes the payload as the words and leaves out the summary. "approve A" and "approve B" with one key and one payload count as one message.

### 5. The upgrade trusts what a line looks like, and drops a message that it could name

- **Typed words become a record (run: F3).** Text that starts with `envoy:` counts as a handled GitHub event, and hides the real one. Codex reads a person's input the same way.
- **A session named `github` (run: F3b)** takes the place of the real source.
- **A message with a structured payload (run: C5a)** gets no identity from its old line, so it can show again after the upgrade.

### 6. A kill between Dispatch's answer and our record (read)

- **Codex, a refused `/` command and a withdrawn post.** The attempt is saved, the outcome is not. At the restart `codex-user-turns.ts:107` answers nothing, and the message goes to the agent as a card. The person was told that nothing was sent.
- **Codex, a side question.** No record says that it started, so a fresh copy asks the model again.
- **Oh My Pi, an answered side question** comes back as a card (`showLateBtw`), and nothing asks Dispatch whether it was answered. At the base the event was recorded before the question ran.

**Fix:** record what is about to happen before it happens, or ask Dispatch before the message falls back to a card.

### 7. A Stop

- **An answer before the save (read).** On Claude Code the close path answers `done` as soon as the entry is marked withdrawn (`claude-record-delivery.ts:854`), and the save can still fail.
- **A refused read counts as "no Stop" (read).** `stop-told.ts` treats a 403 or 404 as an answer without a Stop, and the message can then show. Its own test expects this.

### 8. A kill in the first write of the journal file (run: F9)

It leaves an empty file, and the host then reads "unavailable" at every start. The session gets no mail again. **Fix:** write the first checkpoint whole and rename it, or rebuild it from the transcript where nothing was committed.

### 9. Follows of two processes of one session (run: F8)

Each save writes the whole list from the process's own memory, so the second save drops a follow that the first process saved. **Fix:** save each change, or merge under the lock.

### 10. The built package has no `host/frame-identity` (run: C9)

`package.json` exports `./dist/host/frame-identity.js`, and the build has no entry point for it.

### Smaller

- **A damaged loss key** (`relay-frame.ts:81`) makes the client answer `done` and drop the message. Our listener does not send one. Keep the message, and tell the loss without a key.


<!-- legion-key: 853196a48a1c7ce4 -->
