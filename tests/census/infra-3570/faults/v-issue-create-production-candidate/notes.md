# v-issue-create-production-candidate (sha256 163ad531834850064c05424f8b0253855418fa98d2127a3a2675324a5b07ce6f)
- Fault 1: no struck fault, no historical proof, no STAYS_GREEN. It has two rows.
- Row 1, mutant (kept from round 1): 1.patch removes the create routes' issue-create refusal, the
  one difference a build from before the scope has. TestEveryIssueCreatorRequiresItsAuthorizedScope
  then answers the neither-scope creates 201 on both routes. The patch is the same text as
  v-issue-create-scope/1.patch but kept as this check's own file.
- Row 2, existing case (round 2): TestIssueCreateProductionKind, subtest `control`, plants the
  approved control itself. scripts/e2e/issue-create-production-kind.sh (without --scope) builds a
  Dispatch from the commit before DISPATCH_ISSUE_CREATE_SCOPE (it refuses a control tree that reads
  the setting) and runs the same rig as the candidate arm: the current daemon, the real broker, real
  architect and controller sessions and the real exchange. The arm requires that the check reads
  FAIL at architect-create-refused because the architect's `dispatch issue` with the title
  'issue-create probe' answered 2xx, exited 0 and the architect's issue list holds that title. It
  then closes that issue with `dispatch issue-update --status done --reason <reason>`, whose reason
  names the probe ("...let the architect's 'issue-create probe' create this issue, and the check read
  that as a fail"), and reads it back as done. Any other outcome fails the subtest, so the
  `control_case` row must pass.
- Runner and target: no Bazel target runs TestIssueCreateProductionKind. The test carries
  `//go:build e2e`, the daemon_test target is built without that tag, and
  tests/census/infra-3570-work/target-changes-2.tsv reads this check's map row
  (//packages/daemon/internal/daemon:daemon_test_shard_1) as NO_TARGET. scripts/proof-selection.tsv
  lists no row for it, since scripts/e2e/issue-create-production-kind.sh selects it
  (`test=TestIssueCreateProductionKind`). The map's job takes only the runners bazel and none, so
  both rows of this test (the treatment row and the control_case row of fault 1) are `none` rows
  that name the script. They replace the map's NO_TARGET row daemon_test_shard_1.
- Not run in this pod. What is missing:
  1. A worker image of the commit under test: the script needs the head worker image by digest, and
     the registry holds neither tag the script asks for c715281ba9ab (both answer 404). The branch's
     release workflow would have to publish it first.
  2. node_modules at the worktree root (`bun install --frozen-lockfile`), which the live rig packs
     plugins from.
  3. Memory: the proof starts a 12g driver container, a kind node with a 6Gi issue pod and a 3Gi
     controller pod, and a 2g PostgreSQL container. This pod's cgroup limit is 64 GiB and other
     agents' builds held 40 to 47 GiB of it while this task ran, so a run could have the kernel kill
     their work.
  4. The script builds Go binaries and the e2e test binary directly, outside gotest.sh's build-slot
     lock, which this task's rules forbid.
  Docker works here; kind is not installed, but the script installs it itself.
