# v-pod-workspace negative control

Each patch carries its own `Fault:` and `Expect:` header lines. Every control below was run with the
patch (named test red at the named assertion) and without it (same test green).

- 1 and 2 (workspace key dropped, place key dropped) are separate faults with separate patches; both
  end at the same assertion of `TestNativeTaskLaunchUsesSeparateWorkingCopies` ("want three distinct
  directories"): with 1 every task starts in the issue's shared copy, with 2 the two separate tasks
  share one copy of their own.
- 3 (the issue directory substituted) is shown in the workspace package, where the provisioning of a
  task copy hands back the issue's own directory; `TestATasksWorkingCopyIsAWorkspaceOfTheIssuesClone`
  names the wrong directory in all four of its cases.
- 4 (revisions no longer match their tasks) is shown as a task copy opened at another revision than
  the one assigned to it: a launch carries one placement for one attempt, so no single product change
  can exchange the revisions of two tasks. The failing assertion is the revision one ("native worktree
  heads A=... B=..."), and the directory and start assertions stay green, so the detection is the
  revision alone.
- 5 (shared directory on failure) leaves the directory and revision assertions green and fails only the
  start assertion: the unavailable checkout starts a process instead of reporting the mismatch.
- 6 (the earlier pod initialization) is not caught by any test of the check's own map; it is caught by
  `TestSandboxSendsWorktreeOnlyToTheCapableRoleInTheKeptPod` in the sandbox runtime, which is therefore
  added as a `treatment` row beside the `control` row. The two "earlier launcher" cases of that test
  fail with the patch.
- 7 (only a shared placement, no pod launch) needs no patch: the case `a pod placement` of
  `TestAPodPlacementTheRuntimeCannotGiveIsRefusedToTheArchitect` plants that fault itself (a pod the
  runtime cannot give) and requires the refusal to the architect with no start in the issue's shared
  copy. The case runs and passes, so the row is `control_case`.
- 8 (only a tmux trace, pod launches missing) is shown on the pod side: with its patch the pod start
  puts the agent of a separate task in the pod's shared copy, and the check's own tmux test
  (`TestNativeTaskLaunchUsesSeparateWorkingCopies`) stays green, while the sandbox test fails. That is
  why the sandbox test (the treatment row added for 6) belongs to this check's proof.
- The run of `TestNativeTaskLaunchUsesSeparateWorkingCopies` under the patches for 1 and 2 is the same
  run used for the same two faults of v-launch-workspace, which maps the same test.
