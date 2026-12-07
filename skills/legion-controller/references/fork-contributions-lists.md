# Fork contributions: the due population and the lists

Read this for step 5 of `skill://legion-controller/references/fork-contributions.md`, the reconcile: which fork pull requests are due, the lists that find them, the owner's effective decision, and the request bounds.
`<owner>` and `<name>` name the brief's repository, `<login>` the brief's owner login, and `<n>` a pull request.

## Due

A fork pull request inside the activation record's scope stays due while it has route work open:

- It has no first decision at its current head.

- Its head, state, base or the owner's effective decision changed since its recorded decision, or it turned from draft to ready.
  Its fork record holds the change it last decided, so the event path and the reconcile path decide each change once.

- Its current head was accepted, and a run at that head is held and not approved: a run of its first decision, a run held later at that head (an `edited` or a `ready_for_review` run), or no run yet (step 9).
  Read the runs at each accepted head every turn.

- Its current head, open or closed, has a first decision of any kind and no technical verdict, until the verdict is on the pull request and on its fork record.
  Or it is open and accepted, with a verdict and no owner ask.
  The next turn commissions a fresh review at the current head, or asks the owner, so a session that ended during the review loses nothing.
  A closed pull request keeps its technical review, and its closed-state comment stays its first decision.

- The owner approved its current head, and that head waits for its technical verdict, its required checks, the code-owner approval or the merge path.
  Read those and the merge path's holds every turn until the head goes to the merge path, merges or closes.

A fork record's comments are one line each, which these states read: `seen <sha> <state> <base> <draft|ready> <owner state@commit|none> first <time> found <lists>` (the change last decided), `diff <sha> sha256:<digest> <time>`, `runs <sha> <id>=<status>/<conclusion>…`, `decision <sha> <kind> <time> <link>`, `approve <id> <status> <answer>`, `verdict <sha> <link>`, `ask <sha> <ref>`, `owner <sha> <state> <link>`, `merge <sha> <action> <link>` or `outside the scope`.

## Spacing

The list unit holds the lists and the reads of route work.
Register each unit of work on one due pull request, from an event or a reconcile, with `--subject` before its first request.
A pull request whose unit was registered less than half the tick interval earlier, complete or not, waits for the first turn past that spacing.
A pull request outside the due population gets no GitHub request.
Spacing, here and at step 2, reads the registrations in the published journal's newest two days' files: each unit's start, its `--subject`, and whether it closed.

## The lists

Read each list 100 a page, every page, however long.
The brief's page caps never stop a read.
A list longer than its cap is a finding: record its `totalCount`, the cap and the pages past it in the unit, send the finding to the brief's destination, and name it in the daily report.
A fork pull request reads `isCrossRepository` true, or no `headRepository`.

- **The open list:** every open pull request, oldest first, with each one's owner's effective decision, kept to the fork ones.
  That decision is the owner's latest review that is `APPROVED`, `CHANGES_REQUESTED` or `DISMISSED`, by the brief's owner login.
  A `COMMENTED` review changes nothing.
  The owner's approval holds only while that review is `APPROVED` and its commit is the current head.

- **The closed list:** every pull request closed or merged, newest update first, down to the cutoff, kept to the fork ones created after activation or open at it.
  The cutoff is the earlier of 25 hours before the turn and the start of the newest closed list unit, or of the activation time while no list unit has closed.

- **Registered work:** each fork pull request in scope, closed ones included, whose unit or fork record has no first decision, or whose fork record has no technical verdict at its current head, its state read once.

- **The first day:** the activation record's pull requests that closed before activation.

- **Sources:** the fork record names each list that found the pull request.

The open list, every page:

```text
gh api graphql --paginate -f query='query($endCursor: String) { repository(owner: "<owner>", name: "<name>") { pullRequests(states: OPEN, first: 100, after: $endCursor, orderBy: {field: CREATED_AT, direction: ASC}) { totalCount pageInfo { hasNextPage endCursor } nodes { number createdAt updatedAt isCrossRepository isDraft baseRefName headRefOid headRepository { nameWithOwner } mergeable ownerDecision: reviews(author: "<login>", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state submittedAt commit { oid } } } } } } rateLimit { cost } }'
```

The closed list, from no cursor, each next page with `-f endCursor=<the last endCursor>`, to the first page whose last `updatedAt` is older than the cutoff, or to no next page:

```text
gh api graphql -f query='query($endCursor: String) { repository(owner: "<owner>", name: "<name>") { pullRequests(states: [CLOSED, MERGED], first: 100, after: $endCursor, orderBy: {field: UPDATED_AT, direction: DESC}) { totalCount pageInfo { hasNextPage endCursor } nodes { number createdAt updatedAt closedAt mergedAt state isCrossRepository headRefOid headRepository { nameWithOwner } } } } rateLimit { cost } }'
```

The first day, one query with an alias for each pull request, at most 100:

```text
gh api graphql -f query='{ repository(owner: "<owner>", name: "<name>") { p<n>: pullRequest(number: <n>) { state closedAt } } }'
```

Read each list with `LEGION_GH_JOURNAL_UNIT` set to the list unit.
Step 14 reads the owner's effective decision on one pull request again, in that pull request's unit:

```text
gh api graphql -f query='{ repository(owner: "<owner>", name: "<name>") { pullRequest(number: <n>) { headRefOid ownerDecision: reviews(author: "<login>", states: [APPROVED, CHANGES_REQUESTED, DISMISSED], last: 1) { nodes { state commit { oid } } } } } }'
```

## Caps

- A pull request past 10 pages of its reviews, or of the check runs at its head, gets a comment that names the cap, and no approval.

- Each turn reads the two lists, the first day's query, the runs at each accepted head that waits, and the checks, reviews and merge-path state of each owner-approved head that waits.

- Each change reads its head, state and base at most 4 times (the first read and the rereads of steps 10, 12 and 14), the owner's effective decision at most twice, and each run's jobs once.
  It makes one approval for each held run, at most 3 comments or reviews (a closed-state comment, the review, and the comment that stands for a refused review), and one enqueue.
