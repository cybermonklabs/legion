# The 22 ways to lose a task

The tables below list 22 ways in which a task is lost, started twice or given to the wrong agent.
Each of them is a fault of the first way in which Legion gives work to its agents (v1).
This page names for each the run that shows that it does not happen on the second way (v2), and why that run shows it.

v1 is the way of a role that `acp_roles` does not name: the daemon puts the whole text of a task into a turn, and it keeps a copy of the task of its own.
v2 is the way of a role that `acp_roles` names: a message only says that a launch of a task waits, and the agent gets the text from Dispatch with `dispatch task start`.

A name alone is a case of [`agent-tasks.sh`](agent-tasks.md).
Every other run has the name of its script before it: [`agent-report.sh`](agent-report.md), [`agent-stop.sh`](agent-stop.md) or [`agent-roles.sh`](agent-roles.md).
Each run is made for Oh My Pi and for Claude Code.

## A task was lost

|Number|What would go wrong|Run|Why that run shows it|
|---|---|---|---|
|1|The model refuses a turn, this news comes after the end of the turn, and the daemon has forgotten the task already|`lost-model`; for a restart of the daemon, the run `daemon-down` of `agent-roles.sh --case model-errors`|The model answers 529 until a turn of the task has failed. The task then gets its report from the same launch. In `model-errors` the launcher also tries again while the daemon is away|
|2|A turn ends well and without a report, and the task is forgotten|`lost-job`; also `no-report`|Two turns of the task end without a report. Dispatch still has the launch open after them, and it gets its report. In `no-report` the agent is asked for the report that it owes|
|3|An agent that owes a report gets no news, and it does not hear that its declared wait is over|`lost-job` for the news, `wait` for the end of the wait|The agent is idle and owes its report. A message then starts a turn, and the agent reports the same launch in that turn. When the launcher asks the agent for its report before that, the run says so. In `wait` the message about the end of the wait reaches such an agent|
|4|A new agent program has an unread message and an open task, and it hears of one of them only|`lost-both`|The program is killed when a message is under way and the task is open. The new program has the message once, gets the same task when it starts it again, and reports it|
|5|The daemon ends between the two writes that move a task, and the task is in no place or in two|`lost-daemon`; also `task-start`|Dispatch has the launch, no message about it went out, and the daemon is stopped. The next daemon sends the message once, and the task has one launch|
|6|A retrospective has no phase, and a rule that goes by the phase forgets it|`lost-retro`|After the merge the retrospective has one launch and a report. On v2 a message about its launch waits for its agent, and the launcher runs that agent. The judge does not look at the way|
|7|The daemon sends a task only to an idle agent, so no task enters a turn that runs|`busy`, and its control `busy-v1`|The message about the second task stands in the turn that reported the first one|
|8|All sends of a task have one key, so Envoy drops the message about a new start as a repeat|`ten-pods`|Each of the eleven launches has a message with a key of its own that Envoy took, and the agent of the eleventh pod gets the task|
|9|The program ends the turn of the task before its first request to the model, and the turn counts as the task's turn|None, see below||
|10|The program takes the text, and the agent never gets it|`killed-before`; also `lost-both`|The program is killed right after the message was sent to it, when the message is not in the conversation yet. Nobody sees whether the program had it. Afterwards the message is in the conversation once, and the model goes on after it|

## A task was started twice, or an old one was started

|Number|What would go wrong|Run|Why that run shows it|
|---|---|---|---|
|11|A late refusal brings back a task that a newer one has replaced|`cancelled`|The report of the cancelled launch gets its answer before the agent starts the new task. The old task gets no launch, and each start gives the new one|
|12|The refusal of the first try comes during the second try, and it counts for the second one|`lost-model`; also the run `daemon-down` of `agent-roles.sh --case model-errors`|The turn after the failed one works on, and its report counts for the one launch. The run does not count the tries of the launcher|
|13|Nobody knows whether a send arrived, so it goes out again and the agent gets the task twice|`lost-sent`|Envoy takes the message and its answer is lost. The daemon sends it again under the same key and Envoy takes it again, and the agent has one message and one launch|
|14|Two paths show the agent one task|`lost-sent`; also `one-message`, `task-start`|In `lost-sent` no line of the task's text stands in a message of Envoy or of the launcher to the agent. The run does not look at the messages that Oh My Pi writes into the conversation by itself. In `one-message` each launch has one message. In `task-start` each call of `dispatch task start` gives the same text|
|15|A newer task replaces a task between the question of the agent and its start|`start-taken`|The task is cancelled while its agent asks for it every second. After the request that registers the new plan, the start is refused with the reason and gives the old text no more|
|16|The report is there, and a late refusal or a restart starts the task again|`agent-report.sh --case lost-answer`, `agent-report.sh --case lost-disk-counted`|The answer to the report is lost, or the pod is lost after the report. Dispatch keeps one report, and no new launch starts while the run watches: two minutes in `lost-answer`, and the time of `AGENT_REPORT_HOLD` in `lost-disk-counted`|
|17|A stop takes the task out of one place and leaves it in another|`agent-stop.sh --case backlog`|A person moves the issue to Backlog. For ten minutes no agent starts on it|

## The wrong agent got a task, or a report ended the wrong task

|Number|What would go wrong|Run|Why that run shows it|
|---|---|---|---|
|18|Another session has the role that the message names, so it gets the task|`ten-pods`, `start-other`|Each message goes to the session of its launch. When another agent of the issue asks for that task with its own login, Dispatch refuses it|
|19|An answer reaches a program that was replaced|`lost-both`|The new program asks Dispatch itself, and the start gives the task of its own attempt and no other|
|20|A late report of an old task ends the new one|`cancelled`|The late report names the cancelled launch. The new task stays open until its own report|
|21|A turn that a background job starts counts as the turn of the task|`lost-job`|The end of the job starts a turn, and the agent ends it without a report. The launch stays open until the report|
|22|A plugin that is too old to act on the message gets it|None, see below||

## The code that took the place of the old one

Some of these faults were in code that v2 does not have.
This is the code in which the same loss could be today, and the run that would show it.

- Number 1 and number 12: v1 kept the task in the daemon and sent it again after a refusal, with a number for each send.
  On v2, the launcher tries a failed turn again itself, and the daemon sends nothing (`packages/daemon/internal/agentrun/turns.go` and `journal`).
  A loss there would leave `lost-model` without a report.

- Number 5 and number 17: v1 kept the task in two places of the daemon.
  On v2, only Dispatch has the task, and the daemon keeps the launch that it has opened (`packages/daemon/internal/daemon/task_launch.go`).
  A daemon that forgets that launch would leave `lost-daemon` without a message, and one that opens a second launch would fail there too.

- Number 8 and number 13: v1 had one key for each assignment.
  On v2, the key names the issue, the attempt and the launch (`packages/daemon/internal/daemon/taskway_notice.go`).
  Without the launch in the key, `ten-pods` fails, and with a new key for each send, `lost-sent` fails.
  The daemon uses a second key only when Envoy reports that messages reach the session again and the task has not been started, and the agent must have one message then too.

- Number 11: v1 had a late refusal that gave the task back.
  On v2, the answer to a late report only goes to the saved report on the disk of the pod (`packages/daemon/internal/agentrun/saved.go`).
  `cancelled` would show a start that gives the old task.

- Number 19: on v1 the daemon answered over a channel to the program.
  On v2, the answer is that of the HTTP request which the agent's own command sent, so it ends with the program.
  `lost-both` would show an agent that does not get its task.

- Number 21: on v1 the end of a turn ended the task.
  On v2, only a report, a cancellation or the end of the launch does that (`endsItself` and `judge` in `packages/daemon/internal/agentrun/open_task.go` only decide whether the agent is asked).
  `lost-job` would show a closed launch.

## What no run shows

- Number 9: no fault of [`agent-staging.ts`](agent-staging.md) makes an agent program end a turn without a request to the model.
  The code is the field `Unasked` of a turn in `packages/daemon/internal/agentrun/journal/journal.go`: such a turn is no work of the agent, so its message stays unread and gets another turn.
  Two of the daemon's own tests show a part of it, that such a turn brings no question about the task: `TestACommandThatAsksTheModelNothingAsksNothingAboutTheTask` and `TestAWorkerIsAskedOnlyAfterATurnThatShowsItsSilence`.
  They do not show that the message gets another turn.
  The nearest run is `killed-before`, in which the turn of a message ends with the program and not by it.

- Number 22: the programs of a run on v2 are all of one release, so no case here has a launcher that is too old.
  The launcher says in its first words to the daemon whether it can run an agent of v2, and with an older one the daemon gives the task in the way of v1 (`packages/daemon/internal/daemon/specs.go`).
  `agent-rollout.sh` changes the release under an agent that works.
  `busy-v1` shows an agent that gets its tasks in the way of v1.

- Number 6: a look at production has no phase either.
  The daemon opens no look at production any more, so no run has one.

- Number 2: a turn with an error of the model is in number 1, and a turn that a person stopped is in no run of this page.

## The control of number 7

In v1 a new task waits for the end of the turn.
`busy-v1` is the run of `busy` with such a daemon, and it holds only when the agent does **not** get its second task in the turn that reported the first one.
When the task comes in that turn, the run exits 2, because then `busy` would say nothing about v2.

The role `implementer` must not be in `acp_roles`, and the run exits 2 at once when it is there.
On a copy of the whole system, the settings are a file of the case:

```bash
bun scripts/e2e/agent-system.ts --binaries DIR --program omp --settings scripts/e2e/agent-tasks-texts/busy-v1.yaml -- \
  bash scripts/e2e/agent-tasks.sh --program omp --case busy-v1 --spec-file scripts/e2e/agent-tasks-texts/busy-v1.md --run-dir DIR
```

A list in that file takes the place of the list of the copy, so no role runs on v2 there.
On staging, `agent-staging.ts project roles set` writes the list, for a project in which nothing else runs.

`busy-v1` has a text of its own, because an agent on v1 reports with another call than `dispatch report`.
