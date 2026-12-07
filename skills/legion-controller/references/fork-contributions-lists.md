# Fork contributions: activation, the due population and the lists

Read this for steps 3 and 5 of `skill://legion-controller/references/fork-contributions.md`.
`<owner>` and `<name>` name the brief's repository, `<login>` the brief's owner login, and `<n>` a pull request.

## Activation

The route is activated, the record's state `on` with its time, only after a recorded readiness proof.
The proof comes after the merge, once the native cache denial is in force on the default branch, while the record still reads `off`:

1. Take one run that GitHub holds (`action_required`), of a fork pull request by a returning outside contributor, at a head pushed after the denial took effect.
   A run from before the denial, or an expired run, does not count.

2. Run the whole procedure first: read the complete diff from a scratch clone, with policy from the trusted base.
   Refuse a diff under `.github/`, and take another run.
   Verify the native denial and the credential boundary for that run, and read the head SHA again just before the call.

3. Approve that one run through REST, with the implement write profile (`GITHUB_WRITE`), and approve nothing else.

4. Record on the brief's destination issue the pull request's number, its full head SHA, the run id, the diff read's verdict, the REST answer word for word, and the time.
   That record is the readiness proof and that pull request's first decision.
   Activation comes after it.

5. Record a refusal word for word, and send it to the brief's destination with the run untouched: the route stays `off`.

## Due

A fork pull request inside the activation record's scope stays due while it has route work open:

- It has no first decision at its current head.

- Its head, state, base or the owner's effective decision changed since its recorded decision, or it turned from draft to ready.
  Its fork record holds the change it last decided, so the event and reconcile paths decide each change once.

- Its current head was accepted, and a run at that head is held and not approved: a run of its first decision, a later one (an `edited` or a `ready_for_review` run), or no run yet (step 9).
  Read the runs at each accepted head every turn.

- Its current head, open or closed, has a first decision of any kind and no technical verdict, until the verdict is on the pull request and on its fork record.
  Or it is open and accepted, with a verdict and no owner ask.
  The next turn commissions a fresh review at the current head, or asks the owner.
  A closed pull request keeps its technical review, and its closed-state comment stays its first decision.

- The owner approved its current head, and that head waits for its technical verdict, its required checks, the code-owner approval or the merge path.
  Read those every turn until the head goes to the merge path, merges or closes, and read the current holds at each submission, never a copy.
  A hold that limits merges to named trees covers a fork pull request.
  While a hold covers it, send nothing, and name that hold on its fork record.

A fork record's comments are one line each, opening with its kind: `seen` (head, state, base, draft or ready, the owner's decision and its commit, first seen, the lists that found it: the change last decided), `diff` (digest, time), `runs` (each id, status and conclusion), `decision` (kind, time, link), `approve` (run, answer), `verdict`, `ask`, `owner`, `merge` (action, answer), each with its SHA, or `outside the scope`.

## Spacing

The list unit holds the lists and the reads of route work.
Register each unit of work on one due pull request, from an event or a reconcile, with `--subject` before its first request.
A pull request whose unit was registered less than half the tick interval earlier, complete or not, waits for the first turn past that spacing.
A pull request outside the due population gets no GitHub request.
Spacing, here and at step 2, reads the published journal's newest two days' files: each unit's start, `--subject` and close.

## The lists

Read each list 100 a page, every page, however long.
The brief's page caps never stop a read.
A list past its cap, or a runs or jobs list past its first page, is a finding: append to the day's journal file, after the unit's close, `{"list_finding":{"unit":"<unit>","list":"<open|closed|runs|jobs>","total_count":"<n>","cap":"<n>","pages":"<n>"}}`, numbers as decimal strings, send it to the brief's destination, and name it in the daily report.
A fork pull request reads `isCrossRepository` true, or no `headRepository`.

- **The open list:** every open pull request, oldest first, with its owner's effective decision, kept to the fork ones.
  That decision is the owner's latest review that is `APPROVED`, `CHANGES_REQUESTED` or `DISMISSED`, by the brief's owner login.
  A `COMMENTED` review changes nothing.
  The owner's approval holds only while that review is `APPROVED` and its commit is the current head.

- **The closed list:** every pull request closed or merged, newest update first, down to the cutoff, kept to the fork ones created after activation or open at it.
  The cutoff is the earlier of 25 hours before the turn and the start of the newest closed list unit, or of the activation time while none has closed.

- **Registered work:** each fork pull request in scope, closed ones included, whose unit or fork record has no first decision, or whose fork record has no technical verdict at its current head, its state read once (the head, state and base read).

- **The first day:** the record's pull requests that closed before activation.

- **Sources:** the fork record names each list that found the pull request.

The open list, every page:

```text
gh api graphql --paginate -f query='query($endCursor: String) { repository(owner: "<owner>", name: "<name>") { pullRequests(states: OPEN, first: 100, after: $endCursor, orderBy: {field: CREATED_AT, direction: ASC}) { totalCount pageInfo { hasNextPage endCursor } nodes { number createdAt updatedAt isCrossRepository isDraft baseRefName headRefOid headRepository { nameWithOwner } mergeable ownerDecision: reviews(author: "<login>", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state submittedAt commit { oid } } } } } } rateLimit { cost } }'
```

The closed list is that query without `--paginate`, with `states: [CLOSED, MERGED]`, `orderBy: {field: UPDATED_AT, direction: DESC}` and the nodes `number createdAt updatedAt closedAt mergedAt state isCrossRepository headRefOid headRepository { nameWithOwner }`.
Read it from no cursor, each next page with `-f endCursor=<the last endCursor>`, to the first page whose last `updatedAt` is older than the cutoff, or to no next page.

The first day, one query with an alias for each pull request, at most 100:

```text
gh api graphql -f query='{ repository(owner: "<owner>", name: "<name>") { p<n>: pullRequest(number: <n>) { state closedAt } } }'
```

Step 14 rereads the owner's decision with the open list's `ownerDecision` field under `pullRequest(number: <n>) { headRefOid … }`.
It reads the required checks, the `required_status_checks` of `gh api repos/<owner>/<name>/rules/branches/<base>`, at the head in `gh api --paginate 'repos/<owner>/<name>/commits/<sha>/check-runs?per_page=100'`.

## Caps

- A pull request past 10 pages of its reviews, or of the check runs at its head, gets a comment that names the cap, and no approval.

- The runs at a head, newest first, count one page of 100, and so do the jobs of each `ci-fork.yaml` run whose jobs step 9 or 10 reads.
  Read no jobs of any other run.

- Each change reads its head, state and base at most 4 times (the first read and the rereads of steps 10, 12 and 14), and the owner's decision at most twice.
  It makes one approval for each held run, at most 3 comments or reviews (a closed-state comment, the review, and the comment for a refused review), and merge-path actions: an enqueue, and a dequeue when the owner's approval of the queued head ends.
