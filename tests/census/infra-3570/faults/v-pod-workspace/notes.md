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
  can exchange the revisions of two tasks. One patch, three control rows: in
  `TestNativeTaskLaunchUsesSeparateWorkingCopies` only the revision assertion fails ("native worktree
  heads A=... B=..."), the directory and start assertions stay green; in the pod copy test
  `TestAPodTaskCopyStartedAgainAtAnotherRevisionKeepsItsWork` (added as a `treatment` row) it fails at
  "the new copy starts at ..., want the named revision ..."; in the two-pod-task test
  `TestTwoTaskCopiesInOnePodKeepTheirOwnFiles` it fails at "a task's copy is not at its own revision".
  The patch's `Expect` is the alternation of the three messages. An earlier row for 4 named the workspace test
  `TestATasksWorkingCopyIsAWorkspaceOfTheIssuesClone`, which this patch leaves green; that row was
  corrected.
- 5 (shared directory on failure) leaves the directory and revision assertions green and fails only the
  start assertion: the unavailable checkout starts a process instead of reporting the mismatch.
- 6 (the earlier pod initialization) is not caught by any test of the check's own map; it is caught by
  `TestSandboxSendsWorktreeOnlyToTheCapableRoleInTheKeptPod` in the sandbox runtime, which is therefore
  added as a `treatment` row beside the `control` row. The two "earlier launcher" cases of that test
  fail with the patch.
- 7 and 8 ("Supply only a shared placement or a tmux trace. Detect the missing pod launches.") are
  omission faults: the evidence lacks the pod launches, so no product change is the fault and neither
  has a patch. Each has a `treatment` row, with its fault id and no patch, that names the pod-launch
  cases the words require in `TestSandboxSendsWorktreeOnlyToTheCapableRoleInTheKeptPod`: for 7 the
  separate-placement pod launches `worktree_launcher`, `worktree_launcher_with_no_recorded_revision`
  and `assigned_Claude_program`; for 8 those and the shared-placement pod launches
  `shared_legacy_role` and `shared_Claude_program`, so a tmux trace stands for neither placement in the
  pod.
- The refusal that fires: the proof job's runner (`scripts/check-proofs/check_proofs.py`, function
  `expected_cases`) ends a treatment row `ABSENT` when a case the row names did not run, and `SKIPPED`
  when it was skipped; both fail the check. This was run with the job's own `go_cases` and
  `expected_cases` on real logs: a run of only the `shared_` cases (only a shared placement) and a run of
  the tmux test alone (only a tmux trace) each end `ABSENT` for the rows of 7 and 8, and the full run of
  the sandbox test is accepted.
- Removed at the second reader's word: a `control_case` row for 7 on `a_pod_placement` of
  `TestAPodPlacementTheRuntimeCannotGiveIsRefusedToTheArchitect` (it plants a pod the runtime cannot
  give, not a missing pod launch), a pod-side directory patch for 8, and a patch that made the pod
  launch send no start (numbered 9). The three cases of that daemon test still run under its treatment
  row.
- Gaps on the opposite runtime case. The tmux case (opposite of 8) is mapped:
  `TestNativeTaskLaunchUsesSeparateWorkingCopies`. The live pod test the words name,
  `TestFirstMessageInIssuePod`, is a test gap and a map gap: it has the shared default only (every
  role must run in the issue's shared worktree) and no case with separate placements; and it has build
  tag `e2e`, so no Bazel target runs it (check_targets.py: NO_TARGET). Its map row is removed: with
  runner `none` the proof job's `plan` lists the check as "unavailable runner" and applies none of its
  controls, and with a Bazel label it ends `ABSENT`; either way the whole check is refused for a row no
  job can run. The gap stays here: no Bazel-run test starts real roles in one issue pod at separate
  placements.
- The run of `TestNativeTaskLaunchUsesSeparateWorkingCopies` under the patches for 1 and 2 is the same
  run used for the same two faults of v-launch-workspace, which maps the same test.
- Second exception (two real pod processes, their revisions and their own files): the test that starts
  two pod tasks at distinct revisions, reads each one's directory, revision and file, and requires the
  issue's shared copy untouched is `TestTwoTaskCopiesInOnePodKeepTheirOwnFiles`
  (`//packages/daemon/internal/launcher:launcher_task_copy_test`); it is added as a `treatment` row.
  This dev pod cannot run it (the role's namespace cannot mount its own /proc here: "operation not
  permitted"), and a native build pod refuses even the mount propagation of a new user namespace. It
  was run on the build cluster in a gVisor build pod, where `unshare --user --mount --pid` and a proc
  mount work, with `go test -race -v` and `LEGION_TEST_REQUIRE_ROLE_NAMESPACES=1` as its Bazel target
  sets, at ref d570c8d76cc0 of infra-3570/faults-12 (product code of main): it passes without a patch,
  and with 4.patch applied in the same kind of job it fails at "a task's copy is not at its own
  revision" (the patch's `Expect` matches). So it carries a `control` row for 4. The Bazel target is
  tagged `requires-userns`: the proof job runs on ubuntu-24.04 with the setup-bazel action, which sets
  `kernel.apparmor_restrict_unprivileged_userns=0`; the remote runner's `--bazel` mode runs such a
  target only with `--grade-docker`, which this session's account may not start.
- Tests searched for the two-pod-process observation (every `_test.go` under packages/daemon/internal
  that sets a `runtime.TaskWorktree` or asserts a task's own copy or revision): the sandbox runtime tests
  (`task_launch_recovery_test.go`, `actor_start_parity_test.go`) and `actors/actorstart` check one task
  worktree per start frame or start spec and make no working copies; the workspace package makes task
  copies with no processes; the live pod test already mapped here, `TestFirstMessageInIssuePod` (build
  tag `e2e`, run by its script under scripts/e2e, so no Bazel target runs it), starts real roles in one
  issue pod but requires each of them in the issue's shared worktree, not in a task copy of its own;
  the launcher package holds the one test that starts two pod tasks and reads each one's revision and
  files.
