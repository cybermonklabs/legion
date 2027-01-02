# agent-tasks.sh

The script shows on staging that a message and a task reach a real agent once, also when the agent program, its launcher, Dispatch or the daemon is away.
It judges what Dispatch, the pod, Envoy's requests and the implementer's own conversation say, and never what an agent answers in words.

Call it as `scripts/e2e/agent-tasks.sh --program claude-code --case CASE --spec-file FILE --run-dir DIR`, with the settings of `staging-run.ts`, which makes and cleans up the issue.
It can read only the conversations of Claude Code, so a run with any other program exits 2.
The issue texts are in `scripts/e2e/agent-tasks-texts/`, and `scripts/e2e/agent-tasks.runs` has each case with its text.

|Case|What happens|What must hold|
|---|---|---|
|`killed-before`|The agent runs a command of 100 seconds, gets a message, and its program is killed before the message is in the conversation|The message is in the conversation once, and the model goes on after it|
|`killed-after`|The same, and the program is killed once the message is in the conversation|The same|
|`launcher-killed`|The same, and the launcher is killed right after the message was written|The same|
|`one-message`|Dispatch answers the first start of a task with 503 for a minute; the plan has two tasks for one implementer|Each launch is announced with one message and no second one in the ten minutes after the last report, and the start that got the 503 gives the task|
|`ten-pods`|The pod is replaced ten times, each time after its agent got the message about the task and before it read the task|Each launch is announced with one message, and the agent does its task in the eleventh pod|
|`no-report`|The implementer ends its turn with an open task, no report and no declared wait, and does so again when it is asked|It is asked once, within 5 seconds, and its architect gets one message; after a third such turn nobody gets another one|
|`task-start`|The agent reads its task, reads it twice more while the daemon is stopped, and asks again after its report|Each reading gives the same text, and the last one says that no task is ready|

In `one-message`, two sends with one idempotency key are one message.
The daemon may repeat a send whose answer it did not get.

`task-start` stops the daemon of the project, so it must be the only run there.
The other cases hold for one issue each and can run side by side.
The run starts the daemon and ends its fault also when it breaks off.

## What a run does not show

The script exits 2 when the run did not show its case, for example because the message was in the conversation before the kill.
Repeat such a run.

- In `launcher-killed`, nobody sees whether the launcher had the message when it was killed.

- In `killed-before`, nobody sees whether the agent program had the message in its memory.

- `ten-pods` and `no-report` show that Envoy took a message for an agent, not that the agent read it.
  That holds for the agents of the ten ended pods and for the architect.

- In `no-report`, the implementer starts its task.
  No case shows an agent that reads the message about its task and never starts the task, or one whose background job still runs.

- A conversation shows that the message stood in it before the model went on.
  It does not show the request to the model itself.

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts), and [its guide](agent-staging.md) says what it needs.

## Results

The script exits 0 when the case holds, 1 when it does not and 2 when the run did not show it.
`scripts/e2e/agent-tasks.sh --self-test` gives each judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
