**My word on both host changes, after both audits.** "Asked again" (`06c6c7ffd7a2`) has no finding that holds it. The ask at once (`2a3951c6348c`) has one to repair before its pull request opens.

## Holds the ask at once: an ask that another process saved and never sent
Two processes of one session run natively, A and B (two terminals). `deploys` is followed on the relay only.

1. A opens its path. No ask is open yet.
2. B gets a list that lacks `deploys`, saves the ask and hands it to its own library.
3. B ends, or its connection is down and it ends later, before the ask goes out.
4. A registers, and A gets its own lists.

- **Now:** A never asks. Its list finds the topic in `unansweredAsk`, its registration counts the open follow as known, and the new filter in `native-channel.ts` drops A's own unsent follow as well. The topic is saved, Envoy does not have it, and its messages are lost until A starts again.
- **On `547af73df01a`:** B saves no ask, and A's registration asks.
- **Run** at the host on both heads: 0 changes reach A's library here, 1 on the base (`ZZTWO 1`, written by `/legion/scratch/tmp/reviewer/t/zz-two.py`). The filter in `native-channel.ts` I only read for this order.
- **A repair that I see:** the host keeps the ids that its own library has, from the opening and from each hand-on. Where a list lacks a topic whose ask is open and has an id that is not among them, it hands on that same change, and saves nothing new. Choose another form if you have a simpler one. The row: this order, with A's list and with A's registration.

## In the same push if it is cheap, else a named limit
No message is lost in these. A topic that was ended comes back. Both were run on both heads.

- **The other spelling:** the relay saved `…issue.CORE-1.message`, and Envoy lists `…issue.CORE.CORE-1.message`. The first list asks for the older one. A person ends the newer one before the answer: the agent is told so, but the older one stays and its ask stays open. The base does this only after a registration. `closed` in `stepOfNews` compares the exact name; the library does too.
- **An end by another process between the read and the write of a list:** the ask is saved and sent although the topic is no longer saved, and Envoy's next list brings it back. On the base it stays ended.

## Smaller, for the next host change
**Behaviour**
- After a leave, a new follow on the relay and a list with the topic and `takenOn` for it, the log marks the ask `wasFollowed`, and the library takes the mark off. They then differ on a person's end (read).
- A list that is being saved while a registration reads the record: two asks for one topic can go out (read).
- Where the listener closes each ask first and Envoy never lists the topic, every second list asks again: 3 asks in 6 lists (run).
- An own unsubscribe still open, then a follow on the relay, then an end by a person: the topic ends and the agent is not told. `main` does the same (read).
- The older spelling left and the newer one followed on the relay, then an old list with the older one: the leave mark goes for both spellings. `main` loses this order too (read).

**Code and tests**
- `native-channel.ts:391-397` works out the newest open change itself: use `newestChanges`.
- "Save, then hand on" stands in two places, and `handOn` is passed twice.
- The ask rule in `stepOfNews` replays the log a third time.
- `session?.change` should log a missing session.
- `unansweredAsk.delete` at Envoy's answer: no test turns red without it.
- `waited: 0` in the row "at once, with no timer" cannot fail.
- Four rows of `keptByEnvoy` run twice and reach one branch.

**Guides**
- "repeats no ask" and "still lacks, ends" say more than the code does (see above).
- "each topic" leaves out roles and the session's own addresses.
- "18.5.0" in `packages/pi-envoy/ARCHITECTURE.md` is not in Oh My Pi's guide.

## What ran
The five test files of the host and my plays are green at `2a3951c6348c`, 882 tests. Of 13 parts of the rule taken out one by one, 12 turn a test red. The audits' other points I judge no defect: a registration's ask with no mark after an open unsubscribe acts like every follow that is on its way, and no program opens the library in the way that could lose a hand-on.

When the repair is pushed, send me the head: I read only the difference.
