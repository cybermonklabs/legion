# Fork contributions: request bounds

Read this for the GitHub reads of `skill://legion-controller/references/fork-contributions.md`: the journal units and their spacing, the pages, the findings past a page, the filtered reads, and the caps.
`<owner>/<name>` is the brief's repository, `<n>` a pull request, `<sha>` its head, `<base>` its base branch and `<login>` the brief's owner login.

## Pages

- Read each list 100 a page, every page, however long.
  The brief's page caps never stop a read.

- The runs at a head, newest first, count one page of 100.
  So do the jobs of each `ci-fork.yaml` run that step 9 reads, each check-runs read by name, the base's rules, and any reviews list that no filtered read can replace, which no step reads.

- A list past its cap or its one page, or a head with more `ci-fork.yaml` runs that are not held than the brief's `ci_fork_jobs_runs_per_head`, is step 9's finding.
  Append to the day's journal file, after the unit's close, `{"list_finding":{"unit":"<unit>","list":"<open|closed|runs|jobs|checks|reviews|rules|ci_fork_runs|run_slices>","total_count":"<n>","cap":"<n>","pages":"<n>"}}`, numbers as decimal strings.
  For `ci_fork_runs`, `total_count` is the runs at the head that are not held, `cap` that brief number, and `pages` the jobs pages the unit read.
  For `run_slices`, the run read's overflow (`skill://legion-controller/references/fork-contributions-runs.md`), `total_count` is the runs `legion fork-runs` counts after duplicates are removed, `cap` is "1", and `pages` every page of the search and its slices.
  Send the finding to the brief's destination, and name it in the daily report.

## Units and spacing

A reconcile is one list unit, with no subject, and one unit with `--subject` and `--reconcile` for each pull request it works.
An event is one unit with `--subject`.
Publish each unit's registration before its first request, and its journal after its close, with the commands of `skill://legion-controller/references/fork-contributions-journal.md`.
An event turn skips an event whose unit the journal holds: the next reconcile covers it.

The list unit holds the lists and the reads of route work.
Register each unit of work on one due pull request, from an event or a reconcile, with `--subject` before its first request.
A pull request whose unit was registered less than half the tick interval earlier, complete or not, waits for the first turn past that spacing.
Each reconcile works the owed first decisions first, earliest first-decision deadline first, before any follow-up work.
A pull request outside the due population gets no GitHub request.
Each turn, tick or start, skips its reconcile while the published journal holds a list unit registered less than half the tick interval earlier, complete or not.
The first turn past that spacing reconciles, and recovers missed work.
That spacing counts list units alone.
Spacing, here and at step 2, reads the published journal's newest two days' files, not only a local copy: each unit's start, `--subject` and close.

## Filtered reads

Read no unfiltered list where a filtered read answers the question.
Do not read pull request comment lists.
Read this route's prior decision and verdict node ID from its fork record.
A head with no recorded verdict node needs a fresh technical read, not a comment search.

- The required checks, at steps 5 and 14: the union of two lists of check names.
  One is the checks that the base's `CONTRIBUTING.md` in the scratch clone requires (`ci-ok` and `pr-title` in `cybermonklabs/legion`).
  The other is the `required_status_checks` of one read of `gh api repos/<owner>/<name>/rules/branches/<base>`.
  A base with no rules keeps the checks of its `CONTRIBUTING.md`.
  For each name, read `gh api 'repos/<owner>/<name>/commits/<sha>/check-runs?check_name=<check>&filter=all&per_page=100'`.
  The newest run of a name is its run with the largest `id`.
  A required check applies only when its newest run is `completed`, with the conclusion `success`.
  A failed, queued or running newest run, or no run, holds the merge-path action, and the head stays due.

- The owner's decision is read by `reviews(author:)`, and the technical verdict by the node id of the fork record's `verdict` line.

- Step 14 reads, in one query, the owner's effective decision, each code owner's decision, `reviewDecision`, the merge path's state, and the technical verdict: the one public object that the `verdict` line names, by `node(id:)`.
  That object must have as its author the brief's technical-review author, which GraphQL gives as a `Bot` whose `login` drops the `[bot]` that the `reviews(author:)` filter takes.
  It must name the current head: a review in its `commit`, a closed pull request's verdict comment in its text.
  It must carry the body of the `pending` line that the `verdict` line answers.
  A missing or mismatched object holds the merge-path action, and makes the head due for its technical read.
  `reviews(author:, last: 1)` finds no plain comment, so it is not the verdict read.
  The query:

```text
gh api graphql -f query='{ repository(owner: "<owner>", name: "<name>") { pullRequest(number: <n>) { headRefOid reviewDecision isInMergeQueue mergeQueueEntry { state } ownerDecision: reviews(author: "<login>", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state commit { oid } } } } } verdict: node(id: "<node id>") { __typename ... on PullRequestReview { author { __typename login } commit { oid } body } ... on IssueComment { author { __typename login } body } } }'
```

- The code owners: `.github/CODEOWNERS` and the changed paths come from the scratch clone.
  Read each user login that it names for a changed path by one more alias of that query: the `ownerDecision` read with that login.
  A code owner's approval never comes from `reviewDecision`, whatever it says: it names no commit, and the base's rules can keep an approval across a push.
  A code owner's approval applies only when that login's latest deciding review is `APPROVED` and its commit is the head.
  The owner's own login reuses `ownerDecision`.
  A team owner, which that read cannot filter, is a finding, and holds the merge-path action.

## Caps

- The head, state and base of one change: at most 4 reads, the first and the rereads of steps 10, 12 and 14.
  Each reconcile's one state read of a registered subject is in this class.

- The base's rules: one read a change, and one each turn for each owner-approved head that waits.

- Step 14's query: at most twice a change, its read and its reread just before a submission, and one each turn for each owner-approved head that waits.

- One approval for each held run.

- At most 3 comment or review POSTs a change, one head in one context, across every unit and every recovery: a closed-state comment, the technical verdict (a `COMMENT` review on an open pull request, a plain comment on a closed one), and the coverage or run-state comment.
  Every purpose counts, the time notice and each repeated POST among them: each `pending` line is one, as `skill://legion-controller/references/fork-contributions-posts.md#the-cap` says.

- Merge-path actions: at most 2 for each approved head, an enqueue and a dequeue when the owner's approval of the queued head ends.
  The owner's approval after a dequeue is a new change.

The diff, files and commits come by `git fetch` into the scratch clone.
Step 2 reads the opt-in heading of `CONTRIBUTING.md` from the default branch.
Steps 8 and 9 read policy and workflows from the pull request's base in that clone.
These clone reads make no API request.
The base carries the fork entry when `git -C <clone> cat-file -e refs/base/<base>:.github/workflows/ci-fork.yaml` exits 0.
