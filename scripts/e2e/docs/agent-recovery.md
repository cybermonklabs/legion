# agent-recovery.sh

The script shows on staging how a real agent goes on after a part of Legion was lost.
It judges what the pod, Dispatch, GitHub and the implementer's own conversation say, and never what an agent answers in words.

Call it as `scripts/e2e/agent-recovery.sh --program omp --case CASE --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
The program is `omp` or `claude-code`.
A run with any other program exits 2 and names that program, because nobody can read its conversation.
The issue texts are in `scripts/e2e/agent-recovery-texts/`, and [`agent-recovery.runs`](../agent-recovery.runs) has the arguments of each run, one run a line.
Each case holds for one issue, so the cases can run side by side.

With [`agent-restart.sh --case daemon-restart`](agent-restart.md) it covers the check `c-daemon-restart`.
These groups of that check have no script yet: a daemon that is down for an hour, a lost acknowledgement, and a process that is killed after each write.

## The cases

In `lost-disk` and `kept-disk` the implementer makes a commit, does not push it, and then runs one slow command ten times.
The fault begins during those commands.
Each one takes 45 seconds, because Oh My Pi moves a command to the background after 60 seconds and then goes on.

|Case|The fault|What the first request to the model must say|
|---|---|---|
|`lost-disk`|The pod is deleted without a grace period, and its disk goes with it|That the workspace is new, and that the commits that were not pushed are gone|
|`kept-disk`|The launcher is killed, and starts again in the same pod|Nothing of a new workspace|

In both, the agent must go on with the same task in the same conversation, and the conversation must still have each line that it had before the fault.
The agent goes on when it runs a command: an answer in words is not enough.
The first request is each message that came into the conversation after the fault and before the agent did something.
An agent that works before such a message fails the run.
Within 10 seconds of the fault it can still be the old program that works, so the run then exits 2.

The run exits 2 when the commit was not on the disk before the fault, when GitHub has it, or when nobody could read one of the two.
It also exits 2 when the disk of the new pod still has the commit in `lost-disk`, or the pod is another one in `kept-disk`: the disk was then not lost, or did not stay.

`suspended-pod` reads which runtime the daemon has.
The runtimes that run pods today never suspend one, so the case prints that and exits 3.
With the runtime `actors`, which can suspend a pod, it exits 2, because it cannot read a suspended pod yet.

## The control

When `lost-disk` or `kept-disk` holds, the script plants the fault of the case into the readings of that same run: the note about the new workspace is taken out, or put in.
The judge must name that fault, and the script prints `control ... red with the planted fault`.
When the judge does not name it, the run exits 2.
This shows that the judge reads the run's real conversation.
It does not show an agent that Legion started without the note: that needs a build of Legion that leaves it out.

## What it needs

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts); [its guide](agent-staging.md) says what that needs.
`gh` must be able to read the repository of the run: the script asks GitHub whether it has the commit.

## Results

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case or an observation is missing, and 3 when the project cannot show the case.
`scripts/e2e/agent-recovery.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
