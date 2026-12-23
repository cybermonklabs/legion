---
name: legion-fast-feedback
description: "Use when planning, building or testing a change before the first edit or test run, or when one try takes longer than a few minutes to show whether the change works."
---

# Fast feedback

Classify the change to choose how to check it.

**For changes that need the steps below, done when:** Each change has a named small case that runs in minutes.
The reached tests have run once on the final head, in your pod or box as step 5 directs.
Every required check still applies.

## Classify the change

Use the diff of the commits your push adds.
For a base merge, use its remerge diff (`git show --remerge-diff <merge>`).
A comment-or-prose-only change has a nonempty diff that changes only comments or prose.
For that change, use the pull request's CI: skip the steps below and run no local build, test, type check or lint for it.

Use the steps below for every other change.
That includes edits to code, config, test data, prose that a build or test reads (such as an embedded prompt or golden file), a shebang or a directive comment.
Compilers, linters, type checkers and code generators read directive comments such as `//go:build`, `//go:embed`, `//go:generate`, `//nolint`, `// biome-ignore`, `// @ts-expect-error`, `# noqa` and `# type: ignore`.
Get a pass or fail in minutes, not hours, by iterating on the smallest case that shows the change working.

## Steps

1. **State the behaviour.** In one sentence, say what the passing job, module, command or page will show.
   Fix the code that defines that behaviour, not just the reported example.
   If that code is outside your writable paths, ask your caller for the scope instead of adding a workaround in a writable file.

2. **Choose the smallest case.** Take the first row that fits.

   | The change touches | The small case |
   | --- | --- |
   | A function, a module or a parser | Its unit test, or a new one, run by name. |
   | A command or an API | One call against a local build or a stub of its backend. |
   | A CI job or a workflow | That job alone on a small fixture, in the pod or a build Job. |
   | A build or an image | The one target or stage that the change touches. |
   | A page | The page on a running build, with the back end stubbed. |
   | Behaviour that only a full system shows | The smallest part that holds it, such as one service and its database. |

   Name a plausible wrong implementation the case must reject.
   See the case fail on that alternative before you use its pass as proof.

3. **Measure the case.** Run it once and read its duration.
   If it takes longer than a few minutes, find the cost: a cold build of the base, an entire suite or a large fixture, for example.
   Cut it with a narrower target, cached build or smaller fixture.
   If only a slow proof works, use [When the only proof is slow](#when-the-only-proof-is-slow).

4. **Iterate on the small case.** Make the change, run the case and read the result.
   Run nothing larger while the small case fails.

5. **Confirm once.** Before the first review, prove the fix with the small case in the CI job's pinned environment: its image, tool versions and build tags.
   Once the small case passes, run the reached tests on the final head in your pod or box, within its limits, with the CI jobs' commands.
   Run heavy work on the deployment's route.
   The pull request's CI confirms the required checks and supplies the result for tests it runs that your machine cannot run.
   For a test left to the merge group or train, use the deployment's route on the final head if your machine cannot run it.
   The merge group or train runs it again before merge.
   Reuse that result instead of demanding the same suite again for review.

6. **Keep every required check.** Add the small case for fast feedback without replacing or dropping any required check.

## When the only proof is slow

When no case shorter than minutes can show the change, record why and what would make a smaller case possible, such as a fixture, a stub, a split job or a cache.
A planner records this in the plan.
A worker records it in the handoff note or the pull request body.

Read the run's own progress before you stop or restart it: elapsed time alone does not show that it is stuck.

## As a plan-review lens

When reviewing a plan, read `skill://legion-fast-feedback/references/plan-review.md` for the four questions on the small case, slow proof and required checks, and the answers that count as findings.
