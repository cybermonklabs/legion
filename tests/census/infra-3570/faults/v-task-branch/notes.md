# v-task-branch notes

- Fault 1 has two rows: the census control_case row (b_starts_before_a, already in the census, not repeated here) and the control row in rows.tsv that names 1.patch. Both stand for the one fault the negative_control names.
- The joined test and its Bazel part are on branch infra-3570/tests-12-branch at 5082af40 (no PR; only the new test file and its part). On the build cluster the base passed in 20.9 s, and fault 1.2 failed all three subtests at the branch assertion; a local -race run passed.
- Test: `TestScriptedAgentsOnDispatchResolveTheBranchesOfTheirTaskIds` in
  `packages/daemon/internal/daemon/task_branch_dispatch_test.go`, Bazel part
  `//packages/daemon/internal/daemon:task_branch_dispatch_test` (race off, small, short; it skips in
  daemon_test). Subtests: `a_starts_before_b`, `b_starts_before_a`,
  `a_later_version_adds_c_while_a_runs`. Each run has a fresh scratch Dispatch, daemon store and
  NATS server; the issue key is the same in every run.
- Start order: the daemon reaches Dispatch through a reverse proxy of the test (Dispatch accepts
  proofs at the proxy's origin). The test holds the daemon's take of the second task (the proxy
  answers it 503) until the first task's agent holds its delivered brief and the daemon's store
  holds that launch's started process (process locator and generation). The test then requires the
  fake runtime's start of the first task at that saved generation to come before any start call
  for the second task, since the fake runtime logs a call before it succeeds.
- Overlap (third run): right after c's take, the test reads a again: Dispatch still holds a's
  original launch running in its session with no report, the daemon still holds that launch at the
  same process generation, not ended, and a's pull request is still open on its branch. After c
  works, a's branch in the repository is still a's pushed commit; only then does the test end a's
  process and start a again.
- What the agent resolves: each scripted agent reads only its delivered brief. It takes the task's
  stable identity from the first line and the branch from the branch line, pushes a commit to that
  branch in a clone of the real repository, and opens a pull request on the GitHub stand-in. The test
  compares the branch the agent read, the branch head in the repository (the agent's push) and the
  pull request head with the name it wrote down from the id before the run (`legion/<K>.<id>`,
  computed in the test, not by product code).
- Where the branch is derived (item 5, not a product gap by the 2027-01-02 ruling): at launch,
  `taskLaunchBranch` in `packages/daemon/internal/daemon/task_launch_brief.go:65-75` calls
  `taskbranch.Choose`, which, for a task with no earlier launch, no imported placement and no pull
  request, returns `taskbranch.Of(issue, task id, plan generation)`
  (`packages/daemon/internal/taskbranch/taskbranch.go:118-125`). For these fresh, noncolliding tasks, each
  task's ID gives the same branch in either start order (the chooser reads earlier launches only to
  handle branch reuse and collisions); the b-first run shows it. Dispatch's confirmed placement names no branch (the test
  checks that the place key is not a `legion/` branch and that no pull request is assigned).
- Fault 1 (start-order choice) has two patches: the old `1.patch` in `taskbranch.Choose` (census
  rows unchanged) and `1.2.patch` at the worker boundary, `taskLaunchBranch`, where the daemon hands
  the branch to the brief. With 1.2 the first task of the issue whose brief names a branch gets the
  issue's branch: `a_starts_before_b` fails for a, `b_starts_before_a` fails for b, and
  `a_later_version_adds_c_while_a_runs` fails for a, each at the assertion that names the task, the
  branch it resolved and the branch of its id. The control row names all three subtests.
- No struck fault. No historical proof used.
