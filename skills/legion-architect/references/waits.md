# Recording a wait on other work

Record a wait by what it holds, and record nothing for an order that holds nothing.

- **Start prerequisite.** The issue needs another issue's finished work before it can start: set its `blocked_by` list as `skill://dispatch`, "Choosing what to work on", says.
  A blocker's close is its Dispatch issue reaching `done`, not a merge or a deploy: pick a blocker whose close is the fact the issue needs.
  Legion starts the issue once its blockers close.

- **Merge order.** The issue needs nothing of the other issue to start, but its pull request must merge after the other's.
  Set its `blocked_by` list, as for a start prerequisite: Legion holds its start until the other issue is `done`, which comes after the other's merge.
  Set its `merge_after` list (`--merge-after`) instead only where the repository's merge window enforces merge order.
  There Legion starts the issue at once, and the repository's `merge-window` check holds only its merge until the other issue's merge completes.
  The window ranks that other issue at least as high as the work waiting for it, so move no board rank for the order.
  Give the two issues separate pull requests: one entry of the merge queue cannot merge one before the other.

- **List order only.** Two siblings listed in an order, with neither needing the other: record no link.

Where the repository's merge window does not enforce merge order, Dispatch refuses `merge_after` with `409 MERGE_ORDER_UNAVAILABLE` and changes nothing.
On that refusal, record the wait as `blocked_by`, and write no other `merge_after` in your tree: Dispatch refuses each one the same way.

## Existing links

Keep each existing `blocked_by` link that holds an apply or deploy order as it stands: Dispatch records no apply order yet.

Where the repository's merge window enforces merge order, turn a `blocked_by` link that holds only a merge order into `merge_after`: read the issue, then send both whole lists in one write with the sequence you read: `--blocked-by` for each prerequisite that stays (`--clear-blocked-by` where none does), `--merge-after` for each order, and `--expected-sequence <N>`, `N` from the `Sequence:` line of `dispatch read`.
Say in a comment on the issue which fact shows that only the merge waits.
Dispatch refuses the whole write if the issue changed after your read.

## Folding a child

End a fold with `dispatch fold --issue <child> --into <carrier> --reason '<why>'`, not a plain `done`.
It gives the carrier the child's `merge_after` targets, makes each open issue that waits on the child wait on the carrier in the same list, and closes the child only once both hold.
It does not carry the child's own `blocked_by`: give the carrier each start prerequisite of the child it still needs, with `--blocked-by`, before the fold.
A closed issue that still names the child keeps its link, since a closed issue waits on nothing.
When it stops on a refusal, the child stays open: fix what the refusal names, then run it again.
When `dispatch fold --help` answers that there is no such command, the pod's `dispatch` is older than the fold: make its writes by hand, as your role's rules for ending a child say.
