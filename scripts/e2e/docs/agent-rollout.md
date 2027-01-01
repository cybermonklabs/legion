# agent-rollout.sh

`agent-rollout.sh` shows that a project can give its agents to the launcher with the setting `acp_roles`, take them back, and give them again, with real agents on staging.
Run it once with `--roles all` and once with `--roles implementer`.
The script makes two issues with `staging-run.ts`.
One keeps an implementer busy with several long tasks that do not depend on each other, and the other has one short task after another.
Before each of the three moves it waits until an agent is in a turn, a task is ready and not started, and a report of the second issue waits for an answer of Dispatch that the script holds back.
Then it changes the setting, and the daemon starts again.
An agent changes its way only when it starts.
So after each move the script has each program that started before it ended between two turns, and the daemon starts it again when it has work.
At the end it puts back the `acp_roles` that it found.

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

- A report that was on the disk and is not there any more, while the pod lives, gets the answer `gone from the disk`.
  The script then asks Dispatch whether that report counts.

Only a role that runs Claude Code can move, so on a project whose other roles run Oh My Pi the call `roles all` fails before it writes, and the run prints UNKNOWN.

`agent-rollout.runs` has the run that staging makes, with the two texts in `agent-rollout-texts/`.
Every task of both issues is for one agent, `implementer`, because tasks for different agents run side by side and none of them waits.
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
`--control open-task` has the daemon forget the open tasks of the busy issue when it goes back, and the script prints that a task is lost.
`--control every-role`, with `--roles implementer`, gives every role to the launcher, and the script prints the agents that started in the wrong way.
`agent-rollout-staging.ts` can make neither: the first needs a write into the daemon's database, and the second needs a project whose every role runs Claude Code.
Each of these runs then ends as UNKNOWN.

`agent-rollout.sh --self-test` needs no deployment.
It gives the judge good runs and one run for each fault.
