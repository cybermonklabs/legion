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

- The required checks, at steps 5 and 14, by name: the `required_status_checks` of one read of `gh api repos/<owner>/<name>/rules/branches/<base>`, then for each name one `gh api 'repos/<owner>/<name>/commits/<sha>/check-runs?check_name=<check>&per_page=100'`.

- The owner's decision is read by `reviews(author:)`, and the technical verdict by the node id the fork record holds.

- Step 14 reads, in one query, the owner's effective decision, the code-owner approval (`reviewDecision`), the merge path's state, and the technical verdict: the one public object the fork record names, by `node(id:)`, the `node_id` of the review's or the fallback comment's REST answer.
  That object must have as its author the brief's technical-review author, which GraphQL gives as a `Bot` whose `login` drops the `[bot]` that the `reviews(author:)` filter takes.
  It must name the current head, a review in its `commit` and the fallback comment in its text, and carry the verdict the record holds.
  A missing or mismatched object holds the merge-path action, and makes the head due for its technical read.
  `reviews(author:, last: 1)` finds no plain comment, so it is not the verdict read.
  The query:

```text
gh api graphql -f query='{ repository(owner: "<owner>", name: "<name>") { pullRequest(number: <n>) { headRefOid reviewDecision isInMergeQueue mergeQueueEntry { state } ownerDecision: reviews(author: "<login>", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state commit { oid } } } } } verdict: node(id: "<node id>") { __typename ... on PullRequestReview { author { __typename login } commit { oid } body } ... on IssueComment { author { __typename login } body } } }'
```

- When `reviewDecision` is `null`, because the base's rules require no review, each code owner that `.github/CODEOWNERS` names for a changed path is read with the owner-decision read by that login, as one more alias of the same query.
  A team owner, which that read cannot filter, is a finding, and holds the merge-path action.

## Caps

- The head, state and base of one change: at most 4 reads, the first and the rereads of steps 10, 12 and 14.
  Each reconcile's one state read of a registered subject is in this class.

- The base's rules: one read a change, and one each turn for each owner-approved head that waits.

- Step 14's query: at most twice a change, its read and its reread just before a submission, and one each turn for each owner-approved head that waits.

- One approval for each held run, and at most 3 comments or reviews a change: a closed-state comment, the review, and the comment for a refused review.

- Merge-path actions: at most 2 for each approved head, an enqueue and a dequeue when the owner's approval of the queued head ends.
  The owner's approval after a dequeue is a new change.

The diff, files and commits come by `git fetch` into the scratch clone.
Step 2 reads the opt-in heading of `CONTRIBUTING.md` from the default branch.
Steps 8 and 9 read policy and workflows from the pull request's base in that clone.
These clone reads make no API request.
The base carries the fork entry when `git -C <clone> cat-file -e refs/base/<base>:.github/workflows/ci-fork.yaml` exits 0.
