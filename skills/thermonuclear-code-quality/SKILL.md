---
name: thermonuclear-code-quality
description: Use when asked for a thermonuclear code-quality review, a deep maintainability audit of a branch or PR diff, or a review of abstractions, oversized files or ad-hoc branching growth.
disable-model-invocation: true
---

# Thermonuclear Code Quality

Audit one diff for maintainability. Recommend fixes that preserve behavior, except for the changes in the table's last two rows.
Propose removing code or concepts, or moving code so readers need not scan the rest of the file.
Leave judgment of behavior changes to `skill://thermonuclear-deep-review`.

**Done when:** you have checked every hunk, given evidence for each finding and written the verdict for the head you reviewed.

Review only a diff you did not write. If you wrote it, hand it to a session that did not.
Make your own scratch directory with `mktemp -d`.
Delete only paths you made, each by its exact path.
Never delete by glob in a shared directory such as `$TMPDIR`.

## Steps

1. **Read the diff.** Use the supplied range, or the current branch against its base. Read each changed file around its hunks.
   Flag problems the PR causes. Include existing code it makes harder to follow by adding lines, branches or parameters.
   A range limits what you must read, not what you report. Include problems you see in code the PR changed before the range starts.

2. **Look for code judo first.** Look for fixes that use the existing architecture to remove whole branches, helpers, modes, conditionals or layers.
   This change often removes the line-level findings too.

3. **Count concepts in a refactor.** Compare the types, functions, flags and modes a reader of the changed code must know before and after.
   If a move keeps that count, say it does not simplify the code.
   For a structural problem, ask for a change to the structure rather than a rename.

4. **Apply the table to every hunk.** For file size, compare `git show <base>:<path> | wc -l` with `git show <head>:<path> | wc -l`.
   Use `wc -l <path>` for the head count only if the working file matches the reviewed commit.
   For a rename, use the path at each commit.
   Use the range start for `<base>`. Without a range, use `git merge-base HEAD origin/<default branch>`.
   In that command, pass `<head>` instead of `HEAD` if the checkout is at a different commit.
   If you propose a remedy from either of the last two rows, state how it changes ordering or failure behavior.

5. **Trace each finding.** Quote its line at the reviewed head before you report it.
   For a boundary, type or duplicate-helper claim, find and read the relevant callers (`grep` the symbol).
   Read any existing helper you cite.

6. **Report a concrete cost.** Use the Cost column. A preference or micro-optimization qualifies only when you can name such a cost.
   If you find a structural problem, omit naming and style nits even if you do not report that problem.

7. **Ask for a new abstraction only with evidence.** Show two real callers or two ways the code will change for a new type, module or policy object.
   If neither count reaches two, treat the abstraction as the thin wrapper in row 6.

## Smells and remedies

| Smell | Cost | Remedy |
|---|---|---|
| The PR pushes a file from under 1000 lines to over 1000 | more to scan for every change | First reduce the file's size by decomposing it into helpers, modules or local abstractions. Accept this growth only when the PR names the caller or constraint that keeps the code there. |
| Ad-hoc conditionals, special cases, one-off booleans, nullable modes or flags that add cases to unrelated or already complex code. This includes a branch for one input value in a busy function or a branch whose name or comment says it is temporary. | each later change reads every branch | Change the state model to eliminate conditionals or make the special case part of a simpler default flow. If neither removes the branch, move it to its own function or use an abstraction step 7 allows. |
| Repeated conditionals or condition chains | each new case edits every chain | Use a typed model or explicit dispatcher. |
| Copy-pasted logic or duplicate branches | a fix lands in one copy | Extract a helper or pure function and collapse the copies into one flow. |
| Brittle or hidden behavior, such as relying on a value's string form or position without stating the assumption. Generic mechanisms that hide simple data-shape assumptions. | the assumption breaks with no error | State the assumption in direct code: a typed field, named constant or explicit check. |
| Thin wrappers, identity abstractions, pass-through helpers | one more layer to cross | Delete the layer. |
| Optionality, `unknown`, `any`, casts or loose ad-hoc objects that hide valid values without a reason. A fallback that silently supplies a value when the guarantee is unclear. | the type hides what the value is | Use explicit typed models or shared contracts to simplify control flow. |
| Feature logic in shared paths. Implementation details leaking through APIs. Logic in the wrong file, layer or package. | every caller of the shared path pays | Move the logic to the package that already reads or writes the data (`grep` its type). |
| A bespoke helper where the repository already has one that does the same | two helpers drift apart | Reuse the existing helper. Cite it as `path:line`. |
| A module that became more coupled (a new import of another package), stateful (new module-level state) or hard to scan. Orchestration mixed with business logic. | a change to one concern touches the others | Split into focused modules. Separate orchestration from business logic. |
| Independent work run in sequence | an order nothing needs | Run it in parallel, only when the parallel code is also simpler. |
| Related updates that can leave state half-applied | a failure leaves state no code expects | Reduce the cases that can leave the updates partly applied. |

## Approval bar

- Block only for a structural defect (such as a structural regression, a hacky abstraction or a boundary leak), or a correctness or security defect you see.

- Report improvements to comments, wording, style and other nonblocking code quality as notes, not approval conditions.

- Say directly and without rudeness when a finding blocks. A finding phrased as "maybe" or "consider" reads as optional.

## Findings

- Rate each finding against the approval bar. Give the evidence, the cost and what the problem depends on.
  Put only fixes required before the change ships on the must-fix list.

- The lead decides the disposition (act on, consider, noted or dismissed).

## Report

Start with the verdict and the short SHA of the commit you reviewed.
Use `git rev-parse --short=8 HEAD` when `HEAD` is that commit.
Pass the reviewed commit instead of `HEAD` if the checkout is at a different commit.
Without a shell, use the SHA from the brief.
A PR gate reads only this first line:

- `Verdict: APPROVE at <sha>` when no blocking finding stands.

- `Verdict: CHANGES at <sha>` when a blocking finding stands.

Write one entry per finding: `path:line`, the smell, the cost it adds and the remedy. Report few findings, each one you are sure of.
Order findings by the rubric's cost groups: step 2's structural regressions and missed code-judo moves, then rows 2-3, 7-8, 1, 9-10, then the rest.
Write each as a plain request: `this adds another special-case branch to an already busy flow. Move it into its own function.`
