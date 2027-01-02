# v-launch-workspace negative control

Each patch carries its own `Fault:` and `Expect:` lines. Each control was run with its patch (the named test red at the named assertion) and without it (the same test green).

- 1 and 2 (workspace key dropped, place key dropped) are separate faults with separate patches. Both fail the directory assertion of `TestNativeTaskLaunchUsesSeparateWorkingCopies` ("want three distinct directories"). With 1, every task starts in the shared issue copy. With 2, the two separate tasks share one copy of their own.
- 3 (issue directory substituted): task copy provisioning hands back the issue directory. Both isolated tasks start in the shared directory and fail the same directory assertion. The product change is the same as v-pod-workspace fault 3, but it is caught here by the mapped tmux test.
- 4 (revisions swapped): a launch carries one placement for one attempt, so no single product change can exchange the revisions of two tasks. The patch opens a task copy at the default branch head of the clone instead of its assigned revision. The revision assertion fails ("native worktree heads A=... B=..."), and the directory and start assertions stay green. A true swap fails the same assertion.
- 5 (shared directory on failure): the tmux launch falls back to the issue directory when the assigned copy cannot open. Only the start assertion fails ("unavailable checkout started ..."); the directory and revision assertions stay green.
