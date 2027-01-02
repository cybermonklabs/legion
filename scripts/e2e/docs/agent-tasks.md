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
|`killed-before`|The agent runs a command of 100 seconds, gets a message, and its program is killed before the message is in the conversation|The message is in the conversation once, and the model goes on after it|
|`killed-after`|The same, and the program is killed once the message is in the conversation|The same|
|`launcher-killed`|The same, and the launcher is killed right after the message was written|The same|
|`one-message`|Dispatch answers the implementer's first start of a task with 503 for 60 seconds; the plan has two tasks for one implementer|Each launch is announced with one message and no second one in the ten minutes after the last report, and the start that got the 503 gives the task|
|`ten-pods`|The pod is replaced ten times, each time after its agent got the message about the task and before it read the task|Each launch is announced with one message, and the agent does its task in the eleventh pod|
|`no-report`|The implementer ends its turn with an open task, no report and no declared wait, and does so again when it is asked|It is asked once, within 5 seconds, and its architect gets one message; after a third such turn nobody gets another one|
|`task-start`|The agent reads its task, reads it twice more while the daemon is stopped, and asks again after its report|Each reading gives the same text, and the last one says that no task is ready|
|`busy`|The plan has two tasks for one implementer; in one turn it reports the first one and runs eight more commands of 6 seconds, while a person writes to it|Both the message of the person and the message of the second task stand in that turn, before a later call or answer of it; the second task is launched once, and the first one keeps its one report|
|`busy-held`|The control of `busy`: the message of the second task is held until the turn has ended|The judge of `busy` must say that the message is missing in that turn|
|`next-task`|Dispatch takes the report of the first task, and its answer is lost until the agent has started the second one|The first start after the message gives the second task, while the report of the first one still waits for its answer on the disk|
|`another-agent`|The first start of the implementer is held; the architect runs `dispatch task start` with its own login for the session of the implementer, and then the start of the implementer goes on|Dispatch answers the architect with status 403 and says that a session reads its own task alone; the launch of the implementer stays as it was, and the implementer then starts its task and reports it|
|`told-by-others`|A person writes "do this task" with the name of a task that is not the agent's, and the architect sends it that name through Envoy|For ten minutes no task gets an attempt or a launch, no start gives another task, and no branch of the issue gets a commit|
|`cancelled`|The report of a task is refused and stays saved, and the message about its launch is held; the task is cancelled and planned again, and its agent program ends; then the report comes, and the text of that message comes while the new task runs|Dispatch keeps the report as a late one; each start gives the new task, which has one launch and the report of that launch|
|`pause`|The project is paused during a turn; the agent goes on, reports its first task, and the second one is ready for five minutes|In the pause there is no launch and no message about a task; after it the second task is launched once|
|`pause-kept`|The control of `pause`: the run notes an end of the pause and does not order it|The judge of `pause` must say that the second task did not start|
|`live-child`|The agent starts a process that leaves its process group and takes no request to end, and only the agent program is killed while that process writes the time into a file five times each second|That process writes on after the end of the agent program; the work has one more launch, which comes after the last line of that process, and the task has a report|
|`live-child-unseen`|The control of `live-child`: the run also starts such a process beside the agents, where the launcher does not see it, and that one writes on after the kill|The judge of `live-child` must say that the launch came while a process still ran|
|`idle`|The plan has a task for the implementer `one`, then one for the implementer `two`, and then a second one for `one`|The message about each task of `one` starts a turn of `one` within a minute, before its first turn and after at least 30 seconds without one; that turn gets the task, which has one launch and a report|
|`idle-dropped`|The control of `idle`: Envoy confirms the message about each of the two tasks of `one`, and nobody gets it for five minutes, in which `one` runs|The judge of `idle` must say both times that `one` stays idle|
|`wait`|The plan has two tasks for one implementer; it declares a wait of two minutes and ends its turn, and then a second one of eight minutes, at whose end the daemon is stopped for about a minute and a half|In each wait the agent does nothing and gets no message, also not about its second task; one message comes within a minute after the end of the first wait, and one within two minutes after the daemon serves again|
|`wait-dropped`|The control of `wait`: Envoy confirms the message about the end of the second wait, and nobody gets it for five minutes|The judge of `wait` must find nothing wrong with the first wait, and say that the agent stays idle after the second one|
|`wait-killed`|The agent program is killed in a wait of five minutes, and killed again after its next start, in a wait for a background job of its own|The next launch comes within three minutes after the end of the first wait and not before it; the one after that comes within three minutes after the kill, and the first prompt then names the job|
|`wait-answers`|The implementer waits; a person writes to it two times, and it answers each time and declares no wait|After each answer it is asked once, within 5 seconds, and declares its wait again; its architect gets no message|
|`no-start`|The implementer reports its first task, reads the message about its second one and does not start it, and does not start it when it is asked either|It is asked once, within 5 seconds, to run `dispatch task start`, and its architect gets one message about that task, which keeps its one launch|
|`quiet`|The implementer leaves a background job running and declares no wait; then it waits for the job, a person stops its next turn, and at last it sends its report|It is asked once, within 5 seconds after its first turn; nobody asks it in five minutes of its wait, in five minutes after the stop and in ten minutes after its report, and nobody asks the architect|

`busy` prints for each of the two messages whether it stood in the turn.
When the daemon sent the message of the second task only after the turn, the result names the cause: the daemon gives an agent no new launch while it is in a turn.
With such a daemon `busy` exits 1, and `busy-held` exits 2, because its hold meets no message before the end of the turn.

A control that finds nothing wrong exits 2.
`another-agent` and `cancelled` have their control in a changed Dispatch, and the script is the same.
With a Dispatch that does not compare the login with the session, `another-agent` must exit 1 and say that another agent got the task.
With a Dispatch that takes each report as one of the current launch, `cancelled` must exit 1 and say that Dispatch took the late report.
The first is also the control of `next-task` and `busy`, and the second that of `told-by-others`, in which no agent sends a late report.
`task-start` has no control of its own: that an agent gets only its own task is shown by the one of `another-agent`, and only the self-test gives its judge the other wrong runs.
A passed run of a group that staging cannot show whole ends with `in part`, and lines with `NOT SHOWN` or `UNKNOWN control` follow it.

The planner has a task of its own before the implementer, and it starts and reports it in the same way.
So a fault that is meant for the implementer waits for the planner's launch and leaves out its session and its attempt.
The implementer of the default plan can start for a few seconds before the plan of the issue text is in force, and no judge counts it.

In `one-message`, two sends with one idempotency key are one message.
The 60 seconds of its fault begin with the first refused request, and the pass-through ends the fault then, so the calls of the script do not make it longer.
The run prints these seconds, how many requests were refused, and when the last of them came.
In `ten-pods`, it is a fault when the daemon stops the agent, or when a pod that ended brings no new pod or no new launch in time.

In `another-agent`, only the socket of the launcher is stood in: it names the session of the implementer to the command of the architect, and nothing else is changed.
The command does not print the words of Dispatch, so the pass-through keeps its status and its words.
A request that does not reach Dispatch makes the result unknown.

In `cancelled`, the run tells the implementer to start, because the message of the daemon is held.
Dispatch gives a message up after some seconds when the session is not live yet, so the run writes it again until it is not failed.
The run sends the late message itself, so the sender that the agent sees is the account of the run and not the daemon.
The text is word for word the one that the daemon sent for the cancelled launch, as the door `envoy` kept it.
The daemon's own message cannot come this late: Envoy gives it only to a session that is live, and it refuses a request whose proof of identity is old.

In `told-by-others`, a branch that `legion working-copy` made at the head of `main` has no new commit.

In `no-report`, only the launcher may ask the implementer for its open task.
So a question of Legion's plugin in Oh My Pi is a fault there.
`wait`, `wait-dropped`, `wait-answers`, `no-start` and `quiet` count such a question as one of the launcher.
The daemon may repeat a send whose answer it did not get.

`task-start`, `wait` and `wait-dropped` stop the daemon of the project, and `pause` and `pause-kept` pause the project, so each of them must be the only run there.
The other cases hold for one issue each and can run side by side.
The run starts the daemon, ends its pause and ends its fault also when it breaks off.
When somebody else has paused the project, the run exits 2 and leaves that pause as it is.

The sums of the limits in the script are the longest times of the new cases: `busy` 3 hours 50 minutes, `busy-held` 3 hours, `next-task` 4 hours, `another-agent` 3 hours 20 minutes, `told-by-others` 2 hours 15 minutes, `cancelled` 6 hours 12 minutes, `pause` 3 hours 51 minutes, `pause-kept` 3 hours, `live-child` 3 hours 30 minutes, `live-child-unseen` 2 hours 31 minutes, `idle` 4 hours 30 minutes, `idle-dropped` 6 hours 40 minutes, `wait` 2 hours 34 minutes, `wait-dropped` 2 hours 41 minutes, `wait-killed` 2 hours 25 minutes, `wait-answers` 2 hours 20 minutes, `no-start` 2 hours 50 minutes and `quiet` 3 hours 6 minutes.

`quiet` stops a turn as a person does in the live view of the agent.
It uses `scripts/e2e/agent-view-person.ts` for that, with `AGENT_VIEW_DISPATCH_URL`, the address of Dispatch, and `AGENT_VIEW_TOKEN_FILE`, a file with the personal token of a person who may see the issue.
Without them it exits 2 before it makes an issue.

## What a run does not show

The script exits 2 when the run did not show its case, for example because the message was in the conversation before the kill.
Repeat such a run.

- In `launcher-killed`, nobody sees whether the launcher had the message when it was killed.

- In `killed-before`, nobody sees whether the agent program had the message in its memory.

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

- The other agent in `another-agent` is the architect of the same issue.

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

- A commit that `told-by-others` did not push is not seen.

- A conversation shows that the message stood in it before the model went on.
  It does not show the request to the model itself.

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts), and [its guide](agent-staging.md) says what it needs.

## Results

The script exits 0 when the case holds, 1 when it does not and 2 when the run did not show it.
`scripts/e2e/agent-tasks.sh --self-test` gives each judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
