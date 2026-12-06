---
name: legion-merge-forward
description: "Use when you merge the base branch into a Legion issue branch: a conflict, the daemon's merge-forward message, code that only the base has, or a retarget. Also when a merge shows no conflict and looks done."
---

# Merge the base forward

Bring the base into the issue branch as one merge commit that keeps the intent of both sides. Then push it, so that the roles check the new head again.

**Done when:** you pushed the merge commit on `legion/<KEY>`, it passed step 4, and the checks of the new head run again.

## When to merge

Merge the base only in these cases. Each merge makes a new head, which runs CI again and can make a review stale.

- The pull request conflicts with its base: `mergeable` reads `CONFLICTING`, and `mergeStateStatus` reads `DIRTY`.
- The daemon's merge-forward message asks you to merge.
- The change needs code that only the base has, such as the fix for a red check.
- Newer code on the base breaks the change.
- The base requires a current head, and `mergeStateStatus` reads `BEHIND`.
- The pull request moved to another base.

Merge. Do not rebase. A merge keeps each pushed commit that the reviews, the CI runs and the stacked branches name. So the next review reads only your resolution.

## Steps

The pushed merge commit is the record of these steps.

1. **REQUIRED: Use the issue bookmark, not `@`.** If you have unpushed commits to include, set `legion/<KEY>` to the newest one first.
   The old `@` may hold another role's edits.
   They stay in that commit.

2. **REQUIRED: Merge by the repository's own procedure.**
   Write the merge's message in the repository's commit convention: read its commit-lint configuration, or else its recent commits on the base.
   With neither, use `Merge <base> into <branch>`.

   Where the repository documents a forward-merge procedure that applies, such as one across a structural move, follow it.
   If that procedure cannot make the merge, stop and report its output to your architect.
   A plain merge would skip what that procedure carries, so make none instead.

   Where no documented procedure applies, make the merge this way:

   - Read the pull request's base branch on GitHub.
   - Fetch only that branch from `origin`, by its exact name, because jj reads a bare name as a pattern.
   - Make the merge at `@` with `jj new`, from the issue bookmark and the base at `origin`, with your message.
     Quote the base's name as a string in the revset, because a branch name can hold characters that a revset reads otherwise.

   If a step fails, stop and report its output to your architect.
   The merge at `@` can hold conflicts.
   Resolve them in step 3 before you run `jj new`.

3. **REQUIRED: Resolve in the merge commit.** jj writes each conflict into the files of that commit, and it does not stop.
   - Keep the intent of both sides.
   - Where the base changed code that the change uses, make the change fit it in the same commit. Do this also where no text conflict shows.
   - Ask `codegraph` for the callers and the impact of each symbol that the base changed and that the change uses.

   - If a generated file conflicts, restore that file from the fetched base.
     Resolve the source conflicts and build the merged source.
     Run the repository's documented generator.
     Keep its output in this merge commit before you run `jj new`.

4. **REQUIRED: Check the merged tree, not each side.** Run `jj new` after you resolve the merge and before you run the checks.
   The resolved merge is now the working copy's single parent (`@-`).
   - Build with each build tag that CI uses. A plain build skips each file behind a tag.
   - Run by name each test that the base added and each test of the files that the merge changed. A whole-package run goes where the repository's docs send it, such as CI or the deployment's heavy-work route.
   - Compile each file that the base added against the code of the branch.
   - Read each reader of a record, a table or a schema that either side changed. Code that compiles can still ignore a field that the other side added.
   - Keep the data and the migrations of both sides, in the order that the docs of the repository give.
   - Where you resolved a conflict, compare your resolution with git's own merge of the two parents, as a tree that `git merge-tree` writes. Each line that your resolution drops or restores must be on purpose.
   - On a failed check, run `jj edit @-` and fix the merge commit.
     Run `jj new` and repeat the checks.
5. **REQUIRED: Push only when step 4 passes,** and each check that your role prompt asks for before the push passes.
   Set `legion/<KEY>` to the checked merge (`@-`) and push that bookmark.
6. **REQUIRED: Ask for the checks of the new head.** A result counts only at the commit that it read. Your role prompt says who records the checks, and whether the merge needs a review.
   A check that the files from the base or the resolution can reach runs again. A check that the merge was made for has no pass to carry.
   Each other check is recorded again at the new head.
   Give the old head, why the merge cannot reach it, and the earlier pass's negative control.
