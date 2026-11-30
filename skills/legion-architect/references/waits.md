# Recording a wait on other work

Record a wait by what it holds, and record nothing for an order that holds nothing.

- **Start prerequisite.** The issue needs another issue's finished work before it can start: set its `blocked_by` list as `skill://dispatch`, "Choosing what to work on", says.
  A blocker's close is its Dispatch issue reaching `done`, not a merge or a deploy: pick a blocker whose close is the fact the issue needs.
  Legion starts the issue once its blockers close.

- **Merge order.** The issue needs nothing of the other issue to start, but its pull request must merge after the other's: set its `merge_after` list (`--merge-after`).
  Legion starts it at once, and the repository's `merge-window` check holds only its merge until the other issue's merge completes.
  The window ranks that other issue at least as high as the work waiting for it, so move no board rank for the order.
  Give the two issues separate pull requests: one entry of the merge queue cannot merge one before the other.

- **List order only.** Two siblings listed in an order, with neither needing the other: record no link.

Dispatch writes `merge_after` only where the repository runs a merge window that enforces it, and refuses it elsewhere with `409 MERGE_ORDER_UNAVAILABLE`, changing nothing.
There, record the order as `blocked_by` only when it must hold, and say in the issue's spec that the start waits for the order alone.

## Existing links

Keep each existing `blocked_by` link that holds an apply or deploy order as it stands: Dispatch records no apply order yet.

To turn a `blocked_by` link that holds only a merge order into `merge_after`, read the issue, then send both whole lists in one write with the sequence you read: `--blocked-by` for each prerequisite that stays (`--clear-blocked-by` where none does), `--merge-after` for each order, and `--expected-sequence <N>`, `N` from the `Sequence:` line of `dispatch read`.
Say in a comment on the issue which fact shows that only the merge waits.
Dispatch refuses the whole write if the issue changed after your read.

## Folding a child

End a fold with `dispatch fold --issue <child> --into <carrier> --reason '<why>'`, not a plain `done`.
It gives the carrier the child's `merge_after` targets, makes each issue that waits on the child wait on the carrier in the same list, and closes the child only once both hold.
When it stops on a refusal, the child stays open: fix what the refusal names, then run it again.
