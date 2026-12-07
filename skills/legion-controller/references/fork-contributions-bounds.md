# Fork contributions: request bounds

Read this for the GitHub reads of `skill://legion-controller/references/fork-contributions.md`: their pages, the findings past a page, the run read, the filtered reads, and the caps.
`<owner>/<name>` is the brief's repository, `<n>` a pull request, `<sha>` its head, `<base>` its base branch and `<login>` the brief's owner login.

## Pages

- Read each list 100 a page, every page, however long.
  The brief's page caps never stop a read.

- The runs at a head, newest first, count one page of 100.
  So do the jobs of each `ci-fork.yaml` run that step 9 reads, each check-runs read by name, the base's rules, and any reviews list that no filtered read can replace, which no step reads.

- A list past its cap or its one page, or a head with more `ci-fork.yaml` runs that are not held than the brief's `ci_fork_jobs_runs_per_head`, is step 9's finding.
  Append to the day's journal file, after the unit's close, `{"list_finding":{"unit":"<unit>","list":"<open|closed|runs|jobs|checks|reviews|rules|ci_fork_runs|run_slices>","total_count":"<n>","cap":"<n>","pages":"<n>"}}`, numbers as decimal strings.
  For `ci_fork_runs`, `total_count` is the runs at the head that are not held, `cap` that brief number, and `pages` the jobs pages the unit read.
  For `run_slices`, the run read below, `total_count` is the runs `legion fork-runs` counts after duplicates are removed, `cap` is "1", and `pages` every page of the search and its slices.
  Send the finding to the brief's destination, and name it in the daily report.

## The run read

- Step 9 reads the runs at a head with `legion fork-runs --repo <owner>/<name> --head <sha> [--until <RFC 3339>]`, run with `LEGION_GH_JOURNAL_UNIT` set, since it reads through `legion gh`.
  It prints one JSON object: `complete`, `runs` (each `id`, `name`, `path`, `event`, `status`, `conclusion`, `created_at`, `html_url` and `head_sha`), `requests`, and `incomplete`, the slices left.

- GitHub returns at most 1,000 results for a run search filtered by `head_sha` or `created` (https://docs.github.com/en/rest/actions/workflow-runs#list-workflow-runs-for-a-repository).
  When a search at a head returns 1,000, `legion fork-runs` splits it by `created` time, halves each slice that still returns 1,000, and removes duplicates by run id.
  Its extra requests, the `created` slices, are the overflow finding, printed above the bound.

- The no-run, edit's-run and no-tests refusals of step 9, and step 10's none held, use only a list that `legion fork-runs` reports complete.

- A held run that the list shows may be approved after the diff read, complete or not, since its approval depends on no other run.

- Call it with `--until` the earlier of two times: the head's R2 deadline on the fork record less 10 minutes, and the turn's end, its start plus `controller_wake_interval_seconds`.
  When it returns `complete: false` at the R2 time, the same turn, before the R2 bound passes, posts this comment on the pull request as the first decision, and the finding goes to the brief's destination:
  "This head has more workflow runs than GitHub lists, so the route cannot read them all.
  Push a new commit to start a new set of runs."
  When it returns `complete: false` at the turn's end, the next turn reads on.

- A later head of a pull request whose R2 deadline has passed passes the turn's end alone as `--until`, so no call starts with its deadline past.
  When that call returns `complete: false`, the same turn posts the coverage comment as that head's decision.

## Filtered reads

Read no unfiltered list where a filtered read answers the question.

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

- Step 14's query: at most twice a change, its read and its reread.

- One approval for each held run, and at most 3 comments or reviews a change: a closed-state comment, the review, and the comment for a refused review.

- Merge-path actions: at most 2 for each approved head, an enqueue and a dequeue when the owner's approval of the queued head ends.
  The owner's approval after a dequeue is a new change.

The diff, the files and the commits, and the base's files that steps 2 and 9 read (the opt-in heading of `CONTRIBUTING.md`, and whether the base's workflows carry `ci-fork.yaml`), come by `git fetch` into the scratch clone, which is no API request.
The base carries the fork entry when `git -C <clone> cat-file -e refs/base/<base>:.github/workflows/ci-fork.yaml` exits 0.
