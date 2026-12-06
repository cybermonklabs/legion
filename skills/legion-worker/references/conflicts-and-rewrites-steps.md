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

## An unpushed integration checkout

For a check that needs newer base code, check out the merge of `<head-sha>` and `<base-sha>` (*Confirming a conflict*) as a commit that nothing references, outside the issue workspace:

```bash
tree=$(git -C "$LEGION_WORKSPACE" merge-tree --write-tree <head-sha> <base-sha>) &&
  merge=$(git -C "$LEGION_WORKSPACE" commit-tree "$tree" -p <head-sha> -p <base-sha> -m 'unpushed integration tree') &&
  d=$(mktemp -d) && git -C "$LEGION_WORKSPACE" worktree add --detach "$d/tree" "$merge"
```

A `merge-tree` that exits other than 0 stops the block: the head conflicts, or the read failed.
Run the check in `$d/tree`, and record its result at `<head-sha>` with `<base-sha>` in its observed line.
Then run `git -C "$LEGION_WORKSPACE" worktree remove --force "$d/tree" && rm -rf -- "$d"`.

## The strict base

GitHub merges no `behind` head into a strict base: one whose ruleset's `required_status_checks` rule sets `strict_required_status_checks_policy: true`, or whose classic protection marks its required status checks `strict`.
`<base_path>` is the base escaped as `jq -rn --arg b '<base>' '$b | split("/") | map(@uri) | join("/")'` prints it.
Run one command at a time:

```bash
gh api graphql -f query='query($o:String!,$r:String!,$b:String!){repository(owner:$o,name:$r){mergeQueue(branch:$b){id}}}' -f o='<o>' -f r='<r>' -f b='<base>' --jq '.data.repository.mergeQueue.id // "none"'
gh api --paginate "repos/<o>/<r>/rules/branches/<base_path>" --jq '.[] | select(.type == "required_status_checks") | .parameters.strict_required_status_checks_policy'
gh api "repos/<o>/<r>/branches/<base_path>/protection/required_status_checks" --jq .strict
```

A queue id from the first read is a base with a merge queue, where `behind` starts no merge.
With `none`, the base is strict where the second or the third read prints `true`; a `404` from the third is a base with no classic required status checks.
Where GitHub refuses the third read, which needs the administration read, a head GitHub reads `BEHIND` on a base with no merge queue is on a strict base: the forward-merge comment names the `BEHIND` read and the refused read.
Where the first read fails, merge nothing for `behind`, and tell your architect.
