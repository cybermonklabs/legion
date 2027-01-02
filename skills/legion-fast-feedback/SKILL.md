---
name: legion-fast-feedback
description: "Use when you start planning, building or testing a change, before the first edit or test run. Use it again when one try takes longer than a few minutes."
metadata:
  plugins: pi-legion
---

# Fast feedback

Get feedback in minutes, not hours, from the smallest case that shows whether the change works.

**For changes that need the steps below, done when:**
- Each change has a named case that runs in a few minutes, or a record of why only a slow proof works.
- The affected tests ran once on the final head.

## Classify the change

When planning, classify the edits the plan calls for. For a push, use the combined diff of the commits it adds.
When you merge the base into your branch, use the remerge diff (`git show --remerge-diff <merge>`) for that merge.
An empty remerge diff has no resolution edits, but the base can have removed or renamed what your branch uses: type-check the packages whose code or tests your branch changes, and leave the rest to pull-request CI.
A comment-or-prose-only change has a diff limited to comments or prose, with the exceptions below.
For that change, use pull-request CI alone. Skip the steps below and run no local build, test, type check or lint.

Use the steps below for every other change, including edits to code, config, test data, shebangs or directive comments.
Prose that a build or test reads, such as an embedded prompt or golden file, also needs these steps.
Compilers, linters, type checkers and code generators read directive comments such as `//go:build`, `//go:embed`, `//go:generate`, `//nolint`, `// biome-ignore`, `// @ts-expect-error`, `# noqa` and `# type: ignore`.

## Steps

1. **State the behaviour.** Describe in one sentence what a passing job, module, command or page shows.
   If the fix is outside your writable paths, ask your caller to include the needed paths. Do not add a workaround.

2. **Choose the smallest case.** Take the first row whose case can show the behaviour from step 1.

   | The change touches | The small case |
   | --- | --- |
   | A Lean file | `lake build` of its own module, such as `lake build Foo.Bar` for `Foo/Bar.lean`. If the behaviour shows only in the modules that import it, build those next, all in one `lake build A B C`. |
   | A Rocq file | The check of that file's own module on a warm checker that keeps its build, such as `buck/check.sh <file>` where the repository has it; its full `.vo` check once before the push. Not a new build Job or a full build for each check. |
   | A function, a module or a parser | Its unit test, or a new one, run by name. |
   | A command or an API | One call to the command or API on a local build or with a stubbed backend. |
   | A CI job or a workflow | That job alone on a small fixture, in the pod or a build Job. |
   | A build or an image | The one target or stage that the change touches. |
   | A page | The page on a running build, with the back end stubbed. |
   | System behaviour | The smallest set of components that shows the behaviour, such as one service and its database. |

   Name a plausible wrong implementation the case must reject.
   See the case fail on that alternative before you use its pass as proof.

3. **Measure the case.** Run it once and read its duration.
   If it takes longer than a few minutes, find the cost.
   Cut it with a narrower target, cached build or smaller fixture.

4. **Iterate on the small case.** Make the change. Run the chosen case and read the result.
   Run nothing larger while that case fails.

5. **Confirm once.** Before the first review, pass the chosen case in the CI job's pinned image, tool versions and build tags. A passing iteration in that setup counts.
   Once the case passes, run the tests affected by the change once at the final head.
   Use the CI jobs' commands in your pod or box within its limits. Use the deployment's instructions to route heavy work.
   Use pull-request CI to confirm its required checks and get results for the tests it runs that your machine cannot.
   For a test the repository leaves to the merge group or train, use the deployment's route at the final head if your machine cannot run it.
   Reuse the final-head results for review instead of demanding another run of the same suite.

6. **Keep every required check.** Use the small case for fast feedback. It does not replace a required check.

## When the only proof is slow

Use the smallest case that can show the change, even if it takes longer than a few minutes.
Record why no faster case works and what would make one possible.
Put this in the plan if you are the planner, or in the handoff note or pull request body if you are a worker.

Read the run's own progress before you stop or restart it: elapsed time alone does not show that it is stuck.

## As a plan-review lens

When reviewing a plan, read `skill://legion-fast-feedback/references/plan-review.md` for the four questions on the small case, slow proof and required checks, and the answers that count as findings.
