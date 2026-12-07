# Fork contributions: request bounds

Read this for the GitHub reads of `skill://legion-controller/references/fork-contributions.md`: their pages, the findings past a page, the filtered reads, and each change's caps.
`<owner>/<name>` is the brief's repository, `<n>` a pull request, `<sha>` its head, `<base>` its base branch and `<login>` the brief's owner login.

## Pages

- Read each list 100 a page, every page, however long.
  The brief's page caps never stop a read.

- The runs at a head, newest first, count one page of 100.
  So do the jobs of each `ci-fork.yaml` run that step 9 reads, each check-runs read by name, and any reviews list that no filtered read can replace, which no step reads.

- A list past its cap or its one page, or a head with more `ci-fork.yaml` runs that are not held than the brief's `ci_fork_jobs_runs_per_head`, is step 9's finding.
  Append to the day's journal file, after the unit's close, `{"list_finding":{"unit":"<unit>","list":"<open|closed|runs|jobs|checks|reviews|ci_fork_runs>","total_count":"<n>","cap":"<n>","pages":"<n>"}}`, numbers as decimal strings.
  For `ci_fork_runs`, `total_count` is the runs at the head that are not held, `cap` that brief number, and `pages` the jobs pages the unit read.
  Send the finding to the brief's destination, and name it in the daily report.

## Filtered reads

Read no unfiltered list where a filtered read answers the question.

- The required checks, at steps 5 and 14, by name: the `required_status_checks` of `gh api repos/<owner>/<name>/rules/branches/<base>`, then for each name one `gh api 'repos/<owner>/<name>/commits/<sha>/check-runs?check_name=<check>&per_page=100'`.

- Step 14 reads, in one query, the owner's effective decision, the technical review (the latest review by its author, beside the verdict on the fork record), the code-owner approval (`reviewDecision`) and the merge path's state.
  `<app>` is the brief's technical-review author: the bot login the route's writes post as, `<app-slug>[bot]`, the form the `author:` filter takes.
  In the answer, `author.login` drops the `[bot]`:

```text
gh api graphql -f query='{ repository(owner: "<owner>", name: "<name>") { pullRequest(number: <n>) { headRefOid reviewDecision isInMergeQueue mergeQueueEntry { state } ownerDecision: reviews(author: "<login>", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state commit { oid } } } technical: reviews(author: "<app>", last: 1) { nodes { state commit { oid } } } } } }'
```

## Caps of one change

- The head, state and base: at most 4 reads, the first and the rereads of steps 10, 12 and 14.
  Each reconcile's one state read of a registered subject is in this class.

- Step 14's query: at most twice, its read and its reread.

- One approval for each held run, and at most 3 comments or reviews: a closed-state comment, the review, and the comment for a refused review.

- Merge-path actions: an enqueue, and a dequeue when the owner's approval of the queued head ends.

The diff, the files and the commits come by `git fetch`, which is no API request.
