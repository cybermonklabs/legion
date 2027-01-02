# Planted cases and programs of the tester of INFRA-10502

Not for a merge. Each patch plants one change that the guard must refuse, or must pass.

- `groups.txt`: the eleven groups. `go24.sh <group> <full commit>` runs one on the cluster; `run_cases24.py` holds the words that each case expects.
- `gen24b.py <commit>` makes the patches of `p24/`; `applies.sh <commit>` says whether they apply.
- `podnew.sh <worktree> <commit>` runs the pod's cases, with `mutants2.py` and `helper2.sh`; the other scripts are older runs, each on a worktree of the commit.
- `faults/`: programs that merge two tables by `packages/envoy/internal/dispatch/store/README.md`, section Merging two tables. `final.sh` runs them all, with one repair taken out at a time.
- `up24d15a/` and `up24d15b/`: the 23 cases for the last head of #20832, each group with its own `run_cases.py`. That program also asks whether `ci` selects `bun_test_dispatch` for a changed declaration of a command.
- `reader22/`: the list of the 63 cases, which of them ran at that head and which were carried, and the change that the list was judged by.
- `up24d15c/`: 25 more cases of commands, most of them without a declaration, for the same head. The copies use the sentence that `issues` and `parent-approve` have there; when those sentences change again, change these patches too.
- `rec22/`: the text of the record of `c-kinds`.
- `up24d16/`: eight copies of the new first sentences of `issues` and `parent-approve`, for the small pull request after #20832. The patches in `up24d15c/` copy the older sentences.
- `upfast/` and `gofast.sh <times|0|1> <full commit>`: 16 breaks of the check of owner functions, each judged by the old form of its six tests (`old_form.go.txt`) and by the form at the commit, and four timed runs of the whole target.
- `up24d17/`: three cases for the merge of main into #20832 (0ce1b6cf5c). `store_unplugged` takes the read of the kinds out of `store_test.go`; the patch of that name in `p24/` no longer fits.
- `rec30/`: the list of what to run or carry at that merge, and the text of the record of `c-kinds`. `cmp15.py <old log> <new log>` compares two runs of one group, case by case.
- `es/plant.py`: a new command with no words, in both lists of commands without a declaration, run against `dispatch-command.test.ts` in a scratch copy of the head.
