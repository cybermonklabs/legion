# lib/host-records-claude-stop.ts

`stopUnechoed` is the `stop/stop-unechoed` schedule of the [relay proof](../host-records-relay.md).
It covers a Stop that comes after the bridge has written a person's message to Claude Code, and before Claude Code has echoed it.

The schedule stops the real Claude Code process with `SIGSTOP`, sends the message, waits until the bridge names its turn, and presses Stop on that turn.
It continues the process after 200, 700, 1,500, 2,500 and 6,000 ms, because the outcome can depend on how long Claude Code stays silent.
The rows and the model requests are read once the message has its outcome and the bridge reports no running turn, so that a late echo counts too.
The message may end as withdrawn, as shown or as not known, and for each of them:

- Dispatch tells the person that the message did not run exactly when the record says that it was withdrawn

- a message that the person was told did not run has no row, and no model request holds its words

- after a restart no message comes back by itself, and no later model request holds the words of a withdrawn one

The process is found by its executable and the run token in its environment, and exactly one must match.
The [transition helper](host-records-transitions.md) covers a Stop while the message is in the bridge's queue, in Envoy, or already running.
`unechoed.jsonl` holds the Stop's answer, the recorded outcome, the rows and the model requests of each delay.
