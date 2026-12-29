# lib/host-records-line-stops-nothing.ts

`lineStopsNothing` is the `outage` schedule `line-stops-nothing` of the [relay proof](../host-records-relay.md), and `line-stops-nothing-by-bridge` for a Legion pane of Claude Code.
It counts the requests that reach the model while a session's records are silent for more than a minute and a message waits for them.
Each count is compared with the same turn or the same message without an outage, in the same session.

The proof's control holds each read of the records without an answer, so the schedule needs [a plugin whose steps can be held](../host-records-relay.md#a-plugin-whose-steps-can-be-held).
Oh My Pi's current build confirms no save, so its store can only be silent through the control patch that puts the test hook back.
The run shows that real Oh My Pi with the real line, but the outage itself is made by that hook.

## Steps

- **An idle agent:** a message comes while the records are silent, and the line comes more than a minute later.
  For 20 seconds after it, the model gets no request.
  Once the records answer, the line that they are back and the message come, and the model gets no more requests than for the message alone.

- **A working agent:** the model holds the first answer of a turn that calls a tool, the records fall silent, and the line comes while the turn is held.
  The turn then goes on to its end with as many requests as without the line, and none is cut off.
  The line stands once in the running turn or in the next one.

In both steps each of the two lines and the message shows once, and the message is not settled before the records answer.

In a Legion pane the line is a queued card, as every notice there.
So an idle session gets one request for it, and one for the other line together with the message; a working one may get one request more in its turn.
Codex reads a notice only at a tool call, so each turn of its agent here calls one.
On Oh My Pi the held turn calls its tool with a wrong argument, and on Claude Code it follows a topic that the session follows already: a call that saves something would wait for the records.

## Evidence

`line-stops-nothing.jsonl` holds the counts of each step, the turn in which the working agent read the line, and two times:

- `toldAfterMs`: from the first question to the silent records until the line's own time.

- `firstRefusalMs`: from the same question until the silence first counted as a refusal.
  The line says for how many seconds the store has not answered, and that number grows by five at each refusal, so the first one is this much before the line.
