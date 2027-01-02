# Run-or-carry list for `c919774930c7`, against `6efdefba4ec7`

`c919774930c7` is one commit on top of `6efdefba4ec7`. The whole difference is in `repair.diff`. The words of the three checks are in `checks.txt`.

| Part | At `6efdefba4ec7` | At `c919774930c7` | My reason |
| --- | --- | --- | --- |
| `c-next-cut`: the real cut, its proof, the two controls on the comment | no run | **run** | The cut decides on deleted files before it starts, and that code changed |
| `c-next-cut`, negative control: the command of #21983 stops at the renumbered migration, and then refuses the comment | carry from `1e7de6a033b3` | **carry** | Step 1 is the command of #21983 alone. Step 2 adds `covered.go` of `1e7de6a033b3`, so no line of the repair runs |
| `c-same-bytes`, with its control of one more seeded row | run | **carry** | A set in which `main` deleted no file leaves the list of lost files empty, and then each changed line gives the old result. `cutBaseline` and the proof did not change |
| `c-no-silent-loss`: sets with clocks (also rounded, with the real wait), comments, `REVOKE`s, sequences, server zone, short timeout, a disabled trigger of a foreign key, and each set without its form | run | **carry** | The same. No set of these deletes a file |
| `c-no-silent-loss`: sets with a migration that `main` deleted or moved | run, old rule | **run** | This is the rule that changed |
| Breaks of the code, to see if a test notices: the new rule, the later runs, the comments, the argument types, the timeout | no run | **run** | New tests and new code |
| `c-no-silent-loss`, negative control: the command of #21983 gives a proven baseline that lacks the work | carry from round 1 | **carry** | The old command alone |
| `baseline_test`, the target that the check names | CI | **run** | Its tests and its library changed |

Read by an independent agent (CarryReader, 14:41Z): each carry holds once its run at `6efdefba4ec7` ends as wanted. It corrected the reasons and named the last two rows.
