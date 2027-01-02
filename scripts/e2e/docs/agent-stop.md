# agent-stop.sh

- `agent-stop.sh`

  a person stops an issue, and its agents and their background work end (dispatch://INFRA-8609), in a pod or on a machine with tmux:
  two agents of the issue share a working copy, one writes the time to a file each second in a turn, and the other has left a job in a session of its own that writes to a second file.
  The script moves the issue to Backlog as the person.
  Neither file may get a line later than the limit, 10 seconds, no process of the issue may be left, and no agent may start on it for ten minutes.
  It takes a process for one of the issue's when its environment names the issue and a role, and one that it saw once until that process has ended.
  A process that hides its environment before the script sees it for the first time is not seen.
  It answers UNKNOWN, with exit 2, when a file does not grow before the stop, when it does not see the processes that write, or when it can no longer list them or follow the files and the pod is not gone.
  As a control with tmux, let the second agent be one of a role that `acp_roles` does not name: its job outlives the stop, and the script fails.

- `agent-stop.sh --issue KEY --turn FILE --job FILE [--pod NAME --namespace NAME --context NAME]`

  runs against a deployment that works on the issue already.
  `--turn` and `--job` name the two files.
  The person's own `dispatch` login moves the issue.

- `agent-stop.sh --program NAME --case CASE --spec-file FILE --run-dir DIR`

  runs on staging, as `scripts/e2e/agent-stop.runs` lists the runs, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue, and of [`agent-staging.ts`](agent-staging.md), which reads it and causes each fault.
  `FILE` is `agent-stop-texts/work.md`: its two implementers start the two writers themselves, in the roots of their working copies.
  The plan has a third task, for a reviewer, which never starts: Dispatch refuses a plan with an implementer's task that no task checks.
  `NAME` is what `agent-staging.ts read ISSUE agents` prints as the program: `omp`, `claude-code` or `codex`.
  The script waits until two implementers run that program, and finds the two files by the processes that write them.
  The text starts the writers as `/bin/sh` and `/usr/bin/setsid`, because Oh My Pi runs a plain `sh -c` inside its own process, where no list of processes shows it.
  `agent-stop-texts/work.model.json` has the same work as a list of steps for each agent, for a run with a scripted model.
  `STAGING_RUN_STOP_COMMAND` moves the issue to Backlog as the person, and `STAGING_RUN_BACK_COMMAND` moves it to Todo.
  Each is the absolute path of a program that takes `--issue KEY --expected-sequence N`.
  On a copy of the system, which `STAGING_RUN_TARGET=scratch` names, the script does that itself and needs neither command.
  The evidence is in `DIR/stop`.

- `--case backlog`, `--case one-task` and `--case one-task-control`

  At the end of the ten quiet minutes, Dispatch may hold no launch of a stopped task that it did not hold before the stop.
  An agent that started and ended again between two looks of the script leaves such a launch.

  In the case `backlog` the person moves the issue back after the ten quiet minutes.
  Then each of the two tasks must get one new attempt with one start, and no second one in the two minutes after that.
  No old attempt may be launched again.

  In the case `one-task` a comment asks the architect to cancel the task of the background job.
  The script counts from the last moment at which Dispatch still showed the task.
  From then on the same limit holds for the file of the job and for the processes of its agent, which it knows by the agent's own state directory in their environment.
  It reads that directory from the process that writes the file, because an agent of the plan can run under the name of a free place of the pod, such as `place-2`.
  No implementer but the other agent may start for ten minutes.
  After that the other agent must be the same process in the same conversation, and its file must still grow.
  The script does not read whether that agent is still in the same turn.

  The case `one-task-control` shows that this check can fail.
  The script first starts a third writer in the pod's container `roles`, outside the agents' namespaces, with the issue, a role and the state directory of the job's agent in its environment, where the stop cannot reach it.
  It must see the job's own writer too, so that the control never holds while the check is blind to the real agent.
  The check must then fail on that writer with `job wrote N seconds after the stop`, and only then the case holds.
  When the pod ended with the stop, so that the writer could not write on, the case is UNKNOWN.

- `--case daemon-down`, `back-while-down`, `pod-cut`, `envoy-cut`, `event-lost`, `control` and `late-stop`

  In these cases a fault stands while the person moves the issue.
  The pass-through of `agent-staging.ts` must have the door `nats`, and it records two times: when the daemon first had the stop, in an event or in an answer of Dispatch, and when its first bytes reached the pod on a new connection.
  From the later of the two on, each file may get one more line, and within 10 seconds no process of the issue is left.
  Where ten quiet minutes follow, Dispatch may hold no new launch at their end, as in `backlog`.

  | Case | What happens |
  |---|---|
  | `daemon-down` | The daemon is down when the person moves the issue. |
  | `back-while-down` | The issue moves to Backlog and back to Todo while the daemon is down. The old agents must end before a new one starts, and then the work starts once, as in `backlog`. |
  | `pod-cut` | The pod and the daemon cannot reach each other for 3 minutes. |
  | `envoy-cut` | The daemon cannot reach NATS for up to a minute. |
  | `event-lost` | The daemon gets no event of the issue for up to a minute, and the event of the stop never. Then a comment makes it read the issue. |

  In `envoy-cut` and `event-lost` the daemon can reach the pod all the time, so only the first of the two times counts.
  When the daemon finds the stop by a read of its own before the fault ends, the script counts from that read.
  When then no process of the issue is left, the script ends the fault at once.
  When the daemon does not hear of the stop within 10 minutes after the fault, the case fails.
  When the fault met nothing, or a file got no line in the 5 seconds before the daemon had the stop, the case is UNKNOWN.

  In `back-while-down` the script tells an old agent from a new one by its launch: its state directory and its generation.
  The old agents can have different generations, because an agent can start again before the case begins.
  Two looks can miss a new agent that runs beside an old one for a second or two, so the script also compares the times in Dispatch: each old launch must have its end before a new attempt starts.
  It prints how long after the move back the new attempts started, and sets no limit for it.

  The case `control` shows that the check of a stop can fail: the event is lost as in `event-lost`, and nothing follows, so the agents stay.
  Dispatch also answers the daemon with 503 when it asks about the issue, because the daemon would otherwise find the stop by a read of its own.
  The check of a plain stop must then fail on the file of the job, and only then the case holds.
  When the daemon had the stop after all, the case is UNKNOWN.

  In the case `late-stop` the event of the stop waits at the door while the person moves the issue back.
  The daemon finds the stop by itself, ends the old agents and starts new ones.
  Then the event goes on, and for two minutes both new agents must stay the same processes in the same conversations, and their files must grow.

  `daemon-down`, `back-while-down` and `envoy-cut` act on the daemon of the whole project, so each must be the only run in the project.

  No case runs with 905 connected agents.
  Nobody can plant from outside that the daemon does not compare the launches after a reconnection, so no control does it.
