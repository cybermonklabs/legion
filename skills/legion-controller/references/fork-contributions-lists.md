# Fork contributions: activation, due work, the fork record and the lists

Read this for steps 3, 5 and 6 of `skill://legion-controller/references/fork-contributions.md`.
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

The activation record also holds `denial_at` for each base: when the denial of the fork entry reached that base.
For the default branch, it is the `merged_at` of the pull request that put `ci-fork.yaml` on it.
The production tester writes it with the activation's prerequisites, and you only read it (step 9).

## Due

A fork pull request inside the activation record's scope stays due while it has route work open:

- It has no first decision at its current head.
  A `pending` line with no outcome line is no decision.

- Its head, state, base or the owner's effective decision changed since its recorded decision, or it turned from draft to ready.
  Its fork record holds the change it last decided, so the event and reconcile paths decide each change once.

- Its current head was accepted, and a run at that head is held and not approved: a run of its first decision, a later one (an `edited` or a `ready_for_review` run), or no run yet (step 9).
  Read the runs at each accepted head every turn, under step 9's rule for a list past one page.

- Its current head, open or closed, has a first decision of any kind and no technical verdict, or one whose public object step 14 found missing or not matching, until the verdict is on the pull request and on its fork record.
  Or it is open and accepted, with a verdict and no owner ask.
  The next turn retries an open `pending` verdict line that still applies, as `skill://legion-controller/references/fork-contributions-posts.md` says, with no new reviewer task.
  Else it commissions a fresh review at the current head, or asks the owner.
  A closed pull request keeps its technical review, and its closed-state comment stays its first decision.

- The owner approved its current head, and that head waits for its technical verdict, its required checks, the code-owner approval or the merge path.
  Read those every turn until the head goes to the merge path, merges or closes, and read the current holds at each submission, never a copy.
  A hold that limits merges to named trees covers a fork pull request.
  While a hold covers it, send nothing, and name that hold on its fork record.

## The fork record

A fork record is an issue of your project, a child of the report issue, found or made by its pull request's external reference.
It is `in_progress` while the pull request is open, `done` once it closes, with no `legion` label and no route.
Repeated events reuse it.

Its comments are one line each, opening with its kind, each with its SHA: `seen` (head, state, base, draft or ready, the owner's decision and its commit, first seen, the lists that found it: the change last decided), `deadline` (its first-decision deadline D), `diff` (digest, time), `runs` (each id, status and conclusion), `read` (each `legion fork-runs` call's result and read time), `total` (the head's run-read time with no `complete`), `late` (the late mark at D with no first decision), `approve` (run, answer), `ask`, `owner`, `merge` (action, answer), `outside the scope`, or a line of the comment protocol: `pending`, `decision`, `notice`, `verdict` or `superseded`.
Those five take the forms of `skill://legion-controller/references/fork-contributions-record.md#the-lines`, the answer's node id, `created_at` and link among them.

The first-decision deadline D is activation plus 24 hours for each of the activation record's frozen pull requests, those that closed before activation included, and for every other pull request open at activation.
For a pull request opened after activation, D is its opening plus 24 hours.

## The lists

Read each list as `skill://legion-controller/references/fork-contributions-bounds.md` says.
A fork pull request reads `isCrossRepository` true, or no `headRepository`.

- **The open list:** every open pull request, oldest first, with its owner's effective decision, kept to the fork ones.
  That decision is the owner's latest review that is `APPROVED`, `CHANGES_REQUESTED` or `DISMISSED`, by the brief's owner login.
  A `COMMENTED` review changes nothing.
  The owner's approval holds only while that review is `APPROVED` and its commit is the current head.

- **The closed list:** every pull request closed or merged, newest update first, down to the cutoff, kept to the fork ones created after activation or open at it.
  The cutoff is the earlier of 25 hours before the turn and the start of the newest closed list unit, or of the activation time while none has closed.

- **Registered work:** each fork pull request in scope, closed ones included, whose unit or fork record has no first decision, or whose fork record has no technical verdict at its current head, its state read once (the head, state and base read).

- **The first day:** the record's pull requests that closed before activation.

- **Sources:** the fork record's `seen` line names each list that found the pull request by its name here: `open`, `closed`, `registered work` or `first day`, and `event <id>` for a delivery.
  A pull request whose registered unit, an event's or a reconcile's, holds no decision is found by `registered work`, also where you then work it under that unit's id.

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
