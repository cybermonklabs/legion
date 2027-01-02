## Joined scenario test

New file: packages/daemon/internal/daemon/own_role_plan_prober_test.go, test TestOwnRoleEachSelectedPlanStartsItsProberOrTellsTheArchitectWhy.
Each subtest is one run of the check on one issue with the real Dispatch (cmd/dispatch on PostgreSQL), the daemon, the controlled runtime and the git-backed GitHub stand-in (newConfiguredAttestationRig, deployment model list holds only the listed model, launch failure limit 1).
Subtests: available (plan 1: prober defined, type testing, listed model, prompt), model_unavailable (plan 2: prober with an unlisted model), undefined (plan 3: no prober definition, no repository definition).
Every subtest keeps one issue, one build attempt and its accepted report, one prober task, its attempt, launch, claim and session, and one architect through all its assertions.
Identifiers carry the prefix ownRole. BUILD.bazel does not change (daemon_test globs *_test.go; every import is already a dep).
tools/uncomment -check lists nothing; gofmt lists nothing; unquote finds no quote in the test, the notes or 1.patch.
rows.OwnRoleJoined.tsv keeps the 13 rows of v-own-role.tsv at 549cb1b1b113 unchanged and has four rows on daemon_test_shard_22: the treatment, control 1 (available, 1.patch), control 2 (undefined, 2.patch) and control 3 (model_unavailable, 3.patch).
Change in this round: control 1 replaces the earlier control_case 1 row, and the available run now waits until the daemon starts or refuses the prober before it applies the launch assertion, so a refused launch fails at that assertion's own message and not at a wait timeout. The four story-step functions no longer call t.Helper(), so each failure reports its assertion's own line.

## Words to assertions (file: packages/daemon/internal/daemon/own_role_plan_prober_test.go)

| Words part, sentence | Assertion |
| --- | --- |
| text 1 (prober starts after the implementer, plan prompt, that model) | :92-94 no prober task or process while the implementer runs; :207-217 the daemon starts or refuses the prober and its prompt arrives on its confirmed launch at the reported commit; :220 launch assertion (ownRoleLaunchProblems :149-204): :163 attests the implementer's attempt, :171 launch at the report's commit, :190 process model is the listed model, prompt holds the plan prompt, role type testing, :194 process claim is the saved launch |
| text 2 (task holds block text and implementer's report) | :136 selected task text is the block text; :201 (through :220) the delivered task holds that text under the task instructions and the exact report lines of the accepted implementer receipt (task key, commit, summary, report id, attempt, launch) |
| text 3 (attempt records type testing) | :166 attempt role type testing; :171 its launch role type testing; :225 that launch is the one the prober received (number, session, claim); :233 still testing after the pass settles |
| text 4 (all three plans selected) | :81 register answers 200 for version 1 in each subtest; :119-143 Dispatch holds that exact artifact version with build and the prober task, needs and attests build, and the run's type, model and prompt |
| text 5 (second launch fails, model unavailable) | model_unavailable: :255-257 the architect's notice arrives while no prober process starts; :277 claim of that attempt's launch exhausted as launch_refused naming the unlisted model; :283 no process, no bound session |
| text 6 (run without definition selects, then fails to launch) | undefined: :81 and :119-143 with no type, model or prompt; then :277 launch_refused naming the undefined role for the issue; :283 no process |
| text 7 (daemon keeps running) | :298-311 after each refusal the architect selects version 2 with a listed model and a later prober task, and that task starts on the same daemon with the listed model and the plan prompt (same launch assertion); :314 no further failure notice |
| text 8 (architect receives each reason, R42) | :255 worker-died notice accepted on the issue architect's topic; :287 it names the task key, attempt and launch number of the refused launch, cause launch_refused and the reason; :277 the launch's team run is the team that took the task; :291 exactly one |
| run 2 (launch preparation with test launcher and model list) | :68-71 rig with the fake runtime and Models holding the listed model only |
| run 3, 4 (first plan: prober definition; implementation and prober tasks) | :55-65 plan text; :119-143 read back |
| run 5, 6 (second and third plans) | subtest table :43-47 |
| run 7 (read each selected plan before launch) | :83-85 read and check before the gate opens, task not started |
| run 8 (trace when availability is checked) | :86-87 selection of the unlisted model or the undefined role starts nothing and tells nothing; the refusal comes only after the implementer's accepted report (:255) |
| run 9 (read the attempt and the architect's notice after each failed launch) | :266-294 |
| negative control 1, 2 (definition removed: launch assertion fails, plan still selected) | control 1: with 1.patch the available plan is selected and read back (:81, :119-143 pass) and the launch assertion fails at :220; undefined also requires the same assertion to report problems at :294 |
| negative control 3, 4 (selection refused for missing role or unavailable model fails the selected-plan assertion) | :81; rows control 2 and control 3 |

## Controls

- control 1 (new 1.patch, subtest available): a product plant in the daemon's launch preparation (resolveTaskRole) that drops the selected plan's role definition, so the prober launches as if the plan had no prober definition. Dispatch still holds the definition, so selection and the read-back pass, and the launch is refused as an undefined role. A patch that removes the definition from the test's plan text fails first at the definition read-back (:143), before any launch, so it cannot show "selected, then the launch assertion fails". Expected first failing line: :220.
- control 2 (2.patch, subtest undefined): red at :81 `register version 1 = 409 ... PLAN_REFUSED ... a task names a role that neither the plan nor the deployment defines`.
- control 3 (3.patch, subtest model_unavailable): red at :81 `register version 1 = 409 ... PLAN_REFUSED ... a task uses a model the deployment does not list`.

## Build-cluster results (final file; Bazel, -race, target daemon_test_shard_22; check-cases e85ed1b458bd and origin/main 91f4b529abbb)

| Run | Probe ref | Build run | Result |
| --- | --- | --- | --- |
| treatment, check-cases | 439fa340225d | 20270102T132840Z-439fa340225d-0091 | PASSED 16.6 s; available 14.7 s, model_unavailable 15.1 s, undefined 15.3 s |
| treatment, main | 47541d979eec | 20270102T132840Z-47541d979eec-293e | PASSED 16.6 s; available 14.6 s, undefined 15.1 s, model_unavailable 15.3 s |
| control 1, check-cases (1.patch, available) | d2616a2a71a1 | 20270102T132840Z-d2616a2a71a1-64ae | red at :220, the launch assertion; gocases expect-match; problems listed: attempt role type empty, launch not bound, no prober process, task message missing |
| control 1, main | 293dcf34d18e | 20270102T132839Z-293dcf34d18e-5706 | red at :220; expect-match |
| control 2, check-cases (2.patch, undefined) | 9af5d70764a7 | 20270102T132840Z-9af5d70764a7-00a0 | red at :81 PLAN_REFUSED (role neither plan nor deployment defines); expect-match |
| control 2, main | 52565b71c678 | 20270102T132840Z-52565b71c678-45c5 | red at :81; expect-match |
| control 3, check-cases (3.patch, model_unavailable) | 5b72e3d5e286 | 20270102T132840Z-5b72e3d5e286-ca15 | red at :81 PLAN_REFUSED (model not listed); expect-match |
| control 3, main | a8bb8f7cddb2 | 20270102T132839Z-a8bb8f7cddb2-9d98 | red at :81; expect-match |

In each control run the first failing subtest line is the Expect line; the parent test fails only as the parent (no assertion of its own).
//:gazelle_test PASSED on the check-cases probe of the first round (the BUILD file does not change); vetall on 1.patch: OK.

Build run receipts. Artifact: gs://theorem-build-io-us-central1/results/legion/<run>/artifacts.tar.gz; run, artifact sha256:
- cc-base: 20270102T132840Z-439fa340225d-0091 224840471d349d0ca7eac852a3094d466e67ea2d30f72025fd881135f349587d
- main-base: 20270102T132840Z-47541d979eec-293e 9678e2f846cbf457f5dacd414cbb67fbc18344764e47fb8d7c2c00942aa10997
- cc-1: 20270102T132840Z-d2616a2a71a1-64ae bc7c199843fcaa98785d0825fb585790625534a3bd5898a32d63a71e5272e125
- main-1: 20270102T132839Z-293dcf34d18e-5706 11af28d2c261d70f292e4e7bea60a9ee861a68944d5cec7c7dbc7abe36122e7d
- cc-2: 20270102T132840Z-9af5d70764a7-00a0 ddc4ebe675c3400cfae86b26aa7964fa63e615b1ae81ac50540d1e1e1974c9ef
- main-2: 20270102T132840Z-52565b71c678-45c5 4511eacbea7f398e520f710d3fe731e8ca6e1991eabf8d2c8486e940a11b5c2e
- cc-3: 20270102T132840Z-5b72e3d5e286-ca15 4edbbb41883565d2bdecf50ed1119c16956adbb3358c52155810ecbfa21ec87e
- main-3: 20270102T132839Z-a8bb8f7cddb2-9d98 1792cf427f03c8b93641976dbd4abdc7b64b651c9c5fd25b30e621643d0f13ed

## Finds

- No product gap: every sentence holds on check-cases and origin/main.
- Observation, not a gap (the words do not ask for it): in a local run, selecting version 2 with the corrected prober definition did not start the refused task again within five minutes; its attempt stays with the exhausted claim. The test shows the running daemon with a later task instead, which the reader's list allows.
