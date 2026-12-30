# lib/host-records-answers.ts

`runAnswers` proves what a host does with an answer that Dispatch does not take.
It runs the `handled` schedules `answer-not-taken`, `answer-waits` and `answer-behind-a-proxy`, and on Claude Code `answer-not-taken-by-bridge` and `answer-waits-by-bridge`, of the [relay proof](../host-records-relay.md) and the [pod proof](../host-records-pod-kind.md).

The caller supplies how a session of its host is opened: [Claude Code](host-records-claude-answers.md), [Oh My Pi](host-records-pi-answers.md) or [Codex](host-records-codex-answers.md).
Each session has its own [route to Dispatch](host-records-dispatch-gate.md), and gets either side questions or commands.
The sessions of one schedule run side by side, and the schedule names each one that failed.
In a pod two run at a time, and each ends before the next one starts, because a pod asks for a whole CPU.

A row counts as told when it holds the answer's text and names the message.
The answer's text is what the host first sent to Dispatch, so no schedule expects a wording of the product.

## `answer-not-taken`

Dispatch refuses the answer for good (`refuses`), or stores it and says only that the write landed (`may-have-stored`).
Each session gets four messages:

- For the first, the agent is told once, with the answer's text, and the message is recorded.
  A repeat before and after a restart changes nothing.

- For the second, the host is killed while Dispatch has the answer and has said nothing.
  The message then goes on as after any crash: it runs no second time, and the agent hears nothing of the answer.
  Of a command whose answer was refused, Dispatch gets one word that the result is not known, and nothing else.

- For the third, the process that writes the conversation is killed as soon as Envoy has the message's end, so right after the record.
  After the restart the agent must have been told once.
  A host that records before the notice is saved in the conversation loses the notice here.

- For the fourth, the host is held right before the message's record.
  The conversation holds the notice by then, and there is no record.
  The host is killed there and the message comes again, and the notice must not show a second time.

After each kill, Dispatch holds an answer that it stored alone.
Of a refused one it holds nothing, except that one word on a command that nobody recorded.

Codex queues a notice, so there its row can come after the record.
The third message then shows that the queue keeps it through the kill.

Claude Code from 2.1.326 on keeps a plugin's note back until the agent's next model request, so a notice to an idle session is not in the conversation yet.
There the schedule makes that request once the notice waits, and only then wants the message's end.
Such a session gets a fifth message: the host is killed while the notice is kept back.
After the restart the agent must be told once, and the message must not run again.

## `answer-waits` and `answer-behind-a-proxy`

The model or the command is held until the host has the message in hand.
The route then changes, and the answer is let go.
For twelve real minutes the route does one of these:

- `silent`: it answers nothing.

- `signed-out`: it answers `401`.

- `proxy-refuses`: the proxy that `HTTPS_PROXY` names answers `403` itself, and says that it sent nothing on.

- `tunnel-refused`: the same proxy refuses the tunnel, so no request leaves the host.

One minute in, three other sessions send one message each.
All three must show within 5 seconds and in order, while the answer still waits.
Claude Code and Oh My Pi need less than a second, and by then the host waits half a minute or more between two tries of the answer, so a host that holds the mail for the next try or for the end fails.
Codex gives each message a turn of its own, one after the other, so there the plugin must have handed all three to Codex within 5 seconds, and they must show within 45.
Claude Code behind the bridge gives each message a turn of its own too.
At each turn's end the plugin's `Stop` hook asks Dispatch for the person's open asks for up to 3 seconds, so there the three must show within three such waits and 5 seconds more.

Under `silent` the agent must hear nothing of the waiting answer.
A notice that the harness keeps back counts as heard from the moment the plugin wrote it.
Under the others it must hear nothing in the first ten minutes, and then once.
That notice must hold the answer's text, say why the answer waits, and say that it is sent by itself.

The route then opens.
Dispatch must hold the first answer that the host sent, once, with the outcome `ran` for a command.
Every try must have carried the same text, and the question or the command must have run once.

## Evidence

`answers.jsonl` in each session's directory holds the counts of each step, the notices, and the time until the first one.
