---
name: legion-fast-feedback
description: "Use when you start to plan, build or test a change, before the first edit or test run. Also use when one try takes longer than a few minutes to show whether the change works."
---

# Fast feedback

If the change is comment-or-prose-only, run no local build, test, type check or lint for it, and skip the steps below: the pull request's CI tests it.
A change is comment-or-prose-only when the diff of the commits that your push adds, or the remerge diff (`git show --remerge-diff <merge>`) of a base merge, is not empty and changes only comments or prose.
It is not when it edits a directive comment, which a compiler, linter, type checker or code generator reads, such as `//go:build`, `//go:embed`, `//go:generate`, `//nolint`, `// biome-ignore`, `// @ts-expect-error`, `# noqa` or `# type: ignore`, or a shebang, or when it changes code, config, test data, or prose that a build or test reads, such as an embedded prompt or a golden file.
For every other change, get a pass or a fail in minutes, not hours.
Iterate on the smallest case that shows the change working.
Run the tests that the change reaches once, at the end, in your pod or box, to confirm.

**For every other change, done when:**
- each change has a named small case that runs in minutes
- the tests that the change reaches ran once on the final head, in your pod or box
- every required check is still required

## Steps

1. **Name what must change.** Write in one sentence the behaviour that a passing run shows: the job, the module, the command or the page.
   Fix the code that defines the behaviour, not only the reported example.
   Where that code is outside your writable paths, ask your caller for the scope, and add no workaround in a file that you may write.
2. **Find the smallest case that shows it.** Take the first row that fits:

   | The change touches | The small case |
   | --- | --- |
   | A function, a module or a parser | Its unit test, or a new one, run by name. |
   | A command or an API | One call against a local build or a stub of its backend. |
   | A CI job or a workflow | That job alone on a small fixture, in the pod or a build Job. |
   | A build or an image | The one target or stage that the change touches. |
   | A page | The page on a running build, with the back end stubbed. |
   | Behaviour that only a full system shows | The smallest part that holds it, such as one service and its database. |

   Name the plausible wrong implementation that the case must reject.
   Show the case failing on that alternative before you use its pass as proof.

3. **Time it.** Run the small case once and read how long it took. Where it takes longer than a few minutes, find what costs the time. Examples are a cold build of the base, a whole suite or a large fixture. Cut that cost with a narrower target, a cached build or a smaller fixture.
4. **Iterate on it.** Change, run the small case, read the result, and change again. Run nothing larger while the small case fails.
5. **Confirm once.** Before the first review, prove the fix with the small case in the CI job's pinned environment: its image, tool versions and build tags. When the small case passes, run on the final head, in your pod or box, the tests that the change reaches, with the commands of the CI jobs that run them, within its limits; heavy work goes on the route that the deployment's instructions give. The pull request's CI run then confirms the required checks, and is the result for each test your machine cannot run that it runs. A test that the repository leaves to the merge group or train, such as a slow one, goes at the final head on the deployment's route where your machine cannot run it; the merge group or train runs it again before the change lands. Reuse that result instead of demanding the same suite again for review.

6. **Keep every required check.** A small case adds speed. It removes no check, and it never stands in for a required check.

## When the only proof is slow

Where no case shorter than minutes can show the change, say so where the work is recorded. A planner uses the plan. A worker uses the handoff note or the pull request body. Say why no smaller case exists, and what would make one. Examples are a fixture, a stub, a split job or a cache.

Elapsed time alone is no proof that a run is stuck. Read the run's own progress before you stop or restart it.

## As a plan-review lens

A reviewer of a plan with this skill asks four questions for each change other than the comment-or-prose-only change above.
Does each task name its small case and its one run of the tests that its change reaches?
Does a task test each change with that run?
Does a slow proof omit why no smaller case exists, or what would make one?
Does the plan drop a required check to save time?
A "no" to the first question is a finding, and so is each "yes" to the other three.
