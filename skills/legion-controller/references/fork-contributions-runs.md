# Fork contributions: the run read

Read this for step 9's run read in `skill://legion-controller/references/fork-contributions.md`: `legion fork-runs`, its results, the time rules of an owed first decision and of follow-up work, the run age, and the fixed words of the comments about runs.
`<owner>/<name>` is the brief's repository, `<sha>` a head, and D the pull request's first-decision deadline on its fork record.

## The read

- Read the runs at a head with `legion fork-runs --repo <owner>/<name> --head <sha> --until <RFC 3339>`, with `LEGION_GH_JOURNAL_UNIT` set, since it reads through `legion gh`.
  It prints one JSON object with its `runs` (each `id`, `name`, `path`, `event`, `status`, `conclusion`, `created_at`, `html_url` and `head_sha`) and its `result`: `complete`, `time` when `--until` stops a request or a search is short, or `ceiling` when a one-second slice still returns 1,000, so that no slicing can recover it.
  A search is short when its distinct run ids are fewer than the smaller of its `total_count` and 1,000: an empty page, a page with fewer runs than its place needs, or a page that repeats ids.
  A short search leaves its slice incomplete.
  The read cannot tell which runs GitHub left out.
  `--until` bounds every request: the command sends no request after it, and a `--until` already past reads nothing and returns `time`.
  Each call starts at the search's first page, with no resume from an earlier call.
  Write the call's result and read time on the fork record.

- Keep each run whose `path` starts `.github/workflows/ci-fork.yaml`.
  GitHub gives a held run `completed` with the conclusion `action_required`.
  A run is in flight at `queued`, `in_progress`, `waiting`, `pending` or `requested`.

- The jobs of a `ci-fork.yaml` run that is not held, and of no other run: `gh api --paginate 'repos/<owner>/<name>/actions/runs/<id>/jobs?per_page=100'`.
  Step 10 uses the jobs that step 9 read, and reads none.
  A run ran `ci` when a job `ci` or `ci / …` ended `success` or `failure`, and skipped it when each such job reads `skipped`.
  A run started at the earliest `started_at` of its jobs.

- GitHub returns at most 1,000 results for a run search filtered by `head_sha` or `created` (https://docs.github.com/en/rest/actions/workflow-runs#list-workflow-runs-for-a-repository).
  When a search at a head returns 1,000, `legion fork-runs` splits it by `created` time, halves each slice that still returns 1,000, and removes duplicates by run id.
  Its extra requests, the `created` slices, are the overflow finding, printed above the bound.

## An owed first decision

D less 2 minutes starts the reserve for the decision's write.

- A first decision is an approval of an applicable held run after the diff read, or a comment that names a concrete condition preventing approval: a refusal, step 7's drill comment, a step 9 branch comment from a `complete` list, step 10's comment, step 18's closed-state comment, or the coverage comment on `ceiling`.
  The time notice is never one.
  Read its time as `skill://legion-controller/references/fork-contributions-record.md#the-first-decision` says.
  Preserve an approval response's retained `Date`.
  Without it, recovery may establish only the explicit jobs-created upper bound, or unknown time with a reason.

- While the reserve is not spent, `--until` is the earlier of D less 2 minutes and the turn's end (its start plus `controller_wake_interval_seconds`), or, when the turn's end has passed, the earlier of D less 2 minutes and now plus 5 minutes.

- On `complete`, the branches of step 9 decide.
  On `ceiling`, post the coverage comment.
  On `time` at the turn's end or from a short search, the next turn reads the head again.

- Once the reserve is spent (now at or after D less 2 minutes) with no first decision, or a read stops at D less 2 minutes with `time`, post the time notice once, with the finding.
  The first decision stays owed, and the reads after that use follow-up cutoffs: the turn's end, or now plus 5 minutes once it has passed.

- At D, with no first decision, write the late mark on the fork record.
  An exact first-decision time after D is late, and the production check reports and fails it.
  An approval's upper bound at or before D proves on time.
  An upper bound after D leaves timeliness unknown, never late.
  Never post again a first decision that the fork record holds.
  For a `pending` line with no outcome line, do as `skill://legion-controller/references/fork-contributions-posts.md` says.

## Follow-up work

This is a later head, or a new run at a decided head.

- `--until` is the turn's end, or now plus 5 minutes when the turn's end has passed.

- On `ceiling`, post the coverage comment at once.

- On `time`, add that call's read time to the head's total on the fork record.
  The next turn reads the head again.
  When the total reaches 30 minutes with no `complete`, post the head's time notice once, with the finding, and go on reading the head at each turn, under the spacing rule.

- Post the time notice at most once on a head.
  A `pending` line of purpose `notice` counts as that once, and only the posts file's retry of that line posts it again.
  A head that got the notice while its first decision was owed gets no second one.
  The reads made while its first decision was owed do not count toward that total.

- Every new head keeps its own run decision and technical read, due with no first-decision deadline of its own.

## In every case

- A held run that the list shows is approved after the diff read, whatever the result.

- The no-run, edited-only and no-tests branches, and step 10's "none held", use only a `complete` list.

- The time notice is never a first decision, and never a head's run decision.

- Neither the coverage comment nor the time notice is a technical read, so the head's technical read stays due.

- Each one's finding goes to the brief's destination.

## Run age

Step 9 refuses these runs, each with its request:

- A held run was created before the denial reached its base when its `created_at` is earlier than that base's `denial_at`.
  The activation record holds `denial_at` (`skill://legion-controller/references/fork-contributions-lists.md#activation`).
  Ask for a new push.

- A base with no `denial_at` has no proof that the denial reached it.
  Ask for a new push or a retarget for each held run on it.

- A run is expired when its `created_at` is more than 30 days ago, or when it concluded `failure` with GitHub's approval-expired annotation.
  GitHub expires a held run after 30 days: "Workflow runs that have been awaiting approval for more than 30 days expire" (https://docs.github.com/en/actions/how-tos/manage-workflow-runs/approve-runs-from-forks).
  Ask for a new push.

## The run texts

A comment keeps its fixed words as written:

- no run (step 9): "no run of the fork entry (`ci-fork.yaml`) exists at this head"

- an edit's run (step 9): "only an edit's run exists at this head, and the tests did not run"

- no hold (step 10): "The CI runs at `<sha>` started without a hold, so this route approved none of them: <link to each run>.
  The route read the diff after they started.
  A technical review of this head follows."
  Its middle sentence stands only when a run started before the fork record's diff read.

- not held (step 10): "The CI runs at `<sha>` are not held: <link to each run>.
  A technical review of this head follows."

- The coverage comment, on `ceiling`:
  "This head has more workflow runs than GitHub lists, so the route cannot read them all.
  Push a new commit to start a new set of runs."

- The time notice:
  "The route could not finish reading the workflow runs of this head in time.
  It goes on reading at its next turns, and it approves each held run that it finds, after the diff read."
