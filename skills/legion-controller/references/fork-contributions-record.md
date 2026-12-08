# Fork contributions: the fork record's comment protocol

Read this before the route posts a comment or a review on a pull request.
Read it also when a fork record holds an open `pending` line.
The steps are those of `skill://legion-controller/references/fork-contributions.md`, and the fork record is the one of `skill://legion-controller/references/fork-contributions-lists.md#the-fork-record`.

## The purposes

Each comment and each review that the route posts on a pull request has one purpose:

- `decision`: a comment that `skill://legion-controller/references/fork-contributions-runs.md#an-owed-first-decision` names as a first decision.

- `notice`: the time notice, which is never a decision.

- `verdict`: the technical verdict, in the form that step 12 gives.

A run approval is no comment: step 10's journal read recovers it.

## The lines

Each line is one comment on the fork record.
It holds its kind, a full head SHA, and then the fields of its form below, in that order, one space apart.
Each field is `<name>=<value>`.
A value holds no space.
A list in a value is comma-separated: run ids in ascending order, and other words in the order that this file lists them.
Each time is in UTC, in the form that GitHub writes, `<YYYY-MM-DD>T<hh:mm:ss>Z`.
Only `body` holds a JSON string, which can hold spaces, and it is the last field.

```text
pending <sha> purpose=<decision|notice|verdict> id=<uuid> base=<base> state=<open|closed>-<draft|ready> runs=<id,…|none> drill=<KEY|none> condition=<condition,…> body=<JSON string>
decision <sha> kind=comment pending=<uuid> node=<node_id> created_at=<time> link=<html_url>
decision <sha> kind=approval runs=<id,…> time=exact at=<time> reason=response-date
decision <sha> kind=approval runs=<id,…> time=upper-bound no_later_than=<time> reason=held-zero-jobs-created-at
decision <sha> kind=approval runs=<id,…> time=unknown reason=<reason>
notice <sha> kind=comment pending=<uuid> node=<node_id> created_at=<time> link=<html_url>
verdict <sha> kind=<review|comment> pending=<uuid> node=<node_id> created_at=<time> link=<html_url>
superseded <sha> pending=<uuid> changed=<field,…>
```

- `<sha>`: the head that the line is about.
  An outcome line and a `superseded` line carry the SHA of their `pending` line.

- `id`: a new UUID, which names the `pending` line.

- `state`: the pull request's state and whether it is a draft, such as `open-ready` or `closed-draft`.

- `runs`: the ids of the runs that the text names.
  `none` says only that the text names no run.
  It is no run read, and no step takes it as the runs of the head.

- `drill`: the drill key of step 7's comment, else `none`.

- `condition`: each condition that the text names, as the table below spells it.

- `body`: the whole approved body.

- `kind`: what GitHub made: a `comment` or a `review`, or an `approval` of runs.

- `node`, `created_at` and `link`: the answer's `node_id`, `created_at` and `html_url`.
  A review's answer has no `created_at`, so take its `submitted_at`.

- `pending`: the `id` of the `pending` line that the line answers or supersedes.

- `time`: `exact` uses the approval response's retained `Date`, converted to UTC.
  `upper-bound` means approved no later than `no_later_than`, not at that time.
  `unknown` has neither `at` nor `no_later_than`.

- `reason`: `response-date`, `held-zero-jobs-created-at`, `missing-response-date`, `missing-jobs-created-at`, `held-has-jobs` or `premise-unverified`.

- `changed`: each field of the `pending` line that changed or no longer applies: `purpose`, `head` (its `<sha>`), `base`, `state`, `runs`, `drill` or `condition`.

| Condition | The text |
| --- | --- |
| `github-paths` | step 9: a path under `.github/` |
| `conflict` | step 9: a conflicting head |
| `no-fork-entry` | step 9: a base whose workflows lack the fork entry |
| `pre-denial` | step 9: a held run created before the denial reached its base |
| `no-denial-at` | step 9: a held run on a base with no `denial_at` |
| `expired` | step 9: an expired run |
| `no-head-repo` | step 9: no head repository |
| `no-run` | step 9: no run |
| `edit-run-only` | step 9: only an edit's run |
| `no-tests` | step 9: no run ran the tests |
| `drill` | step 7: a drill of another issue |
| `no-hold` | step 10: the no-hold comment |
| `not-held` | step 10: the not-held comment |
| `closed` | step 18: the closed state |
| `ceiling` | the coverage comment |
| `time-reserve` | the time notice when the reserve of an owed first decision is spent |
| `time-total` | the time notice when the run-read total of a head reaches 30 minutes |
| `verdict-owed` | a verdict that the head still waits for, whose retry commissions no new reviewer task |

## One write

1. Write the `pending` line on the fork record.

2. Send the POST with `legion gh-journal curl` under `GITHUB_WRITE`, as `skill://legion-controller/references/fork-contributions-steps.md` says.
   A turn that stops after the POST and before step 3 can leave one more copy of the body on the pull request.
   Each such stop can add one copy, and no more.

3. When GitHub answers with the comment or the review that it made, write the outcome line of the purpose: `decision`, `notice` or `verdict`.

A `pending` line is open until an outcome line or a `superseded` line names its `id`.

## An open pending line

An open `pending` line is no decision, and the pull request stays due.
At the next turn past the spacing, decide the pull request again from GitHub's current state, by the same steps.
Do this before you use a stored body.
That decision gives the purpose, the conditions and the drill key that apply now, at the current head, base, state and runs.
Compare it with the `pending` line:

- **All the same:** post the stored body again, unchanged, by step 2 of "One write", then write the outcome line of that answer.
  The first POST can have landed, so two copies of the same approved text can stand.
  Delete neither.

- **A field changed, or the write no longer applies:** write `superseded`, and post nothing of the stored body.
  Then decide the current state as a new write.

Read no comment list to find a copy that landed.
This protocol adds no request class, no cap and no tolerance.

## The first decision

When more than one write can be the first decision, the first decision is the earliest of two.
One is an approval of an applicable held run after the diff read.
The other is a comment of purpose `decision` that was valid when GitHub took it, also when a later change supersedes it.
Use a comment's GitHub `created_at`, never the record's time or the journal's local `response_at`.
For an approval, retain its own response `Date` as the exact UTC `at`, including during recovery.
Never replace that retained exact time with a later bound or unknown time.
Without that retained header, an approval's exact time is unknown.
Recovery may use the earliest `created_at` from that run's existing jobs read as `no_later_than`.
Use this inference only while recorded live evidence establishes the premise: a real held run has zero jobs.
If a held run has jobs, or no job supplies `created_at`, record unknown time with its reason.
A bound at or before D proves on-time approval.
A bound after D proves neither on-time nor late approval: record unknown timeliness.
Never put a bound in `at`, infer a local time, or add a request or journal column for it.
The production check reads the comments of the `GITHUB_WRITE` App on the pull request, for a copy whose answer the fork record does not hold.

The due rule (lists file, "Due"), step 14's verdict read and the production check read these lines.
