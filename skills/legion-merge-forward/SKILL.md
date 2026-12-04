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

2. **REQUIRED: Fetch and merge in one block.** Fill in the issue key, pull request number, repository and commit message, then run the block whole.
   It fetches the pull request's exact base and looks for move maps added since the issue branch forked.
   A move map is `tools/moves/registry/<id>/manifest.json`.
   No new maps means a plain merge.
   Apply the issue branch's map only when the base lacks it.
   If both sides list the same map, carry instead of applying it again: applying would discard the issue branch's own work.
   Build `legion-carry` from the fetched base.
   Keep the temporary build directory outside the workspace.

   ```bash
   (
     set -euo pipefail
     ws=$LEGION_WORKSPACE key='<KEY>' msg="<message>"
     ref=$(gh pr view '<n>' -R '<owner>/<repo>' --json baseRefName -q .baseRefName)
     base=$(jq -n --arg r "$ref" '$r')
     jj -R "$ws" git fetch --remote origin --branch "exact:$ref"
     store=$(jj -R "$ws" git root)
     g=(git --git-dir="$store")
     fork=$("${g[@]}" merge-base "legion/$key" "origin/$ref")
     maps=(--no-renames --name-only --diff-filter=A -- 'tools/moves/registry/*/manifest.json')
     own=$("${g[@]}" diff "$fork" "legion/$key" "${maps[@]}")
     new=$("${g[@]}" diff "$fork" "origin/$ref" "${maps[@]}")
     if [ -n "$new" ]; then
       own=$(grep -Fvx -e "$new" <<<"$own" || [ "$?" -eq 1 ])
     fi
     echo "maps the branch adds and the base lacks: ${own:-none}; maps the base gained: ${new:-none}"
     if [ -z "$own$new" ]; then
       jj -R "$ws" new "legion/$key" "${base}@origin" -m "$msg"
       exit 0
     fi
     d=$(mktemp -d)
     trap 'rm -rf -- "$d"' EXIT
     "${g[@]}" archive "origin/$ref" tools | tar -x -C "$d"
     go -C "$d/tools" build -o "$d/legion-carry" ./moves/cmd/legion-carry
     if [ -n "$own" ]; then
       [ "$(wc -l <<<"$own")" -eq 1 ] || { echo "the branch adds more than one map: $own"; exit 1; }
       set -- apply -C "$ws" "$(basename "$(dirname "$own")")" "${base}@origin"
     else
       set -- --no-commit -C "$ws" "${base}@origin"
     fi
     jj -R "$ws" new "legion/$key"
     rc=0
     "$d/legion-carry" "$@" 2>&1 | tee "$d/out" || rc=$?
     [ "$rc" -eq 0 ] || { [ "$rc" -eq 2 ] && grep -q '^legion-carry: CONFLICT:' "$d/out"; } || exit "$rc"
     jj -R "$ws" describe -m "$msg"
   )
   ```

   Exit `0` leaves the described merge at `@`, possibly with conflicts.
   Resolve them in step 3 before running `jj new`.
   On any other exit, read the last `Next:` line.
   If it says the merge already exists, finish the recovery it names.
   Describe that merge at `@` with `jj -R "$LEGION_WORKSPACE" describe -m "<message>"` and continue at step 3.
   Leave any `jj new`, bookmark move or push in the diagnostic until its normal step.
   Otherwise follow `Next:` and retry the block once.
   If there is no `Next:` line or the retry fails, stop and report the output to your architect.
   Do not substitute a plain merge.

3. **REQUIRED: Resolve in the merge commit.** jj writes each conflict into the files of that commit, and it does not stop.
   - Keep the intent of both sides.
   - Where the base changed code that the change uses, make the change fit it in the same commit. Do this also where no text conflict shows.
   - Ask `codegraph` for the callers and the impact of each symbol that the base changed and that the change uses.

   - If a generated file conflicts, restore that file from the fetched base.
     Resolve the source conflicts and build the merged source.
     Run the repository's documented generator.
     Keep its output in this merge commit before you run `jj new`.

4. **REQUIRED: Check the merged tree, not each side.** Run `jj new` after you resolve the merge and before you run the checks.
   The resolved merge is now the working copy's single parent (`@-`), which `TestRegistryMoves` reads.
   - Build with each build tag that CI uses. A plain build skips each file behind a tag.
   - Run each whole package that the merge reaches. A run of tests by name misses the tests that the base added.
   - Compile each file that the base added against the code of the branch.
   - Read each reader of a record, a table or a schema that either side changed. Code that compiles can still ignore a field that the other side added.
   - Keep the data and the migrations of both sides, in the order that the docs of the repository give.
   - Where you resolved a conflict, compare your resolution with the tree that `git merge-tree --write-tree` writes for the two parents. Each line that your resolution drops or restores must be on purpose.
   - On a failed check, run `jj edit @-` and fix the merge commit.
     Run `jj new` and repeat the checks.
5. **REQUIRED: Push only when step 4 passes,** and each check that your role prompt asks for before the push passes.
   Set `legion/<KEY>` to the checked merge (`@-`) and push that bookmark.
6. **REQUIRED: Ask for the checks of the new head.** A result counts only at the commit that it read. Your role prompt says who records the checks, and whether the merge needs a review.
