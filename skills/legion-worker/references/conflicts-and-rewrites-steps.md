# The commands of the conflicts and rewrites reference

Read this when `skill://legion-worker/references/conflicts-and-rewrites.md` sends you here; that file states the rule each command here carries out.

## Confirming a conflict

Fetch the head and the base, and use their full SHAs as `<head-sha>` and `<base-sha>`.
Run `git -C "$LEGION_WORKSPACE" merge-tree --write-tree <head-sha> <base-sha>`.
Exit status 1 with a tree id on the first line is a conflict, and the lines after it name the files.
Any other answer confirms nothing: `git merge-tree` also exits 1 for a revision it cannot read.
For a head not in the merge queue, two reads of `gh pr view <n> -R <owner>/<repo> --json headRefOid,mergeStateStatus` at one head, a minute or more apart, that both give `DIRTY` also confirm it.
Make the second read at a later wake, not in a loop.

## The forward merge

The merge of step 1 of *Reintegrating the base*: one new commit of the bookmark and the base, left as `@`.

Use the repository's commit convention for `<message>`.
Read its commit-lint configuration, or its recent commits on the base if it has none.
For example, use `chore(<scope>): merge <base> into <branch>`, or `Merge <base> into <branch>` if neither shows a convention.

Fetch the base and read its agent guide from the fetched base, with `<base>` the pull request's base branch (`gh pr view <n> -R <owner>/<repo> --json baseRefName -q .baseRefName`):

```bash
jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:<base>'
git -C "$LEGION_WORKSPACE" show 'refs/remotes/origin/<base>:AGENTS.md'
```

Where the base has no `AGENTS.md`, read `refs/remotes/origin/<base>:CLAUDE.md` the same way.
Where that guide names a forward-merge procedure, follow it as the fetched base documents it, for example across a structural move.
If it cannot make the merge, stop and report its output to your architect.
Do not make a plain merge instead.
Set the resulting merge's description with `jj -R "$LEGION_WORKSPACE" describe -m "<message>"` while it is `@`.

Where the guide names none, run this block as one shell command.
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

## A scratch merge

Run the checks that need the base's newer code on a merge that you push nowhere, outside the issue workspace:

```bash
tree=$(git -C "$LEGION_WORKSPACE" merge-tree --write-tree <head-sha> <base-sha>) &&
  merge=$(git -C "$LEGION_WORKSPACE" commit-tree "$tree" -p <head-sha> -p <base-sha> -m 'scratch merge') &&
  d=$(mktemp -d) && git -C "$LEGION_WORKSPACE" worktree add --detach "$d/tree" "$merge"
```

A conflict stops the block.
Run each such check in `$d/tree`, and record each result at `<head-sha>` with `<base-sha>` in its observed line.
Once every check has run, remove the worktree: `git -C "$LEGION_WORKSPACE" worktree remove --force "$d/tree" && rm -rf -- "$d"`.
