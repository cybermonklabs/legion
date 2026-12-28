# item-alone.sh

Puts the form on the tree in which a row about a pull request takes its keys from the item alone, renders it, compares every stored key before and after, writes a row and what it finds by a value at the same time, runs the tests that the form touches, and times the writes of a pull request at production's size.

Tools: `go`, `psql`, `git`, `python3`.
Cases: `version`, `render`, `cases`, `overlaps`, `tests`, `measure`.

`render` renders for this trial alone. It applies `repair.patch` and `form.patch` to the commit and renders the item stage and then every stage of `store`, twice, on the Job's own tree. It leaves the result as `form.rendered.patch`.
Every other part runs on that render and renders nothing. So their results hold for the commit that merges only if its migrations are these: compare them with `form.rendered.patch`, or run `ITEM_STEPS="overlaps tests measure"` on the commit that is rendered already.

| What it shows | Part |
|---|---|
| The four merged rows without a head | `tests`: `TestTheTitleOfAMergedPullRequestWithoutAHeadHidesItAndNeverShowsIt`; `cases` 3a, where the head's end adds the project that the title names |
| The lock on a commit, in every order of two sessions, and its control | `overlaps`; through the intake in `tests`: `TestRowsOfACommitAndThePushThatBringsItAgree`, `TestABatchAndAPushOfTheSameTwoCommitsBothEnd` |
| The same for a pull request's number, the issue that a text names, and the address that a text cites | `overlaps`; in `tests`: `TestRowsThatNameAPullRequestAndItsFirstWriteAgree`, `TestAPullRequestAndTheIssueThatItNamesAgree`, `TestTheWordsThatCiteAnAddressAndTheLinkToItAgree` |
| An issue that is created after the pull request that names it, and its control | `tests`: `TestAnIssueClaimsThePullRequestThatNamedItsKeyBefore` |
| A batch and a push that wait for each other over a commit both end, and nothing is stored twice | `tests`: `TestABatchAndAPushOfTheSameTwoCommitsBothEnd`; the product's own second try in `TestACIMessageThatPostgresDeadlockedIsAppliedOnItsNextAttempt`, `TestAHeadWritePostgresDeadlockedIsAppliedPastTheDeliveryCap` |
| `first_unread_at` is the time of the write and not of its settlement, and that of the stored head where the fill makes the item | `tests`: `TestAnItemIsUnreadFromTheWriteAndNotFromItsSettlement`, `TestAnItemHoldsWhenItWasFirstUnread`, `TestTheKeyFillDatesUnreadWordsFromTheStoredHead` |
| The stored commits of an item, by each way to make one | `tests`: `TestNoCommitIsLostWhileTheFillRuns`; `cases` 6m to 7e, and its control |
| A row whose commit is stored and has no record yet is unread, before the fill and after a write of an older build, and its control | `tests`: `TestACheckOfAStoredCommitIsUnreadUntilItsItemIsMade`; the orders with an older build in `overlaps` |
| A head or a delivery row whose claims are not settled is for a reader of every project alone, and its control | `tests`: `TestAStoredPullRequestIsHiddenUntilItsClaimsAreSettled` |
| A stored head whose claims a later link changes stays readable under the policy until its mark is settled, and the guard refuses it at once | `tests`: `TestTheGuardRefusesAMarkedPullRequestThatThePolicyStillShows` |
| After their own push or link, a member of the private project who does not see every project reads the head at once, and an outsider does not | `tests`: `TestAMemberReadsThePullRequestOfTheirOwnWriteAtOnce` |
| The time of each write, of a new issue that 0, 1 and 1,000 pull requests name, and what the locks and the look for a commit without a record cost | `measure` |

## Not closed

- **The title alone names a hidden issue.** Such a pull request is stored under a visible issue. Until it has an item, an outsider reads the rows about it that are unread, unless the hidden project names the repository. Its own head and delivery row are hidden. No project can turn private before the key fill has ended, so nobody meets this then.
- **A check that is stored before its head, where a build without the writer's mark stores the head.** The check keeps no project until the item worker settles that write. The check was readable before the head came, so the gap shows nothing new. In the pod, one settlement of two pull requests took 1.3 to 1.4 s.

- **A new pull request that a link attributes stays hidden from who does not see every project.** The attribution then reads no commits, and the passes leave them unread (`Reconcile.readsEveryWord` is off), so its claims stay unread. This rule is older than the form. Where the title or the branch names the issue, the webhook leaves the row readable, and its event with it.
- **A new pull request that an older build stores during a rollout.** An open page can miss its event until the page reads again. The commit's own notice wakes the item worker, so the wait is one settlement.

## Reads of a head that rest on the policy alone

Between a write that changes the claims and its settlement, these show what the policy showed before. None shows a title, a branch or a number.

| Read | For | What it shows of the head |
|---|---|---|
| `resolveResultCommit` | the writer of a CI result, about an issue it names | the repository, for a commit that the caller sent, and whether CI ran the named check there |
| `refuseUnknownCommit` | the writer of a result | the repositories of the issue's heads, in the stored result and in the refusal |
| `closeHeads` | who closes an issue | that the issue has a merged pull request, and which checks do not pass |
| `readThroughPullRequests`, `headStoredAt` | a result's write and read | nothing: they decide whether GitHub is asked |
