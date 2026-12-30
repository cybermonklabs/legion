# Patterns to keep out of a spec

Read this before the first draft and again before you request approval.

For each requirement and check, ask what breaks if you delete it and who would notice.
Where the answer is nothing, delete it.

- Put order, staging, sequencing and test procedure in the plan, never in the spec.
- Answer from the history the project already holds instead of a wait, a soak, a trial or a count that runs for hours or days.
- Test behavior on the real interface: write no circular test, no test that asserts a deletion, and no test that matches a string.
- Act on a trusted tool's result once: do not check it again after an apply, a continuous integration run, a cache, an upstream library or a revoke.
- Trace each requirement to its source and delete the rest, and credit no decision to a person who did not make it.
- Use a standard tool instead of machinery of our own.
- Guard against an attack that has happened, not against our own agents and identities.
- Keep an approval request short and in the reader's terms, with no coined term and no body text in a code block.
- Ask a person about functionality and real trade-offs, decide a how-to question yourself, and ask for no decision already made.
- State the observable failure a check shows, on the machine, window and interface the claim names, and treat no count as the outcome.
- Fix the cause instead of adding quota, disk, spend or a longer timeout.
- Ask for a control only where a check could pass having run nothing, read nothing, matched no test or enumerated nothing.
- Add no recurring alert, scheduled job, watchdog or report that nobody asked for.
- Record a scope cut and tell the person before you make it.
- Do a one-time cutover with a migration script, and add no permanent code for a one-off action and no staged migration.
- Plan the work so each part merges on its own, and name no blocker that is not one.
- Produce a minimal reproduction before you report a defect in a standard tool or patch a fork.
- Take a timeout, a cap or a deadline from a measurement, and give that measurement.
- Ask for no check that restores a deleted command or asserts an absence: ask for the positive case that fails if the behavior comes back.
- A requirement or check that names a wait of hours or days, a soak, a recurring job or alert, a production re-read of what a `before_merge` check proved, or a dependency on another change merging first states in its own text what it costs and what is lost without it. Delete it where nothing is lost.
- When an issue has several pull requests, set `branches="<owner>/<repo>:<branch>"` on every `before_merge` check in one version. Within its repository scope, a check without `branches` applies to each pull request whose branch no check names, and if any check names a branch, the merge bot requires a pass at each of those pull requests' heads.
