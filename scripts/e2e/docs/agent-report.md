# agent-report.sh

The script shows on staging that a report of a real agent arrives in Dispatch once, also when Dispatch does not answer or the agent program has died.
It judges what Dispatch, the pod and the implementer's own conversation say, and never what an agent answers in words.

Call it as `scripts/e2e/agent-report.sh --program claude-code|omp --case CASE [--control CONTROL] --spec-file FILE --run-dir DIR`, with the settings of `staging-run.ts`, which makes and cleans up the issue.
The script reads from the processes of the pod which program the implementer runs, and prints it.
It can read only the conversations of Claude Code and Oh My Pi (`omp`), so a run with any other program exits 2 and names that program.
When Oh My Pi moves a command to the background, its output comes later, in a message or as the result of its tool `wait`.
The script reads it there, and takes only the part of that command.
`agent-report.runs` has the lines of both programs, and a project can show only those whose `--program` is the program of its implementer, its two controls included.
`FILE` must lead to one task of an implementer.

The issue texts are in `scripts/e2e/agent-report-texts/`: `refused.md` and `replaced-waiting.md` for the cases of those names, `no-answer.md` for `no-answer-pull`, `waiting.md` for the cases whose names begin with `wait`, `work.md` for every other case.
The fault starts when the implementer has its task, because it reads the task from Dispatch.
In `refused` it starts when the implementer has also read the ask block in the issue: a plan cannot hold an ask block, so the task sends the agent to the issue for it.

**Two controls come first.**
Run them before every other case of a slot, and run no other case when one of them does not hold.

- `through` has no fault: the report arrives, and the pass-through has met requests of the pod and of the daemon, and a report.

- `other` has the fault of `killed` for an issue that does not exist: the report of this issue arrives all the same.
  It shows that the fault goes by the issue that a request names.
  It does not show the address of a pod that changes to another issue.

**The cases.**
The launcher of the agent program sends each saved report to Dispatch itself; the daemon sends none.
"Away" means that no new request from the pod of the issue reaches Dispatch, and no report of the issue.
In `lost-answer`, the three cases whose names begin with `killed`, and `replaced`, Dispatch must count one report of the attempt, with the words, the commit and the pull request that the agent saved, and its receipt must not change afterwards.
Two minutes later no agent may have started again for work that Dispatch has a report of.
The plan has one task for the implementer, so a second attempt is an agent that started again too.
A case begins with the implementer of that plan: the project's default steps can start another one before the architect has registered it (`read ISSUE work`).

|Case|What happens after the agent saved its report|What must hold as well|
|---|---|---|
|`lost-answer`|Dispatch takes the report, and nobody gets its answer for 2 minutes|The report is sent again, and the receipt is that of the first send|
|`killed`|Away for 15 minutes, and the agent program is killed|No agent program runs at the end of that time, else the run shows nothing|
|`killed-daemon-down`|The daemon stops, the agent program is killed, and 5 minutes later the fault ends|The report counts before the daemon starts again, so only the launcher can have sent it|
|`killed-launcher`|Away for 5 minutes, and the agent program and the launcher are killed|The launcher's container has started again in the same pod before the fault ends, else the run shows nothing|
|`refused`|Away for 15 minutes, and Dispatch refuses the content|The worker and the architect each hear once of each refused report, with the code and the text of Dispatch|
|`replaced`|Away, while a planned replacement of the pod is due for longer than `pod_update_grace_minutes`|The daemon holds the replacement because of the report, the pod is still the same one after that time, and the daemon replaces it after the answer|

In the `killed` cases, `refused` and `replaced`, a report that leaves the disk of its pod without an answer is lost, and the case does not hold.
With `--control unsaved`, `killed` shows that the script sees this.
When the agent program is dead, the run deletes the saved report from the disk (`do ISSUE lose-saved`), as if the agent had sent it without saving it first.
Then nobody can send it, and the run passes only when the judge says so.

In `refused` the first summary of the agent holds an ask block, which a report cannot hold: Dispatch refuses it with 400 `DECISION_BLOCK_IN_BODY` at every send.
A pull request that does not exist does not do for this case: Dispatch keeps such a report pending (503 `RUN_REPORT_PULL_IDENTITY_UNAVAILABLE`) and does not refuse it.
The architect hears of a refusal in a comment of Dispatch (`read ISSUE comments architect`), and Envoy must have taken it: its delivery is `sent`, or `queued` for an agent that does not run now.

**Who sends.**
Every case also judges each request with a report or a declared wait that reached Dispatch or the fault (`read ISSUE sent`): its sender, its launch and the run of the agent whose login it has.
A wait that an agent such as the architect declares outside a task names no attempt and no launch, so the run judges only its sender and its login.
Only the pod of the issue may send one.
Only the run that saved it may send it: two runs with one saved request, or one run with the requests of two launches, are a fault.
The pass-through does not see a send that goes past it, so each run also needs at least one report among the requests, and exits 2 without one.

- With `--control daemon-sends`, the pod of the daemon sends a copy of the saved report in `killed` (`do ISSUE copy-saved daemon`), and the run passes only when the judge names that pod.

- With `--control next-run-sends`, the next agent's run sends a copy of the late report in `late-report` (`do ISSUE copy-saved agent`), and the run passes only when the judge names it.

Both copies hold no valid login, so they cannot count.

**A late report.**
In `late-report` the agent saves its report while it is away, and then the agent program and its launcher are killed.
A launcher that lives tells nobody of the end of its agent while a report has no answer, so without the second kill no launch ends.
The run waits until the daemon says in its log that it keeps the launch open for that report, and then cuts the pod from the daemon (the door `daemon`).
The daemon waits 5 minutes for the launcher and then ends the launch in Dispatch.
The run then gives Dispatch back alone, and the saved report must get its answer within 10 minutes.
It gives the daemon back after that, since the launcher may leave an old report alone once the next agent runs.
Dispatch must have the saved report as `historical`, and one new launch of the same attempt must start.
Its agent must get the file of the late report with its task, and Dispatch must count one report, from that launch, with the same commit and the same pull request.
Another commit or pull request means that the agent did the work again.
When the launch does not end within 20 minutes, or the pod changes, the run exits 2.

In `replaced` the run gives the daemon the order of the project's controller to replace the pod (`do ISSUE replace-pod`), when the report is saved and has no answer.
A run that cannot give it exits 2.
The daemon then replaces the pod when nothing holds it, without a limit of time.
The run reads in the daemon's log that the launcher of the implementer holds the pod for the answer to its report (`reportOwed`).
The time counts from the first line that says that something holds the pod, and the run reads `pod_update_grace_minutes` from the daemon's settings.
When the log does not say so at the end of the fault, or the time is shorter, the run shows nothing and exits 2.
When the pod is replaced before a reading saw the answer on the old pod, the run exits 2.
After the replacement the issue has no pod until its next agent starts, so a pod that is gone counts as replaced.
When the pod is still there 30 minutes after the answer, the case does not hold and the run exits 1.

`replaced-waiting` is the same for an agent with an unfinished task and no report.
Its text makes the agent declare a wait of 45 minutes before it reports.
The order comes when the wait stands in Dispatch, and while it stands there the daemon's log must name the unfinished task of the implementer (`unfinishedTask`), and no report, as what holds the pod.
The pod must still be the same one after `pod_update_grace_minutes`, no agent may start again before the task has ended, Dispatch must count one report, and the pod must be replaced after it.

With `--control end-pod`, both delete the pod instead of waiting (`do ISSUE end-pod`), and the run passes only when the judge says that the pod was replaced too early.

**A declared wait.**
The text of these four cases makes the agent declare a wait of 25 minutes before it reports.

|Case|What happens after the agent saved its wait|
|---|---|
|`wait-lost-answer`|Dispatch takes the wait, and nobody gets its answer for 2 minutes|
|`wait-killed`|Away for 5 minutes, and the agent program is killed|
|`wait-killed-daemon-down`|The daemon stops, the agent program is killed, and 5 minutes later the fault ends; the daemon starts again when the wait has its answer|
|`wait-killed-launcher`|Away for 5 minutes, and the agent program and the launcher are killed|

In all four, Dispatch must have one wait of that start, with the key, the words and the time that the agent saved.
No agent may start before the wait is over, and then Dispatch must count one report.
In the three cases with a killed agent the daemon starts another one after the wait, so that report must be from a later launch.
As for a report, the run shows nothing when the daemon was up as the wait arrived in `wait-killed-daemon-down`, or when the launcher did not start again in `wait-killed-launcher`.
With `--control unsaved`, `wait-killed` deletes the saved wait from the disk after the kill, and the run passes only when the judge says that nobody can send it.

**A lost disk.**
In these three cases the run deletes the issue's pod without a grace period (`do ISSUE lose-pod`), so a saved report goes with the pod's disk.

|Case|What happens|What must hold|
|---|---|---|
|`lost-disk-counted`|Dispatch has the report, then the pod is lost|For 10 minutes no new launch starts, and the receipt does not change|
|`lost-disk`|Away until the report is saved, then the pod is lost and the fault ends|One new launch of the same attempt starts and Dispatch counts one report, from that launch. It names the pull request of the saved report, and a commit that is the head of that pull request at the loss or comes after it|
|`lost-disk-unread`|As `lost-disk`, and from just before the loss each `GET` of the daemon that names the issue is refused|For 10 minutes, while that holds, no new launch starts and no agent of the task runs in a pod of the issue. After the fault, as `lost-disk`|

The run asks GitHub for the head of the pull request at the loss, and whether the new commit comes after it (`compare`), with `gh` and the login of `staging-run.ts`, and on a copy of the system the GitHub that `STAGING_RUN_GITHUB_URL` names.
When the pod still has the same ID 5 minutes after the deletion, the run exits 2.
The saved reports are on the issue's volume, which goes with the pod where it is an ephemeral volume; a kept issue volume of a microVM stays.
When the new pod's disk holds the saved report, the disk was not lost, and `lost-disk` and `lost-disk-unread` exit 2.
The architect's session may come back in the new pod meanwhile, because its start needs no answer of Dispatch.
`lost-disk-unread` does not refuse a read of the daemon that does not name the issue, such as a list of the project's work: when the daemon learns of the ended launch that way, an agent can start, and the case does not hold.

**No final answer.**
In these two cases a saved report gets no final answer for 35 minutes.
The run then reads what the daemon sent about the issue (`read ISSUE published`), restarts the daemon (`do ISSUE daemon restart`) and reads it again 5 minutes later.

|Case|What happens after the agent saved its report|What must hold as well|
|---|---|---|
|`no-answer`|Away for 35 minutes, then the daemon restarts, and 5 minutes later the fault ends|Dispatch counts one report of the attempt, with the facts that the agent saved|
|`no-answer-pull`|The report names the pull request 999999, which does not exist, so Dispatch keeps it pending; the daemon restarts after 35 minutes|Dispatch does not count that report|

In both, the architect gets one message about the report, not before 30 minutes after its save (the time of the save on the disk, with 30 seconds for the clocks of two pods), and the message gives the last error (`The last try: ...`).
Envoy must have taken it (a status 2xx).
After the restart no message with another idempotency key comes; a repeat with the same key is the same message, since Envoy delivers a key once.
With `--control told-twice`, the pod of the daemon sends a copy of that message with another key (`do ISSUE copy-notice`), and the run passes only when the judge counts two.
`dispatch report` printed the error in the answer in which it said that the report is saved (`"saved":true`, with the report's key).
A reading of the daemon earlier than 30 minutes after the save, or a report that Dispatch has before the restart, shows nothing, and the run exits 2.
Both restart the project's daemon and the two `daemon-down` cases stop it, and every case of the project needs it, so `agent-report.runs` marks these four `alone`: they run one by one after the other cases.

`AGENT_REPORT_HOLD` changes the seconds of the fault, of the watch after the loss in `lost-disk-counted` and `lost-disk-unread`, or of the watch after the save in `no-answer` and `no-answer-pull`, and the line `ok` of a case names them.
It changes nothing in `replaced` and `replaced-waiting`, whose time is `pod_update_grace_minutes`.
Each case holds for one issue, so the cases can run side by side, apart from the four that stop or restart the daemon.
The receipt in Dispatch is compared with the answer on the disk, and with what the report of that answer says, when a reading saw them: the launcher removes both when the agent no longer needs them.

## The fault

`AGENT_STAGING` is the absolute path of [`agent-staging.ts`](../agent-staging.ts).
[Its guide](agent-staging.md) says what its pass-through needs, which requests it meets and what it cannot cut.
The script uses the door `dispatch`, `late-report` the door `daemon` too, and the control `told-twice` the door `envoy`.
The launcher sends a report to the address that the start of its run got from the daemon, so only an agent that started behind the pass-through goes through it.

Each run prints how many requests each rule of its case met, and how often a report came with the same key.
A case in which one of them met none exits 2.
The run ends its fault also when it breaks off.

## Results

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case or an observation is missing, for example because no report was saved during the fault or no replacement was due.
`scripts/e2e/agent-report.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
