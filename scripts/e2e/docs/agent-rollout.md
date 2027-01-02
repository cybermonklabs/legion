# agent-rollout.sh

`agent-rollout.sh` shows that a project can give its agents to the launcher with the setting `acp_roles`, take them back, and give them again, with real agents on staging.
Run it once with `--roles all`, once with `--roles implementer`, and once with `--roles implementer --old-pod FILE`.
The script makes two issues with `staging-run.ts`.
One keeps an implementer busy with several long tasks that do not depend on each other, and the other has one short task after another.
Before each of the three moves it waits until an agent is in a turn, a task is ready and not started, and a report of the second issue waits for an answer of Dispatch that the script holds back.
Then it changes the setting, and the daemon starts again.
An agent changes its way only when it starts.
So after each move the script has each program that started before it ended between two turns, and the daemon starts it again when it has work.
At the end it puts back the `acp_roles` that it found.
It does that also after INT, TERM or HUP, and before it reads and cleans up the two issues, because whoever stops a run may soon kill it.
It writes the setting at once, and waits at most two minutes for a daemon that serves with it.
When it does not see that, it prints at once which value `acp_roles` must have.

## A project that has old pods

With `--old-pod FILE` the script makes one issue and one move, with the steps that a project with old pods takes: the project is paused, the setting is written and the daemon starts again, the pod of the issue ends with its disk, and the project goes on.
Two agents of one role are in that pod, and both started in the older way.
The first did two tasks there and was told a word in one of them.
The second holds a task that is not done, in a declared wait, because a project ends its old pods only when no agent is in a turn.

After the move the first agent gets its next task, which asks for the word.
The word comes out of a command that the agent ran, so it stands in no task, no issue and no report.
The run holds when all of this is so:

- Each agent goes on in the launcher's way, in the conversation that it had: the same ID, the same first entry and more entries.

- Each of them takes its task with `dispatch task start`,
  and the first names the word.

- The second gets the task that it held once more,
  and one report of it counts.
  The task does not come again before the wait that the agent declared has ended.

The run is UNKNOWN when the word already stands in the workflow of Dispatch before the move, because the agent could read it there.
It does not show whether the agent looked the word up in its own stored conversation with a command.

Its control is `--control conversation`, which also deletes the stored conversations of the issue after its pod has ended.
The agents then have nothing to go on with, and the run must fail.
`--control open-task` is no control of this case: the end of the pod ends the open start too, and the daemon recovers from it.

## The result

The run fails, with exit 1, in each of these cases:

- A move stops an agent in its turn, or two programs of one agent live at once.

- An agent starts in a way that the setting does not name, or does not go on in its conversation.

- Nobody works on a task and no report of it counts, or a task is started or done twice.

- A report is lost, does not count, or counts twice.

- With fewer roles than all, an issue merges and agents of only one way worked on it.

- An agent got one message from both programs.

It prints UNKNOWN, with exit 2, when none of these was seen and the run did not show everything.
Some reasons are: one of the three moves was not made, the daemon did not read the new setting, an agent that was in a turn never started again, an idle agent still ran its program from before the move, a conversation or a record could not be read, or, with `--roles all`, one of the seven roles never started the new way.
It also prints UNKNOWN when it could not clean up staging after a good run.
Each reason is printed, also beside a fault.

A good run does not show three things, because what the script reads cannot tell them:

- A conversation lost its middle and then grew past its former length.
  The script compares the ID, the first entry and the number of entries.

- Dispatch acted twice on one report with one ID.

- A turn that began after one look was stopped before the next, in the same start of the agent.

After the last move the script compares two records of each agent that changed its way: the messages that the older program showed to it, and those that the launcher showed.
It prints how many messages are in both, with their IDs and without their text, and a good run has none.
One such message is possible at the start where a role changes its way, in either direction.
It happens when the older program ended after it showed the message and before Envoy heard of it.
The agent then reads the same text a second time, without a mark, and nothing is lost.

## The part of the deployment

What is special to a deployment is in one executable, `AGENT_ROLLOUT_SITE`: it reads and writes the setting, holds answers back, ends a program between two turns, and prints what Dispatch, the daemon and the pods say.
`agent-rollout.sh --help` lists its calls.
Without that setting the script uses [`agent-rollout-staging.ts`](../agent-rollout-staging.ts), which makes each call with [`agent-staging.ts`](agent-staging.md) and holds no call to the cluster of its own.
It needs the settings of `agent-staging.ts`.

What it adds to the readings of `agent-staging.ts` is this:

- It keeps each start that it saw in `seen.json`, beside the run, because the cluster has only the starts that live.
  A start that began and ended between two looks is not in it.
  A start whose conversation cannot be read now keeps the last one that was read.

- It gives each agent the name of its claim, `legion-<project>-<issue>-<slot>`, also in Dispatch's workflow.
  There an agent has only its name in the plan, such as `implementer`, which two issues can share.
  The slot is that name or a free place of the pod, such as `place-2`, so the session of the launch tells which claim it is.

- A report that was on the disk and is not there any more, while the pod lives, gets the answer `gone from the disk`.
  The script then asks Dispatch whether that report counts.

- Two programs of one start that live at the same time stay two in the reading, so that the script sees them.

Only a role that runs Oh My Pi or Claude Code can move.
Before the script makes anything, it asks for the roles of the run that do not, and prints UNKNOWN with their names.

`agent-rollout.runs` has the runs, with their texts in `agent-rollout-texts/`.
Every task of the busy issue and of the report issue is for one agent, `implementer`, because tasks for different agents run side by side and none of them waits.
The busy issue has six tasks and not four, because each move needs the end of one task.
When the script misses the time between two turns there, it must wait for the end of the next task.

Two things about staging must be true before a run, and the script cannot see them:

- Each pod of the agents comes from a release whose launcher sends the agents' reports to Dispatch itself.
  An older launcher cannot run an agent the new way.
  The script reads staging only through `AGENT_ROLLOUT_SITE`, which does not say the release of a pod, so it prints no count of older pods.
  `production-agents.py projects --sends-reports <release>` prints that count for each project, and [its page](production-agents.md) says how to find the release.

- The `dispatch` command in these pods has `dispatch task start`, `dispatch report` and `dispatch declare-wait`.
  An agent that the launcher runs takes its task, reports and waits with them.

## Controls

Two controls must each make the run fail.
`--control open-task` has the daemon forget the open tasks of the busy issue when it goes back.
The daemon then starts the same attempt once more, so the script prints that the attempt was started more than once.
`--control every-role`, with `--roles implementer`, gives every role to the launcher, and the script prints the agents that started in the wrong way.
The check `c-rollout` of INFRA-8609 counts as passed only after both controls have run and made the run fail.

`--control every-role` needs a project whose every role runs Oh My Pi or Claude Code.
Until then the script prints UNKNOWN for it, with the roles that do not, and makes no issue.

`--control open-task` needs a login for the daemon's database, `AGENT_STAGING_DATABASE` of [`agent-staging.ts`](agent-staging.md).
Without it that run ends as UNKNOWN at its second move.

`agent-rollout.sh --self-test` needs no deployment.
It gives the judge good runs and one run for each fault.
