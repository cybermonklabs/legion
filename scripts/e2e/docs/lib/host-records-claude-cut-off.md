# lib/host-records-claude-cut-off.ts

`cutOffTurns` is `handled/cut-off-turn` of the [relay proof](../host-records-relay.md), on Claude Code in a terminal.
A turn ends before the agent has answered anything, while a person's message and another agent's message wait in it.

## Sessions

Each way to end the turn has a session of its own:

- `stop`: a Stop from Dispatch.

- `escape`: Escape in the terminal.

- `close`: Ctrl-C until the terminal has ended, in a later turn of the session.

- `close-in-the-first-turn`: the same in the very first turn, whose first row has no row before it.

The schedule ends the turn only once the screen or the transcript shows both messages.
Then the session goes on: with a prompt after a Stop and after an Escape, and with a resume after a close.

## What must hold

- Each message is in a model request after the cut, and in the conversation that the session goes on with.
  That conversation is the newest row and each row before it by `parentUuid`, because Claude Code can store a row beside it.

- Each message is settled.

- After a restart, and after each message has come again, the conversation holds it at most two times.

- A person's message that the Stop took back, or whose outcome it calls not known, does not show.
  The note that tells the agent of a withdrawal quotes the message, so it does not count.

A host that takes a message for handled when its line is in the file loses a message here.

## Evidence

`cut-off.jsonl` in each session's directory holds what the Stop answered, and the rows of each message in the conversation and in the file.
