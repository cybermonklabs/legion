# The commands of the conflicts and rewrites reference

Read this when `skill://legion-worker/references/conflicts-and-rewrites.md` sends you here; that file states the rule each command here carries out.

## The forward merge

The merge of step 1 of *Reintegrating the base*, left as `@`. The block fetches the issue branch with the base, since a reviewer's own commit can have moved it on GitHub.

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
  jj -R "$ws" git fetch --remote origin --branch "exact:legion/$key" --branch "exact:$ref"
  jj -R "$ws" new "exactly(heads(bookmarks(exact:\"legion/$key\") | remote_bookmarks(exact:\"legion/$key\", exact:\"origin\")), 1)" "${base}@origin" -m "$msg"
)
```

Leave the merge as `@` for step 2 of *Reintegrating the base*.
If the block fails, stop and report its output to your architect, naming the two heads that `jj -R "$LEGION_WORKSPACE" log -r 'heads(bookmarks(exact:"legion/<KEY>") | remote_bookmarks(exact:"legion/<KEY>", exact:"origin"))'` lists where they have diverged.
