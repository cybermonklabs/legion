# step-models-check.sh

- `step-models-check.sh`

  the check `c-real`: the step records of each issue, read with `dispatch steps`, against their agents' transcripts and the daemon's read lines.
  For each harness it takes one step its agent ended, with both reads more than 2 s from any response.
  The end read leaves out the response of the step's completion call, which the count includes.
  That step's set model must be the settings', and its counts known, at least 1, and the transcript's between the reads.
  No record may name a model its transcript does not hold.
  `live-at-both-reads` holds a step that another fact ended to the same four things, as a second verdict.
  A deployed Dispatch, the operator's credential, the daemon's JSON log and each agent's transcript, and it starts nothing

```sh
scripts/e2e/step-models-check.sh --issue <KEY> [--issue <KEY> …] --daemon-log <file> --agents <file> [--observations <file> --receipts <file> --workflow <KEY> <file> … --events <KEY> <file> … --verdicts <file>] [--lower-one]     # → "c-real: PASS", exit 0
```

The check `c-real` after the release, and a second comparison beside it, `live-at-both-reads`.
It runs `dispatch steps --issue <KEY>` once for each `--issue`, in the order given, and prints what each run printed.
Then `bun` runs `lib/step-models-check.ts`, which joins each record to the daemon's log lines of its reads and judges it.
It runs where the operator runs `dispatch` by hand, with the operator's own credential, as [`step-records-read.sh`](./step-records-read.md#step-records-readsh) does.
It also needs `bun` on PATH, the daemon's JSON log and each agent's transcript.
It sets no credential, reads no credential of its own, and writes only a scratch directory that it removes.

Each item below names an input, then what it means.

- `--daemon-log` names the daemon's JSON log.
  It reads each line whose `msg` is `workflow: a step used a read of its agent's calls`.
  The daemon writes one such line for each read that a step's start or end used.

- `--agents` names a JSON file that gives each claim its `harness` (`omp` or `claude`), its `transcript` and its `setModel`.
  A relative `transcript` path is read from the directory of the agents file.
  `setModel` is the model that the deployment's settings give the claim's role.
  Read it from those settings, never from a record, and keep a copy of the settings as evidence.
  Each record that names a model needs its agent in the file.
  A record names a model where its set model, an answering model or its last model is not `-`.
  For a run of the task engine, each claim also gives its `transcripts`, one file per session, and its `sessions`, the session of each file in the same order.
  Each transcript must name exactly one session on its own lines (`sessionId` in Claude Code, the `session` header in Oh My Pi), and it must be the session the file gives it.
  The check refuses a claim without `sessions`, a session given twice or to two claims, a session no record of the claim ran in, and a record whose session no transcript of its claim is of.

- `--observations` and `--receipts` name the two files of a run of the task engine, and are given together or not at all.
  With them the check judges the task records of that run, and without them it judges the step records of a positional run, as the rest of this page gives them.
  A run of the task engine writes no read line, because the daemon takes no read of a task worker's calls: the task launch carries the worker's model.
  Its records carry no counts, so the check reads `answered unknown` on each of them and judges them against the two files instead.
  Where the files are given and a record carries counts, the verdict is `UNKNOWN`: a positional run is judged with the read lines, not with them.

- `--observations` names a JSON array of the observations the run took while it ran.
  An observation of the kind `launch` names the issue, the task, the claim, the attempt and its ordinal, the launch's number and session, whether Dispatch holds it ended and whether it holds it retired, and the times the reader asked and was answered.
  No observation may be asked after it was answered.
  An observation of the kind `stop` names the issue, the task, the claim, the HTTP status of the person's move of the issue to Backlog in Dispatch, and those two times.
  Each is taken from Dispatch while the run ran, so each is evidence of what stood at its own time, not of what stands at the end.

- `--workflow` names an issue and a file of the workflow Dispatch gave for it, and is given once for each issue of a run of the task engine.
  The check reads the attempt of each task record from it: its id, its session, its models, its times and its result, and the launch that produced the record.
  It takes the launch the attempt's report names, by that report's launch number and session, and the attempt's last launch where it has no report, as Dispatch's own projection of a task record does.
  The record's session, agent and model must be that launch's, its set model its task's, and its start its attempt's.
  Its result must follow the decision the workflow shows with its report: `passed` for `pass`, `failed` for `fail`, and any of `passed`, `failed` or `-` for `waiting`, since Dispatch can show a test as waiting while its record keeps the result it was given.
  Without a report, a launch gives `stopped` when it is retired, or when a committed stop is bound to it and its end is confirmed, and `-` otherwise, as Dispatch's projection does.
  The stop is the release that closed the task's slot while the slot held the attempt: the slot names the attempt, a release id and a close time, and the launch's end is at or after that close.
  The end is confirmed by the launch's end time, and for outside work, an attempt whose team issue is another issue, by its scope end too.
  A closed slot with no release, a slot that holds another attempt, a live launch, and an end before the close give `-`.
  The close is Dispatch's clock and the end the daemon's, so this rule is only as exact as the two clocks agree.
  A reported record's end must be the time Dispatch accepted its report, the earliest `workflow.report.accepted` event of the issue that names the report and the attempt, whatever the report's status.
  Only a `historical` report may hold no such event, Dispatch writing none for it; any other report without one is refused.
  A record with no report must end when its launch ended, and a stopped record's launch must have ended.
  A report must name its own attempt and issue, and a launch the attempt holds.
  It refuses a second workflow of one issue, a workflow of an issue it does not judge, an issue with no workflow, an attempt whose outer id or task differs from its record's, a record that disagrees with the launch or report that produced it, and a workflow and a steps answer that hold different records, hold one record twice, or disagree on one.
  An attempt of a plan whose projected launch holds a session must carry a record, so neither view can drop an attempt that ran.
  Every observation of a stopped record's ordinal must name that attempt, that session and that launch, so the reads of one attempt cannot stand for another.

- `--events` names an issue and a file of that issue's event log as Dispatch gave it, a JSON array of events, and is given once for each issue that a `--workflow` names.
  The check reads from it the acceptance time of each report, which the workflow does not carry and the record's end must equal.
  It refuses a second log of one issue, a log of an issue it does not judge, an issue with no log, and an acceptance event with no time, receipt or run.

- `--verdicts` names a file this check writes: the refusal, if it refused; the two verdicts; one entry for each record it judged, with the comparison, the claim, the issue, the task, the attempt's ordinal and id, the verdict and the reasons as codes; and one entry for each harness whose records it did not find.
  The codes are `set-model-mismatch`, `count-mismatch`, `model-not-counted`, `model-unheld`, `no-window`, `zero-responses`, `no-repeat-model`, `attempt-mismatch`, `session-mismatch`, `launch-mismatch`, `too-few-live-reads`, `out-of-window`, `no-stop`, `live-reads-overlap`, `not-ended`, `retired-read-before-stop`, `retired-read-before-end`, `retired-read-unended`, `ended-before-stop`, and for a harness `no-ended-record` or `no-stopped-record`.
  A negative control reads this file to require its own failure, with its own reason, on its own record, the run's own verdict on every other record, and PASS on each record it changes before it changes it.

- `--receipts` names a JSON array of the conversation receipts of the run, collected independently of this check and of Dispatch.
  Each receipt names the claim it answered for, the model it served, the response's id and the times it started and ended.
  No receipt may end before it started, and no claim may hold one response id twice.
  A receipt whose `subagent` or `side` is true is no part of the agent's own conversation, and the check drops it.
  The receipts are the independent observation that the records' models are compared with: they are written where the models were served, not where the records were written.
  A model is compared by its identifier, the part after the last `/`, since a transcript names a model `<provider>/<model>` and a plan names the model alone.

- `--lower-one` lowers the first count of each taken step of both comparisons by 1, and keeps its set model.
  It is the negative control of `c-real`: each verdict whose comparison took a step must then be `FAIL`, and a `c-real` of `FAIL` exits 1.
  A comparison that took no step still prints `UNKNOWN`.

Each item below names what it reads, then how.

- Where the issue's newest run is in an experiment, `dispatch steps` prints `Experiment <experiment>: variant <variant>.` right after its header.
  That line is read at line 2 alone, as [`step-records-read.sh`](./step-records-read.md#step-records-readsh) reads it.
  Anywhere else it is no run, and the verdict is `UNKNOWN`.

- A record's read lines are those of its issue, task, place (the line's step), kind and start.
  Two starts are one where they differ by less than 1 µs, since `dispatch steps` prints six fraction digits at most.

- In an Oh My Pi session file, a response is each `message` entry of the role `assistant`.
  It is named `<provider>/<model>`, at the entry's `timestamp`, and it counts unless its stop reason is `error`.
  A `model_usage` entry is an upkeep call, and no response.

- In a Claude Code transcript, a response is each assistant line, taken once by its `message.id`.
  It is named `anthropic/<model>`, at the time of its last line, and it counts unless its model is `<synthetic>`.
  A line whose `parent_tool_use_id` is a string, or whose `isSidechain` is true, is a subagent's, and no part of the agent's own conversation.

- A transcript holds the model of each response, counted or not.
  It also holds the model of each `model_change` entry (Oh My Pi) and `system` `init` line (Claude Code).
  A Claude Code transcript also holds the `requestedModel` of each assistant line of the agent's own conversation: the model Claude Code asked for.

- A response holds a completion call where it calls the `legion` tool with the op `handoff_complete` or `sign_off`.
  The daemon's end line says `endedBy` `agent` only for the facts these two ops make.
  An Oh My Pi session writes the call as a `toolCall` block named `legion`.
  A Claude Code transcript writes it as a `tool_use` block named `mcp__legion__legion`, on any line of the response.

- The completion's response of a step that its agent ended is found by its call, never by its time.
  It is the last response that holds the call after the start read and up to the end read.
  Where there is none, it is the first response after the end read, where that one holds the call.
  That response must come before the claim's next read.
  The clock of the agent's machine may run ahead of the daemon's clock, and then the completion's response ends after the end read.
  The bound of the claim's next read keeps a later step's call from counting as this step's.

- Each read has two gaps: the seconds since the last response before it, and the seconds to the next response after it.
  Every response counts here, error and synthetic ones too.
  The check looks for that response only on a step with one start read and one end read of one launch, neither final.
  Then both gaps of the end read leave out the completion's response.
  A read is within 2 s of a response where either gap is under 2 s.

Each item below names a comparison, then what it takes and judges.

- `c-real` takes, for each harness of the agents file, the first step that its agent ended, in `--issue` order and then in printed order.
  Its agent ended it where the daemon's end line of the step says `endedBy` `agent`.
  The step needs one start read and one end read of one launch, neither final totals, and neither within 2 s of a response.
  Where a response holds its completion call, the 2 s test of its end read leaves that response out.
  Every other response keeps the test at both reads, and where no response holds the call, the end read leaves out none.
  At the start read every response keeps the test, the completion's too, since that read may not yet count it.
  Its set model must be the agent's `setModel`, and its counts must be known and total at least 1.
  Its counts must equal, model by model, the transcript's counted responses after the start read and up to the end read, with the completion's response.
  That response counts where its time lies after the end read too.
  No record of the issues may name a set, answering or last model that its agent's transcript does not hold.
  A harness with no such step prints `c-real: UNKNOWN: took no step of harness <harness>`, and no other kind of step stands in for it.

- `live-at-both-reads` is no part of `c-real`.
  For each harness, it takes the first step that another fact ended, on the same two reads, and holds it to the same four things.
  Its end read leaves out no response, and its count holds no response after the end read.

- For each step that its agent ended, taken or not, it prints one `GAP:` line.
  That line gives each read's two gaps, or says why the read is missing or final.
  Where the check looked for the completion's response, the line names it and how far before or after the end read it ended.
  Where no response holds the completion call, it says so.
  A harness with no such step prints `GAP: harness <harness>: saw no step that its agent ended`.

Each item below names a comparison of a run of the task engine, then what it takes and judges.

- `c-real` takes each task record of each harness whose result is `passed` or `failed`, which its own agent's report ended.
  Its set model must be the agent's `setModel`, which is the model the plan gave its task.
  The counted responses of the transcript of its session, between the record's start and its end, must equal, model by model, the receipts of that claim in the same window.
  Its model, the one the launch recorded from the worker's own answer, must be among them.
  No record may name a set, answering or last model that its agent's transcripts do not hold.
  A harness with no such record prints `c-real: UNKNOWN: took no task record of harness <harness> that its agent ended`.

- `live-at-both-reads` takes each task record whose result is `stopped`, which a person's move of its issue to Backlog ended.
  Every launch observation of its ordinal must name the attempt, the session and the launch number that the workflow gives its record, or the record fails.
  It needs two of them live, neither ended nor retired, inside the run its record gives, taken in the order of their times and not of the file.
  The second must be asked after the first was answered.
  Between the first's answer and the second's request, the transcript of that session must hold a counted response and the receipts an answer of their own.
  After the second, the move to Backlog must have been answered 200, and an observation asked after that answer must hold the launch ended.
  Every observation that holds the launch retired must also hold it ended, be asked after that answer, and be answered at or after the launch's recorded end.
  The record must end at or after the stop was asked, and its set model must be the agent's `setModel`.
  A response before a stop alone establishes nothing: the two observations of one session, with a counted response between them, are what show the launch was live at both.

- `--lower-one` lowers one of several receipts of one model, on the receipts side alone, for each taken record of either comparison.
  Each comparison that took a record must then be `FAIL`.
  Where no model of a record answered twice, that record is `UNKNOWN`, since the control cannot lower one of them.

| exit | printed | when |
| :--- | :--- | :--- |
| 0 | `PASS: c-real: harness <harness>: <ISSUE> <task> <step> <kind> attempt <a>: <model>=<calls>,…` for each harness, then `c-real: PASS` | each harness took a step that shows the four things, and no record names a model its transcript does not hold |
| 1 | one `FAIL: …` line for each fault, then `c-real: FAIL` | a taken step's set model or counts do not hold, or a record names a model its transcript does not hold |
| 2 | `UNKNOWN: <reason>` or `c-real: UNKNOWN: took no step of harness <harness>`, then `c-real: UNKNOWN` | a harness took no step, or it could read nothing to judge |

It could read nothing to judge where a command failed, a line has fewer than 16 words or a malformed tail, or the log holds no read line.
The valid tail is an optional ` profile <profile>`, then an optional ` pr <owner>/<name>#<number>`, before the run's commits (` at <start>..<end>`) and the check a fix fixes (` fix of <check>`).
Older lines without a profile or a pull request remain valid.
The same holds where a log line holds the read line's message and is no JSON, or where a record that names a set, answering or last model has an agent that the agents file lacks.
Each `PASS:` or `FAIL:` line of a taken step names its harness, so a pass shows each harness that it covered.
Its last two lines are `c-real: <verdict>` and `live-at-both-reads: <verdict>`, on every exit.
A usage error is exit 2 too, with the usage on stderr.

A run on real harnesses may show that `c-real` cannot be met as written.
One case is a `c-real: UNKNOWN` because no step that its agent ended meets the 2 s rule.
Another is a model sentence that fails on a model that the transcript's form cannot hold.
The person who ran it then stops, and changes nothing in the comparator, the stand-ins or the steps to make it pass.
They report the `GAP:` lines and the transcript entries they read, and only whoever approved the check may change the definition of `c-real` above.
A reviewer's step that a GitHub review ends, and each merge step, never counts as ended by its agent.
So a deployment that runs a harness only on reviewers or mergers prints `UNKNOWN` for that harness.
