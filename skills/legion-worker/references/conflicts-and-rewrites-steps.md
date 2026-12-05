# The commands of the conflicts and rewrites reference

Read this when `skill://legion-worker/references/conflicts-and-rewrites.md` sends you here; that file states the rule each command here carries out.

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

## The required rewrite

The push of step 2 of *A rewrite a repository rule requires*: the old head to a keep branch, then the issue branch to the new head.

Build the new history in a clone of the repository under `$TMPDIR`, outside `$LEGION_WORKSPACE`, with the commands the repository's rule or your deployment gives for it.
Then run this block as one shell command in that clone.
Replace `<KEY>`, `<old>` and `<new>` with the issue key, the old head and the new head, each a full commit id.

```bash
(
  set -euo pipefail
  key=<KEY> old=<old> new=<new>
  keep="$(printf %s "$key" | tr '[:upper:]' '[:lower:]')/keep-${old:0:12}"
  test "$(git rev-parse "$old^{tree}")" = "$(git rev-parse "$new^{tree}")"
  git push origin "$old:refs/heads/$keep"
  git push --force-with-lease="refs/heads/legion/$key:$old" origin "$new:refs/heads/legion/$key"
  echo "old head $old, kept on $keep; new head $new; tree $(git rev-parse "$new^{tree}")"
)
```

If the block fails, stop and report its output to your architect: a refused lease means another push moved the branch.
Then put the workspace on the new head: `jj -R "$LEGION_WORKSPACE" git fetch`, then `jj -R "$LEGION_WORKSPACE" new legion/<KEY>@origin`.
