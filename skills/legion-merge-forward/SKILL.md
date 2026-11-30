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

1. **REQUIRED: Fetch first.** `<base>@origin` moves only on a fetch. A merge of an old base leaves the conflict that GitHub reports.
2. **REQUIRED: Make the merge commit from the bookmark, not from `@`.** `@` can hold the edits of another role. If you have commits of the change that are not pushed, first set `legion/<KEY>` to the newest of them.

   ```bash
   jj new legion/<KEY> <base>@origin -m "<message in the commit convention of the repository>"
   ```

   The edits of the old `@` stay in that commit, off the disk.
3. **REQUIRED: Resolve in the merge commit.** jj writes each conflict into the files of that commit, and it does not stop.
   - Keep the intent of both sides.
   - Where the base changed code that the change uses, make the change fit it in the same commit. Do this also where no text conflict shows.
   - Ask `codegraph` for the callers and the impact of each symbol that the base changed and that the change uses.
4. **REQUIRED: Check the merged tree, not each side.** A clean merge shows only that the text merged. Work can break with no conflict marker. The step passes when each item below holds.
   - Build with each build tag that CI uses. A plain build skips each file behind a tag.
   - Run each whole package that the merge reaches. A run of tests by name misses the tests that the base added.
   - Compile each file that the base added against the code of the branch.
   - Read each reader of a record, a table or a schema that either side changed. Code that compiles can still ignore a field that the other side added.
   - Keep the data and the migrations of both sides, in the order that the docs of the repository give.
   - Where you resolved a conflict, compare your resolution with the tree that `git merge-tree --write-tree` writes for the two parents. Each line that your resolution drops or restores must be on purpose.
   - On a fail, make each fix in the merge commit. When each item holds, run `jj new`. jj puts each later edit into `@`, so a later edit would change the commit that you push.
5. **REQUIRED: Push only when step 4 passes,** and each check that your role prompt asks for before the push passes. jj moves no bookmark when you make a commit. So set `legion/<KEY>` to the merge commit, and push that bookmark.
6. **REQUIRED: Ask for the checks of the new head.** A result counts only at the commit that it read. Your role prompt says who records the checks, and whether the merge needs a review.
