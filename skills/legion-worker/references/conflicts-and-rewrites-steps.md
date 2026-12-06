# The commands of the conflicts and rewrites reference

Read this when `skill://legion-worker/references/conflicts-and-rewrites.md` sends you here; that file states the rule each command here carries out.

## Confirming a conflict

Fetch the pull request's current head and base with the repository's fetch procedure.
Use their full commit SHAs as `<head-sha>` and `<base-sha>`.
Any one of these confirms a conflict:

- Run `git merge-tree --write-tree <head-sha> <base-sha>`.
  A report of conflicting files confirms the conflict.
  A command failure without that report does not.

- Read `gh pr view <n> -R <owner>/<repo> --json headRefOid,baseRefName,baseRefOid,mergeable,mergeStateStatus`.
  Two reads of the same head and base branch, at least a minute apart, confirm a conflict if both report `DIRTY` or `CONFLICTING`.
  Use a later wake for the second read, not a polling loop.

- The daemon's merge-forward message for that head and base confirms the conflict.

## The forward merge

The merge of step 1 of *Reintegrating the base*: one new commit of the bookmark and the base, left as `@`.

Use the repository's commit convention for `<message>`.
Read its commit-lint configuration, or its recent commits on the base if it has none.
For example, use `chore(<scope>): merge <base> into <branch>`, or `Merge <base> into <branch>` if neither shows a convention.

Follow the target repository's documented forward-merge procedure when it applies, for example across a structural move.
If it cannot make the merge, stop and report its output to your architect.
Do not make a plain merge instead.
Set the resulting merge's description with `jj -R "$LEGION_WORKSPACE" describe -m "<message>"` while it is `@`.

If no documented procedure applies, run this block as one shell command.
Replace `<KEY>`, `<message>`, `<n>` and `<owner>/<repo>` with the issue key, merge description, pull request number and target repository.

```bash
(
  set -euo pipefail
  ws=$LEGION_WORKSPACE key=<KEY> msg="<message>"
  ref=$(gh pr view <n> -R <owner>/<repo> --json baseRefName -q .baseRefName)
  base=$(jq -n --arg r "$ref" '$r')
  jj -R "$ws" git fetch --remote origin --branch "exact:$ref"
  jj -R "$ws" new "legion/$key" "${base}@origin" -m "$msg"
)
```

Leave the merge as `@` for step 2 of *Reintegrating the base*.
If the block fails, stop and report its output to your architect.
