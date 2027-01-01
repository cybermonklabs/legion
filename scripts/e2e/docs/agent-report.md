# agent-report.sh

The script shows on staging that a report of a real agent arrives in Dispatch once, also when Dispatch does not answer or the agent program has died.
It judges what Dispatch, the pod and the implementer's own conversation say, and never what an agent answers in words.

Call it as `scripts/e2e/agent-report.sh --program claude-code --case CASE --spec-file FILE --run-dir DIR`, with the settings of `staging-run.ts`, which makes and cleans up the issue.
The script reads from the processes of the pod which program the implementer runs, and prints it.
It can read only the conversations of Claude Code, so a run with any other program exits 2 and names that program.
`FILE` must lead to one task of an implementer; for `replaced` it leads to a second task as well.

The issue texts are in `scripts/e2e/agent-report-texts/`: `refused.md` and `replaced.md` for the cases of those names, `work.md` for every other case.
The fault starts when the implementer has its task, because it reads the task from Dispatch.

**Two controls come first.**
The pass-through remembers which of them have passed since it started.
Until both have, every other case exits 2:

- `through` has no fault: the report arrives, and the pass-through has seen requests of the pod and of the daemon, and a report.

- `other` has the fault of `killed` for an issue that does not exist: the report of this issue arrives all the same.
  It shows that the fault goes by the issue that a request names.
  It does not show the address of a pod that changes to another issue.

**The cases.**
The launcher of the agent program sends each saved report to Dispatch itself; the daemon sends none.
"Away" means that no new request from the pod of the issue reaches Dispatch, and no report of the issue.
In each case but `refused`, Dispatch must count one report of the attempt, with the words, the commit and the pull request that the agent saved, and its receipt must not change afterwards.
Two minutes later no agent may have started again for work that Dispatch has a report of.
The plan has one task for the implementer, so a second attempt is an agent that started again too.

|Case|What happens after the agent saved its report|What must hold as well|
|---|---|---|
|`lost-answer`|Dispatch takes the report, and nobody gets its answer for 2 minutes|The report is sent again, and the receipt is that of the first send|
|`killed`|Away for 15 minutes, and the agent program is killed|No agent program runs at the end of that time, else the run shows nothing|
|`refused`|Away for 15 minutes, and Dispatch refuses the content|The worker hears once of each refused report, with the code and the text of Dispatch|
|`replaced`|Away for 15 minutes, and a planned replacement of the pod is due|The daemon holds the replacement because of the report, and replaces the pod after the answer|

No run checks what the architect hears of a refusal: that is a notice of Dispatch, which does not exist yet.

In `replaced` the plan makes the replacement due: its second task is for an agent that the pod has no place for, so the daemon opens an update round.
This is read in the daemon's code; no run on a cluster has shown it yet.
The daemon asks no agent, and replaces the pod when nothing holds it, without a limit of time.
The run reads in the daemon's log that the launcher of the implementer holds the pod for the answer to its report (`reportOwed`).
When the log does not say so at the end of the fault, the run shows nothing and exits 2.
When the pod is replaced before a reading saw the answer on the old pod, the run exits 2.
When the pod is still there 30 minutes after the answer, the case does not hold and the run exits 1.

`AGENT_REPORT_HOLD` changes the seconds, and the line `ok` of a case names them.
Each case holds for one issue, so the cases can run side by side.
The receipt in Dispatch is compared with the answer on the disk, and with what the report of that answer says, when a reading saw them: the launcher removes both when the agent no longer needs them.

## The fault

`AGENT_REPORT_FAULT` is the absolute path of [`agent-report-fault.ts`](../agent-report-fault.ts) on staging.
Its head says which request it matches how, and what it does not cut.
`agent-report-fault.ts serve` is a pass-through that runs in the namespace `legion` for the time of the slot, with `AGENT_REPORT_DISPATCH` as Dispatch's own address, `http://HOST:PORT` without a path.
It listens on the port of that address, or on 80.
Its pod has the label `app=agent-report-fault` and an image with `bun` and `kubectl`, and no second pod has that label.
For that time `dispatch_url` of the daemon, the Deployment `legion-infra-daemon`, names the Service of the pass-through, whose name ends in `.svc.cluster.local`.
It goes back at the end of the same operation, also when a case broke off.
The launcher sends a report to the address that the start of its run got from the daemon, so only an agent that started in the slot goes through the pass-through.
`DISPATCH_PROOF_ORIGINS` of Dispatch must name that address too, since the daemon signs the address that it calls.

Each run prints how many requests each rule of its case met, and how often a report came with the same key.
A case in which one of them met none exits 2.
When the pass-through cannot list the pods while a case runs, it refuses each request from the pod of a case or from an address that it does not know, such as the daemon's; the sender tries again.
The run ends its fault also when it breaks off.
When nobody could end it, the pass-through does after three hours.

It needs `STAGING_RUN_DISPATCH_BIN`, `STAGING_RUN_DISPATCH_URL` (past the pass-through) and `STAGING_RUN_BROKER_URL`, and from outside the cluster `AGENT_REPORT_CONTEXT`.
Its account needs, in the namespace `legion` only: get and list pods, `pods/exec` and `pods/log`, and get the daemon's Deployment.
The pass-through itself needs to list pods.

## Results

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case or an observation is missing, for example because no report was saved during the fault or no replacement was due.
`scripts/e2e/agent-report.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
