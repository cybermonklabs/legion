# The commands of the conflicts and rewrites reference

Read this when `skill://legion-worker/references/conflicts-and-rewrites.md` sends you here; that file states the rule each command here carries out.

## The forward merge

The merge of step 1 of *Reintegrating the base*: one new commit of the bookmark and the base, left as `@`.
The block fetches the base and lists the structural-move maps (`tools/moves/registry/<id>/manifest.json`) that the branch adds and that the base gained since the branch forked.
With none, it merges with a plain `jj new`.
With one the base gained, it builds `legion-carry` from the base's `tools/` (the branch's own copy may predate the maps) in a temporary directory outside the workspace, which jj would snapshot into `@`, and carries the branch across the moves.
With one the branch adds and the base lacks, the branch is a move: it applies that map to the base's tree with `legion-carry apply`, as the move's map test requires.
A map both list is the base's move, which a branch stacked on the move already holds: the branch is carried, not applied, since `apply` keeps none of the branch's own work.

1. Run the block whole, as one shell command: it derives all it uses, and a command that fails stops it.
   Put the pull request's number for `<n>`, and for `<message>` a message in the repository's own commit convention (its commit-lint configuration, else its recent commits on the base), such as `chore(<scope>): merge <base> into <branch>`, or `Merge <base> into <branch>` where none shows.

   ```bash
   (
     set -euo pipefail
     ws=$LEGION_WORKSPACE key=<KEY> msg="<message>"
     ref=$(gh pr view <n> -R <owner>/<repo> --json baseRefName -q .baseRefName)
     base=$(jq -n --arg r "$ref" '$r')
     jj -R "$ws" git fetch --remote origin --branch "exact:$ref"
     store=$(jj -R "$ws" git root)
     g=(git --git-dir="$store")
     fork=$("${g[@]}" merge-base "legion/$key" "origin/$ref")
     maps=(--no-renames --name-only --diff-filter=A -- 'tools/moves/registry/*/manifest.json')
     own=$("${g[@]}" diff "$fork" "legion/$key" "${maps[@]}")
     new=$("${g[@]}" diff "$fork" "origin/$ref" "${maps[@]}")
     [ -z "$new" ] || own=$(grep -vxF "$new" <<<"$own" || true)
     echo "maps the branch adds and the base lacks: ${own:-none}; maps the base gained: ${new:-none}"
     if [ -z "$own$new" ]; then
       jj -R "$ws" new "legion/$key" "${base}@origin" -m "$msg"
       exit 0
     fi
     d=$(mktemp -d)
     trap 'rm -rf "$d"' EXIT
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

2. Read its exit code.
   On `0`, `@` is the merge, described with `<message>`: go on with step 2 of *Reintegrating the base*, which resolves any jj conflict in it.
   On any other, read the output's last `Next:` line.
   Where it says the merge is made or is `@`, run the commands it names, then `jj -R "$LEGION_WORKSPACE" describe -m "<message>"`, and go on with step 2.
   Where it names another command, run it (its `jj abandon` names only commits the block or `legion-carry` made), then run the block again.
   Where it has none, or the block fails again, stop and report the output to your architect.
   Never merge with a plain `jj new` instead.

## The conflict read

The read of *Reintegrating the base* that confirms a conflict: the head onto the tip of the base.
`<base>` is the pull request's base branch, and `<head>` is the sha of its tip.

1. Fetch the base, then read the head onto its tip:

   ```bash
   git -C "$LEGION_WORKSPACE" fetch --no-tags origin '+refs/heads/<base>:refs/remotes/origin/<base>'
   git -C "$LEGION_WORKSPACE" merge-tree --write-tree --name-only refs/remotes/origin/<base> <head>
   ```

2. Read the exit status and the first line. A tree id is 40 hexadecimal characters, or 64 in a SHA-256 repository.
   Exit status 0 with a tree id as the first line is a clean merge: the read names no conflict.
   Exit status 1 with a tree id as the first line is a conflict: the lines after the tree id, up to the first blank line, name the files that conflict.
   Any other result is a failed read, which decides nothing: `git merge-tree` also exits 1 for a revision it cannot read, and then prints no tree id.
3. A clean read answers a single `DIRTY` read, which was stale: merge nothing for it, and tell whoever asked for the merge, quoting the read.
   Outside the merge queue, two `DIRTY` reads at least a minute apart, or the daemon's merge-forward message, confirm the conflict even so: merge, and name those reads in place of the files.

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
