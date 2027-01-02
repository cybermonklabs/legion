"""body4.py <directory>: brings body.final.md to the merge of main that splits evaluator.go; writes body.m5.md."""
import sys
d = sys.argv[1]
t = open(f"{d}/body.final.md", encoding="utf-8").read()
new = open(f"{d}/m5.commit").read().strip()
def once(a, b):
    global t
    if t.count(a) != 1:
        sys.exit(f"{t.count(a)} matches: {a[:90]}")
    t = t.replace(a, b)
once("- **At this head,** these targets passed on the cluster before the push, all 76 of them (run `20270102T034647Z-c6726dfa0ea3-befb`): `mergewindow_test`, `mergewindow_check_states_test`, `mergebotgithub_test`, `store_test`, `advisorystore_test` and `//packages/envoy:go_vet_linux`, each with every part. `ci` had not finished when this text was written.\n  - The head merges `main` at `5b98d729`.",
"""- **At this head, the merge of `main` at `f4b71830`, no test had run when this text was written.** `ci` is the first to compile it. The suites that `ci` does not run on a pull request run on the cluster at this commit: `mergewindow_test`, `mergewindow_check_states_test`, `mergebotgithub_test`, `store_test` and `advisorystore_test`.
  - #22338 split `mergewindow/evaluator.go` into five files. Git showed a conflict in that file alone. Nine statements of this change stood in the new files, on the old tables again. They are on the new tables now.
  - The lines that this change adds and removes in the five files are the lines that it added and removed in `evaluator.go` at `c6726dfa`, where the tests below ran. The only others are two imports that `post_plan.go` no longer needs. I compared both lists with `diff`.
  - Each declaration of `mergewindow`, `mergebotgithub`, `delivery`, `store` and `advisorystore` was compared with both sides of the merge. None was changed on both sides.
- **At `c6726dfa`, the commit before this head:** `ci` passed. These targets passed on the cluster, all 76 of them (run `20270102T034647Z-c6726dfa0ea3-befb`): `mergewindow_test`, `mergewindow_check_states_test`, `mergebotgithub_test`, `store_test`, `advisorystore_test` and `//packages/envoy:go_vet_linux`, each with every part.
  - It merges `main` at `5b98d729`.""")
once("  - The last commit changes only the header of", "  - That commit changes only the header of")
once("#22035 corrected it on `main`, and the newest merge brings that in.", "#22035 corrected it on `main`, and the next merge brought that in.")
once("- **At `d19378dc`, the merge of `main` before the newest one:**", "- **At `d19378dc`, the merge of `main` before that:**")
once("Two more merges of `main` follow. Between them, one commit gives the journal's lock its limit of one second, and the last commit corrects the header of the migration.",
     "Three more merges of `main` follow. After the first, one commit gives the journal's lock its limit of one second. After the second, one commit corrects the header of the migration. The third takes this change into the five files that #22338 made of `evaluator.go`.")
once("(`check_write_budget.go`, `evaluator.go`, `evaluator_state.go`, `publisher.go`, `check_publisher.go`)", "(`check_write_budget.go`, `evaluator.go`, `conflict_answers.go`, `post_verdicts.go`, `evaluator_state.go`, `publisher.go`, `check_publisher.go`)")
once("none of the migrations that `main` (`5b98d729`) has", "none of the migrations that `main` (`f4b71830`) has")
once("head `c6726dfa0ea303c5b6a6ada06785879c6e6855a5`", f"head `{new}`")
open(f"{d}/body.m5.md", "w", encoding="utf-8").write(t)
