# item-alone.sh

Puts the form on the tree in which a row about a pull request takes its keys from the item alone, renders it, compares every stored key before and after, writes a check and a push at the same time, runs the tests that the form touches, and times the writes of a pull request at production's size.

Tools: `go`, `psql`, `git`, `python3`.
Cases: `version`, `render`, `cases`, `overlaps`, `tests`, `measure`.

`render` renders for this trial alone. It applies `repair.patch` and `form.patch` to the commit and renders the item stage and then every stage of `store`, twice, on the Job's own tree. It leaves the result as `form.rendered.patch`.
Every other part runs on that render and renders nothing. So their results hold for the commit that merges only if its migrations are these: compare them with `form.rendered.patch`, or run `ITEM_STEPS="overlaps tests measure"` on the commit that is rendered already.

| What it shows | Part |
|---|---|
| The four merged rows without a head | `tests`: `TestTheTitleOfAMergedPullRequestWithoutAHeadHidesItAndNeverShowsIt` |
| The lock on a commit, in 20 orders of two sessions, and its control | `overlaps`; through the intake in `tests`: `TestRowsOfACommitAndThePushThatBringsItAgree`, `TestABatchAndAPushOfTheSameTwoCommitsBothEnd` |
| `first_unread_at` is the time of the write and not of its settlement | `tests`: `TestAnItemIsUnreadFromTheWriteAndNotFromItsSettlement`, `TestAnItemHoldsWhenItWasFirstUnread` |
| The stored commits of an item, by each way to make one | `tests`: `TestNoCommitIsLostWhileTheFillRuns`; `cases` 6m to 7e, and its control |
| The time of each write, and what the lock costs | `measure` |
