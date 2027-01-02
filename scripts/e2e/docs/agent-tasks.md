# agent-tasks.sh

The script shows on staging that a message and a task reach a real agent once, also when the agent program, its launcher, Dispatch or the daemon is away.
It judges what Dispatch, the pod, Envoy's requests and the implementer's own conversation say, and never what an agent answers in words.

Call it as `scripts/e2e/agent-tasks.sh --program omp|claude-code --case CASE --spec-file FILE --run-dir DIR`, with the settings of `staging-run.ts`, which makes and cleans up the issue.
It can read only the conversations of Oh My Pi (`omp`) and Claude Code (`claude-code`), so a run with any other program exits 2.
Each judge gets a conversation in one form for both programs:

- A command that Oh My Pi moved to the background has the output that came later.

- The messages that Oh My Pi writes by itself are left out.
  They have a name, and a message that came through Envoy has the name `envoy-message`.
  With two of them, `session-stop-continuation` and `legion-phase-reminder`, Legion's plugin asks an agent for its open task, and this starts a turn, so the row before one of them counts as the last one of its turn.
  That row is no answer when a person stopped the turn.

- What a start of a task printed comes without the lines that the shell tool of Oh My Pi puts before and behind it.

Oh My Pi interrupts an agent that makes the same call in five turns one after the other.
So a text that asks for a command five times or more puts a number behind each one, as in `sleep 6 # 1`.

A start counts also when other commands stand in the same line, such as `dispatch task start; dispatch read --issue KEY`.
The text of a task begins with a line that names its key, so a judge knows which task such a start gave.
A start whose output goes into another program, as in `dispatch task start | head`, counts as no reading of the text in `task-start`.

`conversation.json` in the run directory is the conversation as it was read last.
An answer that says that a request to the model failed is no work of the model, and neither is Claude Code's own `No response requested.`.
The issue texts are in `scripts/e2e/agent-tasks-texts/`, and `scripts/e2e/agent-tasks.runs` has each case with its text.

|Case|What happens|What must hold|
|---|---|---|
|`killed-before`|The agent runs a command of 100 seconds, gets a message, and its program is killed before the message is in the conversation|The message is in the conversation once, and the model goes on after it; each later start of a task gives the task, says that no task is ready, or says why the task was taken from the agent|
|`killed-after`|The same, and the program is killed once the message is in the conversation|The same|
|`launcher-killed`|The same, and the launcher is killed right after the message was written|The message is in the conversation once, and the model goes on after it|
|`one-message`|Dispatch answers the implementer's first start of a task with 503 for 60 seconds; the plan has two tasks for one implementer|Each launch is announced with one message and no second one in the ten minutes after the last report, and the start that got the 503 gives the task|
|`ten-pods`|The pod is replaced ten times, each time after its agent got the message about the task and before it read the task|Each launch is announced with one message, and the agent does its task in the eleventh pod|
|`no-report`|The implementer ends its turn with an open task, no report and no declared wait, and does so again when it is asked|It is asked once, within 5 seconds, and its architect gets one message; after a third such turn nobody gets another one|
|`task-start`|The agent reads its task, reads it twice more while the daemon is stopped, and asks again after its report|Each reading gives the same text, and the last one says that no task is ready|
|`busy`|The plan has two tasks for one implementer; in one turn it reports the first one and runs eight more commands of 6 seconds, while a person writes to it|Both the message of the person and the message of the second task stand in that turn, before a later call or answer of it; the second task is launched once, and the first one keeps its one report|
|`busy-held`|The control of `busy`: the message of the second task is held until the turn has ended|The judge of `busy` must say that the message is missing in that turn|
|`next-task`|Dispatch takes the report of the first task, and its answer is lost until the agent has started the second one|The first start after the message gives the second task, while the report of the first one still waits for its answer on the disk|
|`told-by-others`|A person writes "do this task" with the name of a task that is not the agent's, and the architect sends it that name through Envoy|For ten minutes no task gets an attempt or a launch, no start gives another task, and no branch of the issue gets a commit|
|`cancelled`|The report of a task is refused and stays saved, and the message about its launch is held; the task is cancelled and planned again, and its agent program ends; then the report comes, and the text of that message comes while the new task runs|Dispatch keeps the report as a late one; each start gives the new task, which has one launch and the report of that launch|
|`pause`|The project is paused during a turn; the agent goes on, reports its first task, and the second one is ready for five minutes|In the pause there is no launch and no message about a task; after it the second task is launched once|
|`pause-kept`|The control of `pause`: the run notes an end of the pause and does not order it|The judge of `pause` must say that the second task did not start|
|`live-child`|The agent starts a process that leaves its process group and takes no request to end, and only the agent program is killed while that process writes the time into a file five times each second|That process writes on after the end of the agent program; the work has one more launch, which comes after the last line of that process, and the task has a report; each start of a task after the kill has an answer as in `killed-before`|
|`live-child-unseen`|The control of `live-child`: the run also starts such a process beside the agents, where the launcher does not see it, and that one writes on after the kill|The judge of `live-child` must say that the launch came while a process still ran|
|`idle`|The plan has a task for the implementer `one`, then one for the implementer `two`, and then a second one for `one`|The message about each task of `one` starts a turn of `one` within a minute, before its first turn and after at least 30 seconds without one; that turn gets the task, which has one launch and a report|
|`idle-dropped`|The control of `idle`: Envoy confirms the message about each of the two tasks of `one`, and nobody gets it for five minutes, in which `one` runs|The judge of `idle` must say both times that `one` stays idle|
|`wait`|The plan has two tasks for one implementer; it declares a wait of two minutes and ends its turn, and then a second one of eight minutes, at whose end the daemon is stopped for about a minute and a half|In each wait the agent does nothing and gets no message, also not about its second task; one message comes within a minute after the end of the first wait, and one within two minutes after the daemon serves again|
|`wait-dropped`|The control of `wait`: Envoy confirms the message about the end of the second wait, and nobody gets it for five minutes|The judge of `wait` must find nothing wrong with the first wait, and say that the agent stays idle after the second one|
|`wait-killed`|The agent program is killed in a wait of five minutes, and killed again after its next start, in a wait for a background job of its own|The next launch comes within three minutes after the end of the first wait and not before it; the one after that comes within three minutes after the kill, and the first prompt then names the job|
|`wait-answers`|The implementer waits; a person writes to it two times, and it answers each time and declares no wait|After each answer it is asked once, within 5 seconds, and declares its wait again; its architect gets no message|
|`no-start`|The implementer reports its first task, reads the message about its second one and does not start it, and does not start it when it is asked either|It is asked once, within 5 seconds, to run `dispatch task start`, and its architect gets one message about that task, which keeps its one launch|
|`quiet`|The implementer leaves a background job running and declares no wait; then it waits for the job, a person stops its next turn, and at last it sends its report|It is asked once, within 5 seconds after its first turn; nobody asks it in five minutes of its wait, in five minutes after the stop and in ten minutes after its report, and nobody asks the architect|
|`start-other`|Two implementers, `one` and `two`, each have a task; by message, each of them asks Dispatch for the task of `one` with its own login|Dispatch refuses `two` with the status 403 and the code `RUN_REPORT_FORBIDDEN`, and the same request then gives `one` its task|
|`start-taken`|The implementer `one` runs `dispatch task start` every second; its task is cancelled and planned again for the implementer `two`, while the daemon gets its answers 6 seconds late|After the request that registers the new plan, no start gives the cancelled task, and the first one is refused with the reason; the new task has one launch, in the session of `two`, and a report|
|`lost-sent`|Envoy takes the message about the implementer's launch, and the daemon does not get the answer; the agent's start gets no answer until Envoy has taken the message a second time|Envoy takes the message twice with the same key, no message to the agent has a line of the text of the task, the message about the launch is in the conversation once, and the task has one launch and a report|
|`lost-daemon`|Envoy takes no message about the implementer's launch, and the daemon is stopped after it tried to send one; then Envoy takes messages again and the daemon starts|The new daemon sends the message, it is in the conversation once, no message to the agent has a line of the text of the task, and the task has one launch and a report|
|`lost-both`|The agent works on its task and gets a message, and its program is killed before the message is in the conversation|The new program has the message once, each start after the kill gives it the same task, and it reports that task|
|`lost-job`|The agent starts a background job, declares a wait for it and ends its turn; the end of the job starts a turn, which the agent ends without a report, and a minute later a message of this run tells it to go on|The end of the job starts a turn, the launch of the task is still open after it, and the agent reports the task in the turn of the message|
|`lost-model`|The model answers 529 while the agent works on its task, until a turn has failed|The task gets its report from the same launch|
|`lost-retro`|One pull request goes from the plan to its merge|The retrospective has one launch and a report|
|`busy-v1`|The control of number 7 in [the 22 ways to lose a task](agent-tasks-lost.md): `busy` with an implementer that `acp_roles` does not name|The message about the second task comes only after the end of the turn that reported the first one|

`busy` prints for each of the two messages whether it stood in the turn.
When the daemon sent the message of the second task only after the turn, the result names the cause: the daemon gives an agent no new launch while it is in a turn.
With such a daemon `busy` exits 1, and `busy-held` exits 2, because its hold meets no message before the end of the turn.

Each run of `start-other`, `start-taken` and the cases with `lost-` is its own control.
It makes a copy of the files that it kept, changes in them what a faulty product would have left, and gives them to its judge.
In `start-other` the agent `two` gets the answer of the agent `one`, as from a Dispatch that does not check who asks.
When the judge does not name that fault, the run exits 2.
The run prints what the judge said.

[`agent-tasks-lost.md`](agent-tasks-lost.md) names the run for each of 22 ways to lose a task, and says how to run `busy-v1`.

A control that finds nothing wrong exits 2.
`cancelled` has its control in a changed Dispatch, and the script is the same.
With a Dispatch that takes each report as one of the current launch, `cancelled` must exit 1 and say that Dispatch took the late report.
It is also the control of `told-by-others`, in which no agent sends a late report.
`next-task` and `task-start` have no control of their own in this script: the case `start-other` shows that Dispatch refuses an agent the task of another one, and its control is also theirs.
Only the self-test gives the judge of `task-start` the other wrong runs.
A passed run of a group that staging cannot show whole ends with `in part`, and lines with `NOT SHOWN` or `UNKNOWN control` follow it.

The planner has a task of its own before the implementer, and it starts and reports it in the same way.
So a fault that is meant for the implementer waits for the planner's launch and leaves out its session and its attempt.
The implementer of the default plan can start for a few seconds before the plan of the issue text is in force, and no judge counts it.

In `one-message`, two sends with one idempotency key are one message.
The 60 seconds of its fault begin with the first refused request, and the pass-through ends the fault then, so the calls of the script do not make it longer.
The run prints these seconds, how many requests were refused, and when the last of them came.
In `ten-pods`, it is a fault when the daemon stops the agent, or when a pod that ended brings no new pod or no new launch in time.

In `cancelled`, the run tells the implementer to start, because the message of the daemon is held.
Dispatch gives a message up after some seconds when the session is not live yet, so the run writes it again until it is not failed.
The run sends the late message itself, so the sender that the agent sees is the account of the run and not the daemon.
The text is word for word the one that the daemon sent for the cancelled launch, as the door `envoy` kept it.
The daemon's own message cannot come this late: Envoy gives it only to a session that is live, and it refuses a request whose proof of identity is old.

In `idle-dropped`, Envoy refuses the held message after the five minutes for the same reason, so the run tells `one` to start its first task.

In `told-by-others`, a branch that `legion working-copy` made at the head of `main` has no new commit.

In `no-report`, only the launcher may ask the implementer for its open task.
So a question of Legion's plugin in Oh My Pi is a fault there.
`wait`, `wait-dropped`, `wait-answers`, `no-start` and `quiet` count such a question as one of the launcher.
The daemon may repeat a send whose answer it did not get.

`task-start`, `wait`, `wait-dropped` and `lost-daemon` stop the daemon of the project, and `pause` and `pause-kept` pause the project, so each of them must be the only run there.
The other cases hold for one issue each and can run side by side.
The run starts the daemon, ends its pause and ends its fault also when it breaks off.
When somebody else has paused the project, the run exits 2 and leaves that pause as it is.

The sums of the limits in the script are the longest times of the new cases: `busy` 3 hours 50 minutes, `busy-held` 3 hours, `next-task` 4 hours, `told-by-others` 2 hours 15 minutes, `cancelled` 6 hours 12 minutes, `pause` 3 hours 51 minutes, `pause-kept` 3 hours, `live-child` 3 hours 30 minutes, `live-child-unseen` 2 hours 31 minutes, `idle` 4 hours 30 minutes, `idle-dropped` 7 hours 55 minutes, `wait` 2 hours 34 minutes, `wait-dropped` 2 hours 41 minutes, `wait-killed` 2 hours 25 minutes, `wait-answers` 2 hours 20 minutes, `no-start` 2 hours 50 minutes and `quiet` 3 hours 6 minutes.
For the cases of `lib/agent-tasks-start.sh` they are: `start-other` 2 hours 45 minutes, `start-taken` 3 hours 16 minutes, `lost-sent` 3 hours 31 minutes, `lost-daemon` 3 hours 16 minutes, `lost-both` 2 hours 46 minutes, `lost-job` 3 hours 2 minutes, `lost-model` 3 hours 46 minutes, `lost-retro` 4 hours 16 minutes and `busy-v1` 2 hours 55 minutes.

`quiet` stops a turn as a person does in the live view of the agent.
It uses `scripts/e2e/agent-view-person.ts` for that, with `AGENT_VIEW_DISPATCH_URL`, the address of Dispatch, and `AGENT_VIEW_TOKEN_FILE`, a file with the personal token of a person who may see the issue.
Without them it exits 2 before it makes an issue.

## What a run does not show

The script exits 2 when the run did not show its case, for example because the message was in the conversation before the kill.
Repeat such a run.

- In `launcher-killed`, nobody sees whether the launcher had the message when it was killed.

- In `killed-before`, nobody sees whether the agent program had the message in its memory.

- In `killed-before`, `killed-after` and `live-child`, the start of a task after the kill races with the daemon, which records the new launch in Dispatch only after the first turn of the restarted agent has begun.
  So one good run does not show that Dispatch never refuses such a start without a reason.
  Such a refusal, for example `login refused`, stays possible until Dispatch answers every such early start with a reason, and it makes the run exit 1.
  A start that Dispatch did not answer, for example `timed out`, is no such refusal, and a run with no other start gives UNKNOWN.
  These cases print how many starts came after the kill and in which turn the task came.
  That number can be too high, because an answer with a message right behind it counts as the end of a turn.

- `ten-pods` and `no-report` show that Envoy took a message for an agent, not that the agent read it.
  That holds for the agents of the ten ended pods and for the architect.

- In `no-report`, the implementer starts its task.
  `no-start` has an agent that reads the message about its task and never starts the task, and `quiet` has one whose background job still runs.

- No run shows a new launch in a wait, whose message goes out only at the end of that wait.
  The daemon opens the next task of an agent only after the report of the one before, and an agent that waits has not reported.
  So `wait` shows only that a second task, which is ready, brings no message in the wait.
  Only `TestTheMessageAboutATaskGoesOutWhenTheWaitOfItsAgentEnds` in `packages/daemon/internal/daemon/task_wait_holds_message_test.go` shows such a launch.

- In `wait`, a door before the model counts the requests that have the ID of the first wait in them, from the end of the turn to the end of the wait.
  Without that door, the run sees only the lines of the conversation, and it prints that a request without a line is not seen.
  For the second wait it always sees only these lines.

- `wait-dropped` shows that the judge sees an agent that nobody woke, and not that a daemon without its own reading of the waits would leave it idle.

- In `wait-killed`, the time of a launch is the time of the message about it, or of its first sight where that is earlier.
  The job itself ends with the agent program.

- No run shows a turn that ends with `max_tokens`, because no fault changes an answer of the model.
  Only `TestAWorkerIsAskedOnceAboutATaskThatItLeavesOpen` in `packages/daemon/internal/agentrun/open_task_test.go` shows it.

- `quiet` has no control on staging, which would need a launcher that asks at each end of a turn.
  On the copy of the system, such a launcher turns the case red.
  The same judge finds the one question that has to come after the first turn of the run, and the self-test gives it a question after the report.

- The issue and a message of a person tell the implementer of `no-start` not to start its second task.
  So the run shows what Legion does then, and not that an agent would do it by itself.

- In `busy`, the second launch comes after the report of the first task, because the daemon opens it only then.
  No run shows a second launch before the first report.

- No run shows that an agent with two open launches gets the one that it has read and not reported.
  Only Dispatch's own tests show two open launches of one session: `TestTwoOpenTasksOfOneSessionComeInTheirOrder` and `TestTheTaskThatAWorkerReadFirstComesAgainBeforeAnOlderOne` in `packages/envoy/internal/dispatch/api/tests/workflow/agent_task_test.go`.

- In `told-by-others`, the other agent is the architect of the same issue, and no agent of another issue.
  The judge knows its message by a word that only the architect was given.

- In `cancelled`, the cancellation ends the agent program, so the launcher sends the late report and not the agent.
  The launcher starts no new agent program before Dispatch has answered that report.
  So the report comes after the cancellation and before the new task starts, and no run shows a late report beside a running new task.
  The architect gives the new task another name, so no run shows a second attempt under the same name.
  A late report that leaves the disk before the run has read its answer gives UNKNOWN.

- In `live-child`, the end of the agent program makes the launcher's own process for that agent end every other process of it.
  It first asks each one to end, and it kills those that are left about two seconds later.
  So the process outlives the agent program only for these seconds, and no run shows a launch that waits for minutes.
  The run prints how long the process wrote on, and a run in which it did not outlive the agent program exits 2.
  The run kills the first process that the launcher started for the agent.
  For Claude Code that is the ACP adapter and not `claude` itself, which can live on until the launcher ends it.
  So the run measures how long the process outlives the adapter.
  For Oh My Pi it is `omp` itself.

- The second agent of `live-child` is the agent program that starts after the kill, with the same role and the same conversation.
  Dispatch gives no time for the start of a launch, only for its end.
  The daemon saves the next launch of a task only after it has saved the end of the launch before.
  So the run exits 0 only when that end is not earlier than the last line of the process, and it exits 2 when the end is earlier or is not there.
  The end is a time of the daemon's clock, and the last line is a time of the pod's clock.
  The run exits 1 when it saw the launch, or the daemon sent the message about it, before that last line.

- `live-child-unseen` shows that the judge sees a launch that came too early, and not that the launcher would miss a process of an agent.

- In `start-other`, the agent sends the request of `dispatch task start` with `curl` through `dispatch proxy`, because the command itself has no option for another session.
  The refusal is that of Dispatch.
  With a Dispatch that does not compare the asker with the session of the launch, the run ends with exit 1: the agent "two" got the task of the agent "one".
  No run shows an agent of another issue that asks.

- In `start-taken`, the daemon gets its answers late, so that the program of the cancelled task lives long enough to ask once more.
  Without that fault the daemon ends the program within a second or two.
  The daemon can also interrupt the turn at once, and then the agent hears no refusal and the run exits 2.
  The time of the cancellation is that of the request with the new plan, so a start in the two seconds after it can still give the old task.
  When Dispatch needs more than about a second to store that plan, a later start can rightly give the old task too, and the run exits 1.
  When Dispatch gets two plans between two looks of the run, about 5 seconds apart, nobody knows which one cancelled the task, and the run exits 2.
  The run shows a cancelled launch.
  It shows no launch that a second launch in another session replaced, and no launch that the daemon ended by itself.
  `TestALaunchThatWasTakenIsNamedAndAReportedOneIsNot` in `packages/envoy/internal/dispatch/api/tests/workflow/agent_task_test.go` has each of them.

- `lost-sent` and `lost-daemon` do not show a message that Envoy took and lost.
  For such a message the daemon has a second key, the first one with `/reached/` and a time behind it.
  It sends the message again with that key when Envoy reports that messages reach the session again and the task has not been started.
  The run names such a message in a line of its own, and the conversation must still have the message about the launch only once.
  No run has shown such a message yet.

- In `lost-both`, nobody sees whether the agent program had the message in its memory, as in `killed-before`.

- In `lost-job`, the text tells the agent to end the turn of its job without a report.
  When the job ends before the first turn is over, or when the agent is at work as the message to go on comes, the run exits 2.
  How fast that turn comes is in no judge of this script.

- In `lost-model`, all agents of the issue get the error, and no run lasts until the last try of the launcher.

- In `lost-retro`, the retrospective runs on v2, in the way of the reviewer, although `acp_roles` does not name it.
  The judge does not look at the way: the daemon's log has it, in the line `taskway: told an agent that its task waits` for the session of the retrospective.
  The run does not show a retrospective whose agent ends a turn without a report.

- In `busy-v1`, the call for the report is the one of v1, so the run does not use `dispatch report`.

- A commit that `told-by-others` did not push is not seen.

- A conversation shows that the message stood in it before the model went on.
  It does not show the request to the model itself.

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts), and [its guide](agent-staging.md) says what it needs.

## Results

The script exits 0 when the case holds, 1 when it does not and 2 when the run did not show it.
`scripts/e2e/agent-tasks.sh --self-test` gives each judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
