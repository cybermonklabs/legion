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

## The conflict read

The read of *Reintegrating the base* that confirms a conflict: the head onto the tip of the base.
`<base>` is the pull request's base branch, and `<head>` is the sha of its tip.

1. Fetch the base, then read the head onto its tip:

   ```bash
   git -C "$LEGION_WORKSPACE" fetch --no-tags origin '+refs/heads/<base>:refs/remotes/origin/<base>'
   git -C "$LEGION_WORKSPACE" merge-tree --write-tree --name-only refs/remotes/origin/<base> <head>
   ```

2. Read the exit status and the first line.
   A tree id is 40 hexadecimal characters, or 64 in a SHA-256 repository.
   Exit status 0 with a tree id as the first line is a clean merge: the read names no conflict.
   Exit status 1 with a tree id as the first line is a conflict: the lines after the tree id, up to the first blank line, name the files that conflict.
   Any other result is a failed read, which decides nothing: `git merge-tree` also exits 1 for a revision it cannot read, and then prints no tree id.

3. A clean read answers a single `DIRTY` read, which was stale: merge nothing for it, and tell whoever asked for the merge, quoting the read.
   Outside the merge queue, two `DIRTY` reads at least a minute apart, or the daemon's merge-forward message, confirm the conflict even so: merge, and in place of the files the forward-merge comment names both reads with the time of each, or the message by the head it names and the time it reached you.
   That comment still names the base SHA, and you post it before the push.

## The unpushed merge tree

The run of *Reintegrating the base* for a check that needs the base's newer code: the check runs on a merge of the head and the base's tip that nothing references and nothing pushes.
It needs the fetch of *The conflict read*.

1. Run these commands one at a time, and stop where the first exits other than 0: the head then conflicts, and *The conflict read* decides.

   ```bash
   tree=$(git -C "$LEGION_WORKSPACE" merge-tree --write-tree refs/remotes/origin/<base> <head>)
   merge=$(git -C "$LEGION_WORKSPACE" commit-tree "$tree" -p <head> -p refs/remotes/origin/<base> -m 'unpushed merge tree')
   d=$(mktemp -d) && git -C "$LEGION_WORKSPACE" worktree add --detach "$d/tree" "$merge"
   ```

2. Run the check in `$d/tree`, a worktree outside the issue workspace.

3. Remove the worktree: `git -C "$LEGION_WORKSPACE" worktree remove --force "$d/tree" && rm -rf -- "$d"`.

## The strict base

The read of *Reintegrating the base* that decides whether a `BEHIND` head needs the base merged forward.
GitHub merges no head that is behind a strict base, which is either a ruleset's `required_status_checks` rule with `strict_required_status_checks_policy: true` or classic branch protection whose required status checks are `strict`.
A merge for a strict base, whether a read below shows the strict rule or step 3 takes it from `BEHIND`, comes only once the head is approved: through the architect's send-back of a `behind` head, or by the merger in `merging`, never before the review.
`<base_path>` is the base branch escaped as `jq -rn --arg b '<base>' '$b | split("/") | map(@uri) | join("/")'` prints it, since a raw `#` or `%` reads another branch.

1. Read the base's rules, its classic protection and its merge queue, one command at a time:

   ```bash
   gh api --paginate "repos/<o>/<r>/rules/branches/<base_path>" --jq '.[] | select(.type == "required_status_checks") | .parameters.strict_required_status_checks_policy'
   gh api "repos/<o>/<r>/branches/<base_path>/protection/required_status_checks" --jq .strict
   gh api graphql -f query='query($o:String!,$r:String!,$b:String!){repository(owner:$o,name:$r){mergeQueue(branch:$b){id}}}' -f o='<o>' -f r='<r>' -f b='<base>' --jq '.data.repository.mergeQueue.id // "none"'
   ```

2. A queue id from the third read is a base with a merge queue, where `BEHIND` starts no merge: that read answers a queue that a ruleset or classic protection requires, and the first read shows a ruleset's alone.
   Otherwise the base is strict where the first or the second read prints `true`.
   A `404` from the second read is a base with no classic required status checks.

3. The second read needs the repository's administration read.
   Where GitHub refuses it or the first read, GitHub's own `BEHIND` is its up-to-date rule: a head that GitHub reads `BEHIND` on a base whose third read prints `none` is on a strict base.
   The forward-merge comment of that merge names GitHub's `BEHIND` read, the refused read and the base SHA.
   Where the third read fails, the base's merge queue is unknown: merge nothing for `BEHIND`, and tell your architect.
