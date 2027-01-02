# agent-mail.ts

[`agent-mail.ts`](../agent-mail.ts) shows that each message of Envoy reaches an agent once, on a [copy of the whole system](agent-system.md) with the real agent program and the real model.
It starts one copy for each program and each way of the messages:

```sh
bun scripts/e2e/agent-mail.ts run --binaries OUT --out DIR --program omp,claude,codex --mail listener,mailbox,moves
bun scripts/e2e/agent-mail.ts table DIR
bun scripts/e2e/agent-mail.ts --self-test
```

`--mail` takes the ways of `agent-system.ts --mail`.
`--only` takes the names of cases.
The last output is one table, and `rows.jsonl` in the directory of each copy holds its rows.

## Cases

The agent is the architect of one issue, whose text tells it to make no plan and to wait.
In each case three messages go to it: a person's comment that mentions its role, a person's message to its session, and another agent's message to its session.

|Case|What happens|PASS|
|---|---|---|
|`idle`|The messages come one by one to an agent without a turn|Each starts a turn and is in the conversation once|
|`busy`|The messages come while the agent runs a command|Each is in the conversation once, in the turn of the command|
|`stop`|A person stops the turn in which a command runs|The turn ends as cancelled, the command is gone, and the next message gets a turn|
|`stop` on Codex|The same for a command in the foreground and for one whose call has returned; then a person moves the issue to Backlog while a command runs|The turn ends as cancelled and no turn starts by itself. The command in the foreground ends and its call says so, or it lives on. The command in the background lives on, and its result reaches the model once. The move to Backlog ends a command within 10 s|
|`send`|The agent runs `envoy session send` to the session of the issue's planner|The message is in the planner's conversation once|
|`killed`|The messages come right after SIGKILL to `envoy-agent`|Each is in the conversation once|
|`pod`|The messages come after the deletion of the pod|Each is in the conversation of the next pod once|
|`server`|Envoy's NATS servers, its listener and the broker stop and start again, and messages are sent while they are away and right after|Each message that was taken is in the conversation once, and no refused one is there twice|
|`stopped`|A person moves the issue to Backlog, so the daemon stops its agents; the messages are sent then, and the issue goes back|Each is in the conversation of the next agent once|
|`move`|`envoy-admin session move` moves the session to its mailbox while others write to it|Each message from before, during and after the move is in the conversation once|

`move` runs with `--mail moves` alone, and the other cases run with the two other ways.

## Controls

A case is UNKNOWN when its control does not hold.

- The count gives 1 for words that the script says to the agent at Legion's launcher, without Envoy, 0 for words that nobody sent, and 2 for words that were said twice.

- A message that comes after the turn does not count as in the turn.

- A turn that nobody stopped does not count as stopped.

- The messages of `killed`, `pod`, `stopped` and `server` leave while the program, the pod or the servers are gone.

- A message that the script holds back counts as lost in `pod`, `stopped`, `server` and `move`.

- With `--mail mailbox`, the mailbox of the session holds messages, and with `--mail listener` it holds none.

## Limits

One set of three NATS servers carries the listener's way and the mailboxes.
A deployment can have a set for each.

In `move` the daemon names the servers of the mailboxes from the start, and the broker gives the session the listener's way.
An agent whose pod does not have those servers cannot move: `envoy-admin session move` refuses it.

`killed` needs `envoy-agent` beside the agent.
