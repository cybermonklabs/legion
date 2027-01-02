# v-issue-create-scope (sha256 50f99675ae34a22b5bd122a86f1b76e1ba5e0cc1eeb409b1f624863896ddbaa0)
Base c715281ba9ab. No fault of this task is struck, none is STAYS_GREEN, and none needed a
historical commit: each of the eight is shown by a patch whose failing run is logged under
runs/v-issue-create-scope/. Every patch applies at c715281ba9ab.
- Fault 1: the approved control (a) says "remove the refusal from createIssueFrom". For create (1),
  a credential that holds neither scope, the refusal that answers 403 ISSUE_CREATE_SCOPE_REQUIRED is
  the create routes' caller rule (`refusesIssueCreator`, core/issue_create_scope.go), which both
  issue routes state as `callerIssueCreator`; `CreateIssueFrom`'s own call of
  `RefuseIssueCreateWithoutScope` passes `gated=true` for a native create and therefore judges the
  project binding alone. The patch removes that refusal of the create path, which is the fault the
  words name, and both routes then answer 201.
- Faults 1, 2 and 3 are separate faults and keep separate patches: 1 removes the refusal on both
  routes, 2 on /api/v1/issues alone (the v2 cases stay green in its log) and 3 on /api/v2/issues
  alone (the v1 cases stay green in its log).
- Fault 4: the map's row for this fault says the case
  `controller_A_refused_in_public_project_B_/api/v1/issues_external=false` is "not found by name in
  the sources" and gives it runner `none`. The case does exist and does run: the test builds the
  name with `fmt.Sprintf("controller A refused in public project B %s external=%t", path, external)`
  in issue_create_scope_test.go, so a search for the literal name finds nothing. The baseline and the
  mutant log show the case running. Fault 4 carries a normal `control` row with 4.patch; FAULTS-3
  drops the map's `none` row for fault 4.
- Fault 7 (round 2, replaces the round-1 patch): the words say "let plan selection create an
  issue", caught by "the issue-list or existing-binding assertion". 7.patch makes plan selection
  file the child issue that each task names (an insert into `issues` on the store's pool, before the
  selection's own transaction, so the later refusal does not undo it). The selection still answers
  400 naming the unfiled child, and the test then fails at its issue-list assertion: "the refused
  new-child selection wrote {issues:4 attempts:3 launches:1} over {issues:3 attempts:3 launches:1}"
  (7-mutant.log). Green without the patch at c715281ba9ab: baseline-T1-c715281.log. The round-1 log
  of the rejected patch is kept as 7-mutant-round1-rejected.log.
- Fault 8's patch is placed after `PreparePlanDependencies`, so the earlier unfiled-child refusal
  still answers 400 and the failure lands on the existing-binding assertion, as the approved words
  require.
- Each patch is one product change in one place; no two faults share a patch.
Treatments added in round 2 (reader finding: no run of an earlier Dispatch server with the setting
off, and no end-to-end person sign-in create):
- Earlier Dispatch server, setting off, current daemon, create (1): TestIssueCreateProductionKind,
  subtest `control`, run by scripts/e2e/issue-create-production-kind.sh (without --scope). That arm
  boots the current daemon with a Dispatch built from the commit before DISPATCH_ISSUE_CREATE_SCOPE
  (so the setting has no effect there), and the project's architect, with neither person nor
  issue-create, runs `dispatch issue` with no parent: Dispatch answers 2xx and the architect's
  issue list holds the probe issue; the arm fails otherwise. No Bazel target runs this test: it
  carries `//go:build e2e`, daemon_test is built without that tag, and
  tests/census/infra-3570-work/target-changes-2.tsv already reads its map rows as NO_TARGET. So its
  row uses the script as runner and target, as v-finish-step's composed-workflows rows do. It only
  covers the CLI's route (POST /api/v2/issues). Not run here (see
  v-issue-create-production-candidate/notes.md for what is missing in this pod).
- Setting off on the current build, both routes: TestEveryIssueCreatorRequiresItsAuthorizedScope,
  `enforcement_off/neither_scope_/api/v1/issues_native_root` and `.../api/v2/issues_native_root`
  answer 201 (green in baseline-T2-project.log). This is the current build, not the earlier one; the
  row names it so the map shows where the setting-off behaviour runs in Bazel.
- Create (7), a person's sign-in from the real sign-in flow, setting on: TestIssueCreateReceiverLive
  subtest `on` (//packages/envoy/cmd/dispatch:issue_create_receiver_test). Its seed signs the person
  in to a real Dispatch process through the real code flow, runs the real `dispatch login --device`
  with consent through that browser session against the real broker binary, and the `on` subtest
  then creates with that person credential (person, p0) on /api/v1/issues, /api/v2/issues and the
  CLI, root and child, requiring 201 and exactly one new issue of that title each
  (`on-person-*` assertions). Not run here: it needs the previous-release Dispatch, the broker, the
  testhooks Dispatch and two bun bundles that only its Bazel target builds, and this pod runs Go
  tests only through gotest.sh. FAULTS-3's CI job runs the target.
- No new test was written: BRIEF2 step 1 found an existing test for each sentence.
Finding 3, the `none` row `control_issue_create_scope_fixed_session`:
- That name is a go_control_test in //packages/envoy/internal/cipher/identity/kubernetes that only
  applies and compiles scripts/e2e/testdata/issue-create-scope-fixed-session.patch. The run is
  scripts/e2e/issue-create-scope.sh (issue-create-receiver.sh --scope, control `fixed-session`). It
  requires: the replacement pod's real credential holds no scope, create 9-fresh answers 403 on v1
  and v2 with both issue lists unchanged, and create 4 (the original session) still answers 201.
- The Bazel control of fault 6 observes the same fault: with 6.patch,
  TestPodGivesIssueCreateToTheNamedPodAlone fails at fresh_replacement_session_on_new_pod alone,
  while initial_controller_session and resumed_controller_session_on_replacement_pod stay green
  (6-mutant.log). With the same patch the mapped Bazel test of the real broker binary,
  TestTheBinaryGrantsIssueCreateToTheNamedPodAcrossDynamicSessions
  (//packages/envoy/cmd/cipherd), fails at fresh-session_replacement_on_third_pod: after the real
  pod-session registration and token exchange, introspection of the replacement's token shows no
  issue-create scope, while the initial and resumed sessions keep it (6-mutant-cipherd.log; green
  without the patch in baseline-cipherd-c715281.log). That is the dev-box control's
  `replacement-key-real-credential-scopes` and `scope-create-4` evidence.
- What only the dev-box run adds: the same credential sent to a running Dispatch process, which
  answers 403 on both routes. In Bazel that step is covered separately: a credential without
  issue-create or person is refused 403 with no new issue (T2 enforcement_on/neither_scope_*,
  controls 1 to 3), and a replacement session's credential that holds issue-create creates 201
  (TestProjectScopedIssueCreateTokenIsBoundStrictlyToItsOneProject,
  controller_A_creates_in_A_replacement_session_*). Verdict: the Bazel rows observe the same thing;
  FAULTS-3 drops the `none` row.
