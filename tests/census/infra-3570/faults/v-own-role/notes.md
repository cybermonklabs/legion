- 1: existing_case TestATaskWhoseRoleCannotLaunchTellsTheArchitectWhileOtherTasksStart/a_role_neither_the_plan_nor_the_repository_defines is the approved run with the first plan's prober definition removed: it asserts the launch is refused (no process; claim exhausted as launch_refused naming the undefined role) while the other task of the selected plan starts. It ran and passed (roles.base.log). The row already exists in check-cases' v-own-role.tsv (line 12); it is repeated here only so this file lists every fault.
- 2: mutant in api authoredTask (task_plan.go): plan selection refuses a task whose role neither the plan nor the deployment defines. TestRegisterPlanJudgesAgainstTheServersDeployment/unresolved_role (already a treatment row in the TSV) fails at its selected-plan assertion, plan_test.go:715 requireRegisteredPlan (register version 1 = 409 PLAN_REFUSED); the two sibling subtests still pass. Base: api.base.log. The check-cases control_case row for fault 2 (v-own-role.tsv line 13, the roles test's a_role_neither_the_plan_nor_the_repository_defines) does not prove this fault: that test builds its snapshot directly and never selects a plan, so a refusal of selection cannot turn it red.
- 3: mutant in api authoredTask (task_plan.go): plan selection refuses a task whose model (its own or its role's) the deployment does not list. TestRegisterPlanWithholdsTokenShapedConfiguredModels (already a treatment row in the TSV; its plan gives prober the unlisted model m-missing) fails at its selected-plan assertion, plan_test.go:1919 requireRegisteredPlan (register version 1 = 409 PLAN_REFUSED). Base: api.base.log. The check-cases control_case row for fault 3 (v-own-role.tsv line 14, the roles test's a_plan_role_whose_model_the_deployment_does_not_list) does not prove this fault, for the same reason as fault 2: that test never selects a plan.

## Joined scenario test

New file: packages/daemon/internal/daemon/own_role_plan_prober_test.go, test TestOwnRoleEachSelectedPlanStartsItsProberOrTellsTheArchitectWhy.
Each subtest is one run of the check on one issue with the real Dispatch (cmd/dispatch on PostgreSQL), the daemon, the controlled runtime and the git-backed GitHub stand-in (newConfiguredAttestationRig, deployment model list holds only the listed model, launch failure limit 1).
Subtests: available (plan 1: prober defined, type testing, listed model, prompt), model_unavailable (plan 2: prober with an unlisted model), undefined (plan 3: no prober definition, no repository definition).
Every subtest keeps one issue, one build attempt and its accepted report, one prober task, its attempt, launch, claim and session, and one architect through all its assertions.
Identifiers carry the prefix ownRole. BUILD.bazel does not change (daemon_test globs *_test.go; every import is already a dep).
tools/uncomment -check lists nothing; gofmt lists nothing; //:gazelle_test PASSED on the check-cases base probe ref 5d9233536c38 (build cluster).
rows.OwnRoleJoined.tsv keeps the 13 rows of v-own-role.tsv unchanged and adds four on daemon_test_shard_22: the treatment, control_case 1 (undefined), control 2 (undefined, 2.patch) and control 3 (model_unavailable, 3.patch).

## Words to assertions (file: packages/daemon/internal/daemon/own_role_plan_prober_test.go)

| Words part, sentence | Assertion |
| --- | --- |
| text 1 (prober starts after the implementer, plan prompt, that model) | :92-94 no prober task or process while the implementer runs; :209 the prober's prompt arrives on its confirmed launch at the reported commit; :212 with :164 (attests the implementer's attempt), :172 (launch at the report's commit), :191 (process model is the listed model, prompt holds the plan prompt, role type testing), :195 (process claim is the saved launch) |
| text 2 (task holds block text and implementer's report) | :137 selected task text is the block text; :202 the delivered task holds that text under the task instructions and the exact report lines of the accepted implementer receipt (task key, commit, summary, report id, attempt, launch) |
| text 3 (attempt records type testing) | :167 attempt role type testing; :172 its launch role type testing; :217 that launch is the one the prober received (number, session, claim); :225 still testing after the pass settles |
| text 4 (all three plans selected) | :81 register answers 200 for version 1 in each subtest; :120-144 Dispatch holds that exact artifact version with build and the prober task, needs and attests build, and the run's type, model and prompt |
| text 5 (second launch fails, model unavailable) | model_unavailable: :248-250 the architect's notice arrives while no prober process starts; :270 claim of that attempt's launch exhausted as launch_refused naming the unlisted model; :276 no process, no bound session |
| text 6 (run without definition selects, then fails to launch) | undefined: :81 and :120-144 with no type, model or prompt; then :270 launch_refused naming the undefined role for the issue; :276 no process |
| text 7 (daemon keeps running) | :291-305 after each refusal the architect selects version 2 with a listed model and a later prober task, and that task starts on the same daemon with the listed model and the plan prompt (same launch assertion); :308 no further failure notice |
| text 8 (architect receives each reason, R42) | :248 worker-died notice accepted on the issue architect's topic; :280 it names the task key, attempt and launch number of the refused launch, cause launch_refused and the reason; :270 the launch's team run is the team that took the task; :284 exactly one |
| run 2 (launch preparation with test launcher and model list) | :68-71 rig with the fake runtime and Models holding the listed model only |
| run 3, 4 (first plan: prober definition; implementation and prober tasks) | :55-65 plan text; :120-144 read back |
| run 5, 6 (second and third plans) | subtest table :43-47 |
| run 7 (read each selected plan before launch) | :83-85 read and check before the gate opens, task not started |
| run 8 (trace when availability is checked) | :86-87 selection of the unlisted model or the undefined role starts nothing and tells nothing; the refusal comes only after the implementer's accepted report (:248) |
| run 9 (read the attempt and the architect's notice after each failed launch) | :256-287 |
| negative control 1, 2 (definition removed: launch assertion fails, plan still selected) | undefined: :81 and :120-144 pass; :287 requires the same launch assertion used at :212 and :305 (ownRoleLaunchProblems, :150-203) to report problems; row control_case 1 |
| negative control 3, 4 (selection refused for missing role or unavailable model fails the selected-plan assertion) | :81; rows control 2 and control 3 |

## Controls

- control_case 1 (subtest undefined): passes on the base refs, so the launch assertion fails for the plan without the definition while that plan is selected. Build cluster: check-cases base ref 5d9233536c38 run 20270102T112642Z-5d9233536c38-e106 (undefined 24.42 s); origin/main base ref a2e5b1e4fe77 run 20270102T112646Z-a2e5b1e4fe77-8a71 (undefined 27.38 s).
- control 2 (2.patch, subtest undefined): red at :81 `register version 1 = 409 {"code":"PLAN_REFUSED","error":"Legion refused this plan and recorded nothing: a task names a role that neither the plan nor the deployment defines",...}`, matches Expect, first failing line. check-cases ref c12e1e56ac8c run 20270102T112640Z-c12e1e56ac8c-7085; origin/main ref 18ce2ec93db8 run 20270102T112645Z-18ce2ec93db8-eb32.
- control 3 (3.patch, subtest model_unavailable): red at :81 `register version 1 = 409 {"code":"PLAN_REFUSED",...: a task uses a model the deployment does not list",...}`, matches Expect, first failing line. check-cases ref 192940023a83 run 20270102T112651Z-192940023a83-c59b; origin/main ref 28c68d97e1a7 run 20270102T112639Z-28c68d97e1a7-df59.
- Treatment: daemon_test_shard_22 with -test.run naming the test PASSED in 27.1 s (check-cases) and 29.6 s (origin/main) under Bazel with -race; the three subtests run side by side in 23-27 s.
- The probed file held four doc comments on unexported helpers that tools/uncomment removes; the final file is the same code without them. Line :81 is the same in both; lines after :116 moved up by 2 to 9.
- check_targets.py with rows.OwnRoleJoined.tsv in place: no failing row of v-own-role.

## Finds

- No product gap: every sentence holds on check-cases and origin/main.
- Observation, not a gap (the words do not ask for it): in a local run (logs/joined.try2.log), selecting version 2 with the corrected prober definition did not start the refused task again within five minutes; its attempt stays with the exhausted claim. The test shows the running daemon with a later task instead, which the reader's list allows.
