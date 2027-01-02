# Rules for a spec, and patterns to keep out of it

Read this before you draft or revise a spec, and again before you request approval.

## The text

- Write the spec in `skill://asd-ste100`'s strict mode.
- Describe the current design, not the person or how people reached it.
  Keep their words out of quotes and uploads.
  Link to what the person wrote, not to a spec's or proxy's retelling of it.
- Call their words a rule only if they did.
- Cite code by file and symbol, not by line number.
- For each issue you cite, say why it matters to this reader (`skill://plain-words`).
- An out-of-outline spec needs no version for form alone.
  Rewrite the affected parts in the outline and move their ask blocks with `doc-edit`'s `move`.

## Patterns to keep out

For each requirement and check, ask what breaks if you delete it and who would notice.
Where the answer is nothing, delete it.

- Put order, sequencing and test procedure in the plan, never in the spec.
- Answer from the history the project already holds instead of a wait, a soak, a trial or a count that runs for hours or days.
- Test behavior on the real interface: write no circular test, no test that asserts a deletion, and no test that matches a string.
- Act on a trusted tool's result once: do not check it again after an apply, a continuous integration run, a cache, an upstream library or a revoke.
- Trace each requirement to its source and delete the rest, and credit no decision to a person who did not make it.
- Use a standard tool instead of machinery of our own.
- Guard against an attack that has happened, not against our own agents and identities.
  No check needs a real person to act.
  Where a requirement names a person's action, the check uses a test person: Dispatch's dev sign-in on a local Dispatch (the Legion repository's `packages/envoy/scripts/dev-stack.sh` starts one), or a test account where the environment has one.
  Where no test identity can do it, the plan names what is missing and asks for it.
  In a check, only money, people's access, the statement of a theorem and approval of a requirement or a weaker check need a real person.
- Keep an approval request short and in the reader's terms, with no coined term and no body text in a code block.
- Ask a person about functionality and real trade-offs, decide a how-to question yourself, and ask for no decision already made.
- State the observable failure a check shows, on the machine, window and interface the claim names, and treat no count as the outcome.
- Fix the cause instead of adding quota, disk, spend or a longer timeout.
- Beyond the `negative_control` that Dispatch requires, ask for an extra control only where a check could pass having run nothing, read nothing, matched no test or enumerated nothing.
- Add no recurring alert, scheduled job, watchdog or report that nobody asked for.
- Record a scope cut and tell the person before you make it.
- Do a one-time cutover with a migration script, and add no permanent code for a one-off action and no staged migration.
- Plan the work so each independent part merges on its own, and name no blocker that is not one.
- Produce a minimal reproduction before you report a defect in a standard tool or patch a fork.
- Take a timeout, a cap or a deadline from a measurement, and give that measurement.
- Ask for no check that restores a deleted command or asserts an absence: ask for the positive case that fails if the behavior comes back.
- In `ci_check`, name a job that runs the exact check on every applicable pull-request revision, or `bazel://package:target#TestCase` for a test that the merge group's build must prove.
  Name one job or one target in each `ci_check`: give each test its own check.
  Follow the repository's job exclusions, and name no job that `dispatch issue --help` reserves, such as `ci` or `ci-ok`.
- Put the procedure of an `after_merge` or `default_branch` check in the default-branch or deploy CI job where that job can exercise the behavior, and keep its `run`.
  The assigned recorder records the job's observation with `dispatch result --issue` and a `--negative-control`, without running the check again: a green job records no result.
- When an issue has several pull requests, set `branches="<owner>/<repo>:<branch>"` on every `before_merge` check in one version. Within its repository scope, a check without `branches` applies to each pull request whose branch no check names, and if any check names a branch, the merge bot requires a pass at each of those pull requests' heads.
