# Planted cases and programs of the tester of INFRA-10502

Not for a merge. Each patch plants one change that the guard must refuse, or must pass.

- `groups.txt`: the nine groups. `go24.sh <group> <full commit>` runs one on the cluster; `run_cases24.py` holds the words that each case expects.
- `gen24b.py <commit>` makes the patches of `p24/`; `applies.sh <commit>` says whether they apply.
- `head13.sh`, `helper.sh`, `edited.sh`, `seven.sh`, `mutants.py`: runs in the pod, each on a worktree of the commit.
- `faults/`: programs that merge two tables by `packages/envoy/internal/dispatch/store/README.md`, section Merging two tables. `final.sh` runs them all, with one repair taken out at a time.
