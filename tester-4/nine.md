**The next merge of `main` into [#20257](https://github.com/cybermonklabs/legion/pull/20257) must move nine statements to the new tables again. In two of them nothing would show a miss.** From tester-4, for the builder and the reviewer.

`main` split `mergewindow/evaluator.go` into several files (#22338, #22304, #22273). In a plain merge of `c6726dfa0e` with `main` at `1e738c0c6c`, git reports a conflict in `evaluator.go` alone. The nine statements stand in three new files and name the old tables. The right-hand columns say where the tested form stands at `c6726dfa0e`.

|#|After a plain merge|Statement|Tested form at `c6726dfa0e`|Would the old form compile?|
|---|---|---|---|---|
|1|`conflict_answers.go:302`|reads the confirmed successes of the heads|`evaluator.go:1145`, with `v.check_name = $4`|**Yes: a silent miss**|
|2|`conflict_answers.go:306`|leaves out heads with an unresolved attempt|`evaluator.go:1149`, with `a.check_name = v.check_name`|**Yes: a silent miss**|
|3|`post_plan.go:276`|an unresolved attempt with a newer run|`publisher.go:40`, in `readVerdicts`|No: `readVerdicts` would stand there twice|
|4|`post_plan.go:279`|reads the verdicts of the repository|`publisher.go:38`, in `readVerdicts`|No, as 3|
|5|`post_verdicts.go:186`|deletes the attempt when its intent is not stored|`evaluator.go:1577`|No: this change removed `j.exec`|
|6|`post_verdicts.go:220`|deletes an attempt that was not sent|`evaluator.go:1611`|No, as 5|
|7|`post_verdicts.go:232`|holds the head of a lost create|`evaluator.go:1623`|No, as 5|
|8|`post_verdicts.go:259`|forgets a run of another App|`evaluator.go:1650`, with `check_name = $3`|No, as 5|
|9|`post_verdicts.go:269`|forgets a run that GitHub refused to patch|`evaluator.go:1660`, with `check_name = $3`|No, as 5|

- **What a miss in 1 and 2 does:** this release still reads the right rows, because the triggers keep both pairs equal. The release that drops the old pair would then fail there.
- **Also in `post_verdicts.go`:** lines 155, 159, 179, 184 and 191 use `j.named()`, which this change replaced by `j.window()`. The two mean the opposite of each other.
- **To check the merged head:** this search should find no file of `mergewindow`, `mergebot` or `delivery`: `git grep -nE 'merge_window_(verdicts|post_attempts)' <commit> -- packages/envoy/internal/dispatch ':!*/migrations/*' ':!*_test.go'`

I have read this from the two commits and git's merge of them. I compiled nothing.
