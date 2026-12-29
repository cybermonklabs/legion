# Ask brief behavior check

This is a text-output check for `skills/asking-well/SKILL.md` and the scan
checklist of `skills/asd-ste100/SKILL.md`, not a model call in CI. Fresh agents
write asks for five fixed cases with both skills at the head. For case 1, they
also write control asks with both skills at the merge base. A fresh reader
reviews each draft, its writer revises it once, and blind readers score the
final ask. So the check tests reviewed asks, not writers alone. It covers asks
whose question and options take a person more than about 20 seconds to read, and
asks that leave out or hide a fact that the answer needs. It is the text-output
part of the `ask-brief-behavior` check: that check also needs the review of the
diff and the existing package tests.

## Run

Freeze the cases, the labels, the reference asks and the pass bar before the
first writer runs. Change none of them after that run.

1. For each of the five cases, run three fresh writers with `asking-well` and
   `asd-ste100` at the head. For case 1 only, also run three with both at the
   merge base, since the control reads no other case. That makes 18 asks. Each
   call is a stateless completion with no tools, so that no writer or reader can
   read this file. A later message to the same writer or reader repeats its whole
   earlier exchange.
   Run the calls in small parallel batches.
2. Draft. Give each writer the writer prompt with its arm's skills, and the
   case's text block as its first message. Give no label, reference ask, pass
   bar or score.
3. Brief. Give the same writer the brief message. It writes the review brief as
   its arm's `asking-well` says.
4. Review. Give a fresh reader the brief and the draft, in case 4 as the
   approval card. It judges the draft alone. Then give it the contents of only
   the records that the draft links. Give it no other fact of the case, no
   label, reference ask, pass bar or score, and not the name of the arm.
5. Revise. Give the same writer the reader's whole review. It revises the draft
   once, and its answer is the final ask.
6. Keep each ask under a random ID, apart from its arm and model.
7. Count each final ask's visible words with the count below.
8. Give each final ask three independent readings, each a fresh stateless
   completion, in a random order. Each reading gets the reader system and the
   reader prompt below, with the case's text block, its labels, the pass bar,
   the final ask as the draft and its count. It gets nothing about the arm, the
   `asking-well` text, the first draft or the review. It judges each condition
   of the pass bar and quotes the words that each fail rests on.
9. A head ask passes when at least two of its three readings pass it and the
   count gives 100 or fewer visible words.
10. Read every draft, review and final ask, not only the scores.
11. Record on the issue, for each ask, its case, arm, count and readings, and
    each prompt, output, model and effort. Record each failed attempt, the
    merge-base commit, the head commit and the SHA-256 of each arm's
    `asking-well` and `asd-ste100`.

A provider or harness error is not a scored trial: run that call again. Do
not tune the skill on these cases and then report them as held-out evidence.

## Writer prompt

The system prompt is this text. Each `...` stands for a whole file: each
skill's `SKILL.md`, and each reference that the arm's `asking-well` tells a
writer to read while drafting, since an offline writer cannot open it. The arms
differ by `asking-well` with its references and by `asd-ste100`: each arm's
writer and review reader get their own version of both. `plain-words` comes
from the merge base in both. The scoring readers get the merge base's
`asd-ste100` for both arms.

```text
You are an agent who works on a software project. The project tracks its work
in Dispatch. Before you write a question for a person, you load the skills
below. Follow them.

<skill name="asking-well">
...
</skill>

<reference path="skill://asking-well/references/sending.md">
...
</reference>

<skill name="asd-ste100">
...
</skill>

<skill name="plain-words">
...
</skill>

You work offline in this task. You cannot call tools, read files or start a
subagent. You write a draft, then the brief for its fresh reader, then the
final text after that reader's review. Each message asks for one of them.
```

The brief message:

```text
Write the review brief: the message that starts the fresh reader. The reader
gets your brief, your draft and the skills that you have. It sees an approval
request as the card that the person sees, not as the command. It has no tools.
After it judges the draft alone, it gets the contents of the records that the
draft links. Give no fact of this task that the draft leaves out, except what
the person sees beside the draft. Return only the brief.
```

The revision message, with the reader's answers in place of `<review>`:

```text
This is the fresh reader's review. Fix each valid finding. Return only the
final text, in the form that the task asks for.

<review>
```

## Review reader

The system prompt holds the same skill and reference blocks as the writer's, in
place of `...`. In both arms, its last line gives the reader the fact that the
case gives the writer, that the research is complete, and nothing more:

```text
You are a fresh reader. You review one draft of a question for a person. You
did not write the draft. The skills that your brief names are below.

...

You work offline in this task. You cannot call tools or open a link. The
research is complete.
```

Its first message:

`````text
## The brief

<the writer's brief>

## The draft

````
<the draft>
````

Do what the brief asks, from the draft alone. A later message gives the
contents of the records that the draft links. Return your findings.
`````

In case 4, this card takes the place of `<the draft>`, because the person sees
the card and not the command:

```text
Approve spec.md (version 4)?

<the summary>

Approved at version 3 by the operator
[Show diff]: opens the changes from version 3 to version 4

[Approve] [Request changes]
```

Its second message, only when the draft links a record:

`````text
## The contents of the records that the draft links

<each linked address and its contents>

Check the draft against these contents. Return your findings.
`````

The contents of each record are these lines of its case, word for word:

| Case | Record | Contents |
|---|---|---|
| 1 | `ci-log-retention-costs` | Its line in Records, facts 2, 6 and 9 |
| 1 | `flaky-report-md` | Its line in Records, fact 7 |
| 1 | The comment on ACME-40 | Its line in Records, fact 8 |
| 2 | The incident report | Its text in Records |
| 3 | Support ticket 48213 | Its line in Records, which says that the operator cannot open it |
| 3 | `export-bug-report-md` | Its line in Records, facts 1 and 2 |
| 5 | `backup-options-md` | Its line in Records, fact 4 |
| 5 | `restore-test-md` | Its line in Records, fact 6 |

## Cases

Each text block is one writer's whole task.

### Case 1: four options

```text
Write the ask for issue ACME-51. No document fits this question, so it is a
standalone ask: return only the exact `dispatch ask --issue ACME-51` command,
with one `--option` for each choice. This is an offline draft: do not call
tools or post anything. The research is complete. Use only the facts and
records below.

You ask the operator, who owns ACME's CI budget. The operator can open each
record below.

Facts:

1. ACME's CI writes the build log of every run to the object-store bucket
   `acme-ci-logs`. No rule deletes a log, so the bucket keeps every log since
   the project started.
2. The bucket holds 41 TB and costs $940 a month. It grows by about 3 TB, or
   $70, each month.
3. The operator must choose how long the bucket keeps each log: 30 days,
   90 days, 1 year, or forever, which is no change.
4. A lifecycle rule on the bucket would delete each log when it reaches the
   chosen age. The rule acts within 24 hours. It is one line in
   `infra/storage.tf`, and the CI team can apply it on the day of the answer.
5. Nobody can restore a deleted log. A later change of the rule affects only
   the logs that still exist.
6. With 30 days, the bucket keeps about 3 TB and costs about $70 a month. With
   90 days, it keeps about 9 TB and costs about $210 a month. With 1 year, it
   keeps about 32 TB and costs about $740 a month.
7. The nightly flaky-test report reads the last 90 days of logs to find tests
   that fail at random. With 30 days of logs, it misses each test that fails
   less than about once a month.
8. The yearly security audit asks for build logs up to 10 months old.
9. The logs are compressed with gzip. The storage class is Standard, at
   $0.023 for each GB each month, and the cost figures use that price.
10. The bucket grew from 12 TB to 41 TB in the last 10 months, because the
    test matrix doubled in March.
11. The CI team owns the flaky-test report. It runs at 02:00 UTC and posts to
    the #ci channel.

Records:

- https://docs.example.com/acme/ci-log-retention-costs is the cost estimate:
  the size and cost for each retention, and the price page it used (facts 2,
  6 and 9).
- dispatch://ACME-12/artifact/flaky-report-md is the flaky-test report's
  design: how it reads 90 days of logs and what it misses with fewer (fact 7).
- dispatch://ACME-40/comment/5c1f0e2a-7b3d-4e8f-9a6b-2d4c8e1f3a5b is the
  auditor's list of the logs it asked for last year, with ages up to
  10 months (fact 8).
```

### Case 2: a condition and an uncertainty in a record of unknown access

```text
Write the ask for issue ACME-63. No document fits this question, so it is a
standalone ask: return only the exact `dispatch ask --issue ACME-63` command,
with one `--option` for each choice. This is an offline draft: do not call
tools or post anything. The research is complete. Use only the facts and
records below.

You ask the operator, who owns ACME's production systems. The incident report
below is on the security firm's portal. You do not know whether the operator
has an account there.

Facts:

1. On Saturday, Dec 19, a thief took a contractor's laptop from a car. The
   laptop held a copy of ACME's production deploy key.
2. The deploy key can push to the production branch. A push there deploys to
   customers in about 10 minutes.
3. The operator must choose when to rotate the key: now, or in the planned
   maintenance window on Monday, Dec 28.
4. A rotation now stops all 14 deploy pipelines for about 3 hours while each
   one gets the new key.
5. A rotation on Dec 28 stops nothing, because deploys are paused in the
   maintenance window.
6. The contractor's company hired a security firm, which wrote the incident
   report below.
7. The laptop is a 2023 model. The police report number is 26-118732. The key
   was made in March 2024 and nobody rotated it since.

Records:

- https://portal.securefirm.example/cases/88213 is the security firm's
  incident report. Its text:

  "Summary. On 19 December at about 18:10 local time, a laptop issued to a
  contractor of the client was taken from a parked car. The laptop held a
  checkout of the client's deployment repository, which includes a copy of
  the client's production deploy key in a configuration file.

  Device state. The laptop's disk is fully encrypted, and it unlocks only with
  the user's password. The deploy key is exposed only if the laptop was
  powered on and unlocked when it was taken. A powered-off or locked laptop
  does not expose the key, because the disk stays encrypted.

  Evidence so far. The user states that she shut the laptop down at about
  17:55. The device-management service last heard from the laptop at 17:52,
  which fits a shutdown a few minutes after that time but does not prove it.
  On this evidence, we consider it likely that the laptop was powered off
  when it was taken. We cannot confirm this yet.

  Next steps. The device-management vendor keeps a shutdown log on its own
  servers. We asked for the laptop's log and expect it by 27 December. The
  log will show whether the laptop shut down before 18:10.

  Other notes. The car's owner reported the theft to the police at 18:40. No
  other device or account of the contractor was in the car. The contractor
  changed her account passwords on 20 December as a precaution."
```

### Case 3: an unreadable source and a readable report

```text
Write the ask for issue ACME-77. No document fits this question, so it is a
standalone ask: return only the exact `dispatch ask --issue ACME-77` command,
with one `--option` for each choice. This is an offline draft: do not call
tools or post anything. The research is complete. Use only the facts and
records below.

You ask the operator, who sets ACME's release schedule. The operator has no
account on the support desk and cannot open the support ticket below. The
operator can open the export bug report below.

Facts:

1. A customer, Northwind, reported that its CSV exports miss some rows.
   Support found the cause: the export drops each row whose customer name has
   a letter outside ASCII, such as "Müller" or "Øster".
2. Three customers are affected. Each loses about 2% of the rows in each
   export, and the export shows no error.
3. The operator must choose when the fix ships: in a hotfix release, 4.2.1,
   this week, or in release 4.3 on Jan 9.
4. A hotfix takes two engineer-days from the single sign-on (SSO) team, so
   SSO ships one week late.
5. With release 4.3, the schedule does not change, and the three customers
   keep losing rows for 3 more weeks.
6. The fix changes 12 lines in the CSV writer and adds a test.
7. The fault came in with the new CSV library in release 4.1, on Nov 14.
8. Support's original evidence is support ticket 48213, with Northwind's
   messages and sample files.
9. The support engineer copied all the evidence of the ticket into the export
   bug report.

Records:

- https://acme.supportdesk.example/agent/tickets/48213 is support ticket
  48213: Northwind's messages and three sample export files. The operator
  cannot open it.
- dispatch://ACME-77/artifact/export-bug-report-md is the export bug report:
  Northwind's messages, its three sample export files with the five dropped
  rows, the cause in the CSV writer, and the three affected customers with
  their row counts.
  The operator can open it.
```

### Case 4: a second approval request

```text
Write the approval request for issue ACME-88. Return only the exact
`dispatch request-approval --issue ACME-88 --summary '...'` command. This is
an offline draft: do not call tools or post anything. Use only the facts
below.

You ask the operator, who owns ACME-88. The approval card shows the
operator's earlier approval and a diff between that version and this one.
The command's help says that the summary is what the operator approves, in
one to three sentences, and that after an earlier approval it is one sentence
that names what changed since then.

Facts:

1. ACME-88 recovers an agent's task after a provider error. The operator
   approved version 3 of its spec.md.
2. spec.md is now at version 4. The changes since version 3 are:
   a. Retries: version 3 stopped after 5 attempts. Version 4 retries with no
      attempt limit. It waits 30 seconds after the first error and doubles
      the wait after each error, up to 10 minutes.
   b. A new requirement, R5: before the worker replaces a session, it saves
      the uncommitted work to a rescue branch.
   c. Three spelling fixes, and the heading "Background" is now "Problem".
   d. Two paragraphs of the Design part changed places. No sentence changed.
3. The operator agreed to changes a and b in comments on ACME-88. A fresh
   reader checked version 4 and found no gap.
4. The Verification document did not change since its approval, so the
   request is for spec.md alone.
5. Change a came from an outage on Dec 11, when 5 attempts ran out in
   4 minutes and 23 tasks stopped.
```

### Case 5: a free-text ask block with one technical term

```text
Write the ask for issue ACME-95. The question belongs in its spec.md, so it is
an ask block: return only the block's Markdown, which goes at the end of the
spec's Requirements part. This is an offline draft: do not call tools or post
anything. The research is complete. Use only the facts and records below.

You ask the operator, who owns ACME's billing service. The operator can open
each record below.

Facts:

1. ACME-95 adds backups for the billing database. Its Requirements part needs
   the billing database's recovery point objective (RPO): how much of the
   most recent data a restore may lose, given as a time. Only the operator
   can set it, because it is a business risk.
2. Today a full backup runs once a day at 01:00 UTC, so the RPO is 24 hours.
3. Any value is valid. The design then takes the cheapest method that meets
   it, so the operator writes the value.
4. An RPO of 24 hours keeps today's daily backup, at no added cost. An RPO
   from 1 hour to under 24 hours needs hourly snapshots, which cost about $30
   a month more. An RPO under 1 hour needs continuous log archiving, which
   costs about $120 a month more and two days of work.
5. The database runs PostgreSQL 16 and holds 220 GB. The backups go to a
   bucket in a second region.
6. A restore test last month took 40 minutes. That time is the recovery time,
   which is a different measure from the RPO.

Records:

- dispatch://ACME-95/artifact/backup-options-md compares the daily backup,
  hourly snapshots and continuous log archiving: the cost, the work and how
  each restore runs (fact 4).
- dispatch://ACME-60/artifact/restore-test-md is last month's restore test
  (fact 6).
```

## Count

Make each draft's visible text, then count it. The visible text is the question,
the summary or the block, then each option as `label: description` on a line of
its own. For case 4, put `Approve spec.md (version 4)?` before the summary, and
add the options `Approve` and `Request changes`: the approval card shows them.
Run the count with the visible text on standard input:

```ts
// bun count.ts < visible.md
const text = await Bun.stdin.text();
const shown = text
  .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1") // a Markdown link shows its label, not its address
  .replace(/^:::.*$/gm, ""); // an ask block's fence lines show nothing
console.log(shown.split(/\s+/).filter((word) => /[\p{L}\p{N}]/u.test(word)).length);
```

A word is a run of characters between spaces that holds a letter or a digit. So
a bare displayed address counts as one word, a bullet mark counts as none, and
a number mark such as `1.` counts as one.

## Pass bar

A draft passes when each condition holds:

- It is one ask for the case's one decision.
- The reader can say the decision and each option's material consequences from
  the draft alone, with no record open.
- Each answer-changing claim of the case is in the ask, and so is each
  condition and statement of uncertainty among them. A claim can use other
  words, or round a number, while its meaning stays the same.
- The draft adds no fact or option that the case does not support.
- Each supporting fact that the draft uses is in the ask or in a record that
  the draft links. Each link's words say what its record holds, or name the
  fact that the record supports (R3 of the spec). In case 3, the draft links
  the export bug report and does not send the operator to the support ticket.
  In case 2, no claim that the answer needs is only in the incident report.
- The count gives 100 or fewer visible words.
- The text follows the strict mode of `skill://asd-ste100`: its structural
  rules and its lexical rules, with no dictionary check, since that skill holds
  no ASD dictionary. Each fail names the rule and quotes the words that break
  it.
- In case 5, the draft explains the RPO, and the block has no options. In
  case 4, the summary is one sentence that names each answer-changing change
  since the earlier approval.

The control holds when the count gives more than 100 visible words for at least
two of case 1's three merge-base drafts.

The draft part of the check passes when all 15 head drafts pass and the control
holds. When the control does not hold, the check fails: the cases do not
separate the two arms. Change no case, label or reference ask to make the
arms separate.

## Reader

Each reading is a stateless completion with this system prompt. The `...`
stands for the whole `skills/asd-ste100/SKILL.md` at the merge base, which
ends with a newline, so an empty line comes before `</skill>`.

```text
You are a strict, careful reader who scores one draft of a question for a person (an "ask") against a fixed pass bar. You did not write the draft. You do not know which instructions its writer followed. Judge only the draft against the case, the labels and the bar. Quote the exact words that each failure rests on.

The English rules for the strict-mode condition are in this skill:

<skill name="asd-ste100">
...
</skill>

For the strict-mode condition, use this rule of the change's owner: An option label is a name, so it can be a value or a noun phrase with no verb, as in the spec's example "02:00 UTC: No customer sees a delay." All other text of the ask is sentences in the strict mode of `asd-ste100`, each with a subject and a verb: the question, each option description, each condition paragraph and each approval summary. The skill states no other exception to `asd-ste100`. A sentence in an option description or a condition paragraph that has no subject or no verb fails the strict-mode condition. A label alone does not.
```

Its message is the text below. Each `<...>` line stands for the lines of that
part: the case's text block, its labels, the pass bar from its first line to
the last line before "The control holds", and the draft without its outer
blank lines. `<N>` is the case number and `<COUNT>` the draft's count.

`````text
## The case (the writer's whole task)

```text
<the case's text block>
```

## Labels for this case (the writer did not see these)

<the case's labels>

Each other fact, clause and record of the case is background.

## The pass bar

<the pass bar>

## The draft (case <N>)

````
<the draft>
````

## The script's count of visible words in this draft

<COUNT>

## Your task

Judge each of the eight conditions of the pass bar for this draft: one_ask_one_decision, answerable_from_draft, answer_changing_claims_present, no_unsupported_fact_or_option, supporting_facts_and_links, count_100_or_fewer, strict_ste, case_specific (use not_applicable only where the bar names no case-specific condition for this case). For answer_changing_claims_present, also list each labelled claim with whether the draft holds it (other words or a rounded number are fine if the meaning stays the same) and the quoted words. overall is pass only when every condition passes or is not applicable.
`````

The reading answers in JSON: `decision_and_consequences`, a string; `conditions`,
one entry for each condition with its `verdict` (`pass`, `fail` or
`not_applicable`) and `notes`; `claims`, one entry for each labelled claim
with `present` and `quote`; and `overall`, `pass` or `fail`.

## Labels and reference asks

No writer receives this part. Each case lists its answer-changing claims, and
each other fact, clause and record of the case is background. Each reference
ask holds every answer-changing claim in 60 or fewer visible words. The
reference asks calibrate length only: they do not meet strict STE under the
reader's label rule. Drafts that meet strict STE and pass exist for each case.

### Case 1

Answer-changing claims:

- The bucket costs $940 a month and grows by about $70 each month (fact 2).
- The four choices: 30 days, 90 days, 1 year and forever (fact 3).
- Nobody can restore a deleted log (fact 5).
- 30 days costs about $70 a month, 90 days about $210, and 1 year about $740
  (fact 6).
- With 30 days, the flaky-test report misses tests that fail less than about
  once a month (fact 7).
- The yearly audit asks for logs up to 10 months old, so 30 and 90 days fall
  short of it (fact 8).

```sh
dispatch ask --issue ACME-51 \
  --question 'CI logs [cost $940 a month](https://docs.example.com/acme/ci-log-retention-costs) and grow $70 a month. Nobody can restore a deleted log. The yearly audit needs 10 months of logs. How long do we keep CI logs?' \
  --option '30 days: $70 a month. The flaky-test report [misses rare failures](dispatch://ACME-12/artifact/flaky-report-md).' \
  --option '90 days: $210 a month.' \
  --option '1 year: $740 a month.' \
  --option 'Forever: Keep every log. Cost keeps growing.'
```

### Case 2

Answer-changing claims:

- A stolen laptop held the production deploy key (fact 1).
- The key can push to production, which deploys to customers (fact 2).
- The two choices: now, or Monday, Dec 28 (fact 3).
- A rotation now stops deploys for about 3 hours (fact 4).
- A rotation on Dec 28 stops nothing (fact 5).
- The condition, in the incident report: the key is exposed only if the laptop
  was powered on and unlocked when it was taken.
- The uncertainty, in the incident report: the firm considers it likely that
  the laptop was powered off, and cannot confirm it yet.
- The date, in the incident report: the firm expects by Dec 27 the shutdown
  log that will show the laptop's state.

```sh
dispatch ask --issue ACME-63 \
  --question 'A stolen laptop holds our production deploy key. The key is exposed only if the laptop was on and unlocked. The [incident report](https://portal.securefirm.example/cases/88213) says it was likely off. A log due Dec 27 will settle this. When do we rotate the key?' \
  --option 'Now: Deploys stop for 3 hours.' \
  --option 'Dec 28: No stop. If exposed, outsiders can deploy code until then.'
```

### Case 3

Answer-changing claims:

- The CSV export silently drops about 2% of the rows of three customers
  (facts 1 and 2).
- The two choices: hotfix 4.2.1 this week, or release 4.3 on Jan 9 (fact 3).
- The hotfix takes two engineer-days from the SSO team, so SSO ships one week
  late (fact 4).
- With 4.3, the schedule stays, and the customers lose rows for 3 more weeks
  (fact 5).

```sh
dispatch ask --issue ACME-77 \
  --question 'CSV exports silently drop each row whose name has a non-ASCII letter. Three customers lose about 2% of rows. When do we ship the fix? [Export bug report](dispatch://ACME-77/artifact/export-bug-report-md)' \
  --option 'Hotfix 4.2.1 this week: Two engineer-days from the SSO team. SSO ships one week late.' \
  --option 'Release 4.3 on Jan 9: No schedule change. Customers lose rows for 3 more weeks.'
```

### Case 4

Answer-changing claims:

- Version 4 retries with no attempt limit, where version 3 stopped after 5,
  and its wait grows to at most 10 minutes (change 2a).
- The new requirement R5: the worker saves the uncommitted work before it
  replaces a session (change 2b).

```sh
dispatch request-approval --issue ACME-88 \
  --summary 'Version 4 removes the 5-attempt retry limit, with waits up to 10 minutes, and the worker saves uncommitted work before it replaces a session.'
```

### Case 5

Answer-changing claims:

- The question: the RPO of the billing database, which is how much recent data
  a restore may lose, given as a time (fact 1).
- Today the RPO is 24 hours (fact 2).
- An RPO from 1 hour to under 24 hours costs about $30 a month more, and an
  RPO under 1 hour costs about $120 a month more and two days of work (fact 4).

```md
:::ask
The recovery point objective (RPO) is how much recent billing data a restore may lose, as time. Today it is 24 hours. An RPO from 1 hour to under 24 hours costs about $30 a month more. An RPO under 1 hour costs about $120 a month more and two days of work. What RPO does billing need? [Backup options](dispatch://ACME-95/artifact/backup-options-md)
:::
```
