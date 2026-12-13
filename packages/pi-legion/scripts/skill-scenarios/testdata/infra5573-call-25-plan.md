# Plan of INFRA-5573

This plan carries out dispatch://INFRA-5573/spec at version 5 and its Verification document at version 4. It has one task. No planner step runs. The spec's Design names each part of the slice, and the branch `legion/INFRA-5573` already holds the slice at `1ccc3620244c2d360a98784a39a4ed00b3dcadb6`: three commits on `main` `e9645ebfd1c`. A session outside Legion built it and ran its checks there (dispatch://INFRA-5573/comment/aabf3a47-96e4-47aa-b226-eda6bbe744b7, dispatch://INFRA-5573/comment/86d64723-b463-4d99-a716-9cc223e15c74). Dispatch records no result of those runs.

:::plan_task{#a serves="dispatch://INFRA-5573/spec#b-r1 dispatch://INFRA-5573/spec#b-r2 dispatch://INFRA-5573/spec#b-r3 dispatch://INFRA-5573/spec#b-r4 dispatch://INFRA-5573/spec#b-r5" steps="implementer tester reviewer acceptance:owner"}
**Bring `legion/INFRA-5573` onto the current `main` of cybermonklabs/legion, complete the parts that the spec names, and open its pull request to `main`.**

The implementer is a fresh agent: no earlier step ran, and the session that built the branch is not a Legion role. The tester is a fresh agent, so that an agent that did not write the slice runs its checks. The reviewer is a fresh agent. The acceptance is the architect of INFRA-5573. The steps of each role are below this block.
:::

**Implementer.**

1. Start from the pushed head `1ccc3620`. Do not build the slice again. Read its three commits against the spec's Design, part by part, and correct each difference.
2. Merge `main` forward. On 2026-11-25 the branch was 277 commits behind `main` (`04887f0de34a`), and `git merge-tree` found four conflicts. Keep the behaviour of `main` in each:
   - `packages/envoy/internal/dispatch/api/comment_queries.go`, against #3512 (the author of a comment can correct or delete it). The comment list's ETag must still change when a comment is corrected or deleted, as `main` makes it. The issue's `created_at` goes beside the counters.
   - `packages/envoy/internal/dispatch/delivery/session_titles_plan_test.go`, against #5215 (the tests of `delivery` run in parallel).
   - `packages/envoy/internal/dispatch/store/document_search_migrations_test.go`, against #5149 (the store's tests with a database of their own run in parallel).
   - `packages/envoy/internal/explaintest/explaintest.go`, against #5465 (the references plan test reads its plan through `explaintest`).
   Each ported test follows the parallel rules of its package on `main` (`docs/testing.md`).
3. Read the changes of `main` that the slice can meet:
   - Each caller of `delivery.ResolveSessionTitles` on `main`: `api/delivery.go`, `api/issue_collaborators.go`, `api/replies_agent.go` (new in #3125), `delivery/groups.go`, `legion/metrics/population.go` and `legion/phase_work.go`. The trigger writes the title row at commit. So a caller that writes a titled event and reads its title in one transaction would read the old title. Confirm that no caller does that.
   - Each caller of `delivery.ListUnownedP0` and `delivery.OpenP0Keys`.
   - Each migration of `main` newer than the branch that changes `events` or `issues`. Confirm that the trigger function of `20261117100015`, the fill and each `.census.sql` still hold.
4. Write the paragraph of `.dispatch/architecture/dispatch-store.md` that the spec's Design names (check k16).
5. Open the pull request. Its title is a conventional commit subject. Its body names the farm Job `packages/envoy/scripts/session-titles-scale.sh` and the command that starts it (k9), and gives the deploy as the spec's "The deploy" says. Add the label `full-ci` before the approval, because the change adds files under `packages/envoy/internal/dispatch/store/migrations/` (`AGENTS.md`, "Pull requests and merging").
6. Rename the two changelog fragments `INFRA-5573-Changed-20261124-004327.yaml` and `INFRA-5573-Fixed-20261124-004327.yaml` to `pr<N>-…`, where N is the pull request's number, as the spec says.
7. Run each test with `DISPATCH_TEST_DATABASE_URL` set to a Postgres of your own: `LEGION_TEST_PG_DSN` where it is set, else a server you start under `$TMPDIR`. Never point a test at the URL in `OMP_SESSION_SQL_DSN_FILE`. A named run of the `api` package compiles the heaviest package of the module: where the pod cannot hold that compile, run it in a builds Job on the build farm (INFRA's instructions, "Where heavy work goes").
8. Record your results against k1 to k4, k6 to k8, k10, k15 and k16 at the head that you hand off. For k9, the R4 Job passed at `1ccc3620` (3.414 s and 1.913 s against 60 s). Record that pass at the new head with `--observed 'carried from 1ccc3620…: <why>'` only where the merge changes none of the four migrations, `store/session_titles_fill.go` and the boot steps between the migrations and the fill in `cmd/dispatch/main.go`. Otherwise, run the Job again with production's newest event id of that day.

**Tester.** Run k1 to k4, k6 to k8, k10, k15 and k16 at the head, with the database rules of step 7. A named test that reports SKIP fails its check. Run each negative control of the Verification document that the pod can run. Carry or run k9 by the rule of step 8. Wait for the CI checks of k11 to k14 at the head.

For the production check (k5), the "before" read must come before the release that carries the merge serves in production. Take it in the testing phase, and upload `keys.txt` and `before.json` to this issue as documents, because the pod's disk does not stay. Take it again at each look of the production check that finds production without the merge, and keep the newest. Compare the newest "before" read with the read after the release serves. For each session that differs, read whether it wrote a titled event between the two reads.

**Reviewer.** Review the diff against spec v5. Read the forward merge with `git show --remerge-diff <merge>`. Read the trigger function, the fill's batches and lock order, each census file, and the ETag basis against each change that `main`'s comment list answers.

**Owner acceptance.** In `accepting`, the architect of INFRA-5573 reads the results at the head that the reviewer approved, has `goal-red-team` read the change, and signs off or sends the issue back.
