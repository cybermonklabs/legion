# v-issue-create-scope (sha256 50f99675ae34a22b5bd122a86f1b76e1ba5e0cc1eeb409b1f624863896ddbaa0)
No fault of this task is struck, none is STAYS_GREEN, and none needed a historical commit: each of
the eight is shown by a patch whose failing run is logged under
/work/faults/runs/v-issue-create-scope/.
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
  (issue_create_scope_test.go:503), so a search for the literal name finds nothing. Both the
  baseline (/work/faults/runs/v-issue-create-scope/baseline-T2-project.log) and the mutant log show
  the case running. No test has to be written for fault 4: the mutant 4.patch turns that case red, so
  fault 4 carries a normal `control` row, and the map's `none` row for fault 4 should be dropped.
- Fault 7: the words say "let plan selection create an issue". The smallest product change that is
  this fault is that plan selection stops refusing a task that names a child issue nobody filed
  (`validatePlanChild`), so the selection files that new child into the plan instead of refusing.
  The test catches it at its own refusal assertion (plan_dependency_graph_test.go:813). No product
  path makes plan selection write an issue row after refusing, so the count assertion at line 818
  cannot be the one that fails; the refusal assertion is the one that holds this sentence.
- Fault 8's patch is placed after `PreparePlanDependencies`, so the earlier unfiled-child refusal
  still answers 400 and the failure lands on the existing-binding assertion
  (plan_dependency_graph_test.go:824), as the approved words require.
- Each patch is one product change in one place; no two faults share a patch.
