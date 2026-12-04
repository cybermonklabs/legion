# Structural moves and `legion-carry`

A structural move renames files, splits a file into one file per entry, or extracts declarations into a new Go package, and changes no behaviour.
Each move ships a map, `tools/moves/registry/<id>/manifest.json`, and lands through the merge queue like any other pull request: no queue pause.
Every open pull request then crosses the move with one local command, `legion-carry`, in its owner's own git checkout or jj workspace.

The carry applies every map the target added since the branch's merge base B to B and to the branch head H, and merges the target U with T(H) over T(B) in one `git merge-tree`.
The branch's own edits, new files under a moved directory and new callers of a moved package included, end up at the new paths, and nothing the move did conflicts.

This build handles `file_rename`.
`go_decl_extract` and `file_split` are refused as an `unsupported-kind` until their transforms land.

## Build `legion-carry`

Build it from `main`'s `tools/` module, not from the branch you carry, which may predate the tool or a transform a newer move needs:

```bash
git fetch origin
src=$(mktemp -d) && git worktree add --detach "$src" origin/main
GOTOOLCHAIN=local go -C "$src/tools" mod download
GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go -C "$src/tools" build -o "$HOME/.local/bin/legion-carry" ./moves/cmd/legion-carry
git worktree remove "$src"
```

`go mod download` fetches the modules `tools/go.sum` pins, checked against it; the `GOPROXY=off` build then reads the module cache alone, so a dependency update never changes a reviewed move.
It needs git 2.43 or later, and jj on `PATH` for a jj workspace.
It computes the merge without your global and system git configuration and attributes, so no merge driver, rename setting or conflict style of yours changes it, and it keeps only the `GIT_SSH*`, `GIT_ASKPASS`, `GIT_TERMINAL_PROMPT`, `GIT_TRACE*` and identity variables of your environment for that.
In a Git checkout, the carry writes and commits with your Git configuration, including signing, hooks and filters.
In a jj workspace, it uses the name and email from jj for the merge commit. It does not run Git commit hooks or use jj's signing configuration.
In a partial clone a blob the merge needs is fetched with the repository's own configuration alone: for a private repository, set its credential helper in the repository (`git config credential.helper <helper>`).

## The map

```json
{
  "id": "20261201120000-asks",
  "kind": "file_rename",
  "sources": ["packages/envoy/internal/dispatch/asks"],
  "destinations": ["packages/envoy/internal/dispatch/modules/asks"],
  "non_go_targets": [".github/go-legs.yaml", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"],
  "symbols": {"internal/dispatch/asks": "internal/dispatch/modules/asks"},
  "reads": ["packages/envoy/**"],
  "writes": ["packages/envoy", ".github/go-legs.yaml", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"]
}
```

- `id` is `<YYYYMMDDHHMMSS>-<slug>`: the UTC second you made the move, and a lower-case slug.
  The registry directory has the same name.
  Maps apply in the order of `main`'s first-parent history, never by ID; maps one merge brings at once (a stacked parent's carry merge) keep the order of that merge's second parent's history, and one commit that adds two maps is refused (`unordered-move-map`).

- `kind` is `file_rename`, `file_split` or `go_decl_extract`; anything else is refused.

- A `file_rename` pairs each source (a file, or a directory and everything under it) with the destination at the same index.
  It moves every tracked path under the source, rewrites Go imports of the moved package and of the packages below it (the import path comes from the nearest `go.mod`), and, where the directory's last element changes, renames the package clause and names the import in each importer, so qualified references still compile.
  It rewrites each relative TypeScript and JavaScript specifier (one that starts with `./` or `../`, or is `.` or `..`) that names a moved file, in the moved files and in the files `reads` selects: `import` and `export … from`, `import()` and `typeof import()`, `require()` and `import x = require()`, `new URL(…, import.meta.url)`, and `mock.module()`.
  It resolves a specifier to every file Bun or TypeScript (`moduleResolution: "Bundler"`) can choose for it, and writes the path from the file's new directory to the target's new path in the specifier's own form: its quote, its ending or none, `.js` for a `.ts` file, a directory without `/index`, and a `?…` or `#…` suffix.
  Where that form cannot name the target, it writes the nearest form that does (`./lib/entry` for `./lib/widget` when `lib/widget/index.ts` becomes `lib/entry.ts`).
  A bare specifier, a specifier built at run time (a template with a substitution, or an argument that is no literal), and CSS and HTML are left as they are.
  It refuses `ambiguous-specifier` where a specifier's targets would move apart or the moved tree would make it name another file, `unscanned-module` for a file it cannot read to its end, and `moved-under-source` for a tree on which a moved path lands at or under a source, which a second application would move again.

- `non_go_targets` selects the other files whose text it rewrites: each source path, each old import path and each key of `symbols`, matched at path boundaries (`internal/dispatch/asks` inside `internal/dispatch/askstats` is left alone).
  `symbols` is for references written relative to a module, as in `.github/go-legs.yaml`.
  It never changes the text inside a relative specifier of a TypeScript or JavaScript file: only the specifier rewrite does.

- `reads` and `writes` are paths or globs (`**` matches any number of segments); a path with no glob character means itself and everything under it.
  A `file_rename` reads for their specifiers the TypeScript and JavaScript files `reads` selects, and every moved file whatever `reads` says.
  A TypeScript move names in `reads` each tree whose files may import a moved file (for a file of `packages/dispatch`: `packages/dispatch/**`, `docs/site/media/**`, `packages/pi-legion/scripts/**` and `scripts/e2e/**`), and the same paths in `writes`.
  `writes` is the move's whole write set: the map test refuses any change outside it.

- Paths are repository-relative, clean, and never leave the tree.
  A destination under its own source, overlapping sources and an unknown field are refused.

## Make a move

1. Write the map and commit it alone.

2. Make the moved files with the map: `legion-carry apply <id>`, then commit what it left (`git commit`, or `jj describe` and `jj new`).

3. Commit nothing else: the head must be exactly the map applied to its merge base.
   A generated file whose text names a moved path is rewritten by the map itself (list it in `non_go_targets`, and in `symbols` for a module-relative name);
   regenerating it by hand fails the map test when its output differs.

The move's own map test is `TestRegistryMoves` (`tools/moves/registry/registry_test.go`).
CI's text-checks job runs it with the rest of the tools module: it applies each map the head adds to the head's merge base with `origin/main` and requires the head to be exactly that tree, the map's own directory aside.
Run it yourself with `go -C tools test ./moves/registry -run TestRegistryMoves -count=1 -v` after `git fetch origin main`.
In jj, resolve any conflicts and run `jj new` before the test, so the move commit is the working copy's single parent.
For a manual CI run on `main`, the supplied base must be on the tested commit's first-parent history.
The registry test checks each commit on that line that changes the registry against its first parent.
A map `main` has merged is never edited: fix one with a new move.

## Take `main` forward in a move

An ordinary merge of `main` into the move leaves `main`'s new files under the old path and its new callers on the old import path.
Apply the map again to `main`'s new tree instead:

```bash
git fetch origin
legion-carry apply <id> origin/main     # jj: legion-carry apply <id> main@origin
git commit --no-edit                    # the merge of main into the move: parents the move, then main
```

Before applying the map onto a new target, the command checks that the current head is exactly the map applied to its merge base with that target, except for the map's own directory.

The map test then holds the new head to the map applied to its merge base with `main`, which is `main`'s commit.

## Before a move enters the queue: the priority pull requests

A move M and each `priority` pull request P it would break merge in this order: P first, then M.
`legion-carry` does not run this check, and no required check runs it; whoever enqueues M (the merger, in a Legion tree) does:

1. **Would P break?**
   List the open `priority` pull requests that are approved or in the merge queue:

   ```bash
   gh api graphql -f query='{repository(owner:"cybermonklabs",name:"legion"){pullRequests(labels:["priority"],states:OPEN,first:100){nodes{number headRefOid reviewDecision isInMergeQueue}}}}'
   ```

   Keep those whose `reviewDecision` is `APPROVED` or whose `isInMergeQueue` is true.
   For each, land M on `main` as the queue would, then merge P's head onto that:

   ```bash
   landed=$(git commit-tree "$(git merge-tree --write-tree origin/main <M head>)" -p origin/main -m move)
   git merge-tree --write-tree "$landed" <P head>
   ```

   P is broken when that merge conflicts, or when its tree fails `go build ./...` of the module and `go vet` of the packages P changes (for TypeScript, the package's typecheck).
   `.github/scripts/priority-conflicts.sh` sees only text conflicts, so it passes a P whose only overlap is a new caller of the moved package; this check catches it.

2. **P merges** at whatever head its own review approves.
   Nothing pushes to P for the move, and P never contains M.

3. **M takes `main`** with `legion-carry apply <id> origin/main`, committed as the merge of `main` into M (above).

4. **M's reviewer approves the refreshed head by its SHA**: the refresh rewrote files P added.

5. **Again**, steps 1 to 4, until no approved or queued priority pull request is broken by M.
   Then M enters the queue.

6. **The others carry** over M after it merges, with M's map read from `main` (below), a pull request labelled `priority` later included.

One race is left: a P approved after M's last check and after M's merge group passed `priority-conflicts.sh` is overtaken.
M lands first and P carries over M with a review of its carried head; P's merge-group run builds P on `main` with M and fails until it does, so nothing broken reaches `main`.

## Carry a branch across the moves

On the merge-forward wake, in a checkout with no changes of its own (a jj workspace with an empty `@` on the branch head):

```bash
legion-carry                  # target: origin/main under git, main@origin under jj
legion-carry <parent head>    # a stacked branch: onto its parent's carried head
legion-carry --base <sha>     # a stacked branch whose parent squash-merged: <sha> is the parent's last head this branch holds
```

`-C <dir>` runs it in another checkout, and `--no-commit` leaves a clean merge for you to commit.
With no map in B..U it makes an ordinary merge, so it serves every forward merge.

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | Clean: the merge is made with parents H then U (under jj, `@-` is the merge) | Push it as you push the branch. |
| 1 | Refused or failed before anything was written | Do what the `Next:` line says, and run it again. |
| 2 | Conflicts left for you, exactly the paths git's merge leaves conflicted | Resolve them: under git each path is staged with stage 2 your branch (moves applied) and stage 3 the target, and the markers show the target's side first; under jj `@` holds a jj conflict at each path, which `jj git push` refuses, whose target side is labelled `legion-carry: the target, <target>` and whose branch side is labelled `legion-carry: your branch with the moves applied` or with the merge's own description (jj picks per conflict which one it shows as the snapshot), and `jj resolve --tool :ours <path>` takes your branch's version and `--tool :theirs` the target's. |
| 3 | Failed after writing began | Run the commands the `Next:` line names to undo what was written. |

Each refusal prints `legion-carry: REFUSED [<kind>]: <subject>: <reason>`, then `Next: <command or edit>`: a dirty tree, a merge, rebase, cherry-pick or revert in progress (checked before any jj command in a colocated jj workspace), a criss-cross history with several merge bases, a `--base` the branch adds no commit past (`base-holds-branch`), maps whose order history does not give (`unordered-move-map`), and a branch that already holds a file where the move puts one (`occupied-destination`) among them.
A `--base` run also prints the base's commits the target does not hold, which it treats as already in the target.
Checkout discovery and Git-store command errors quote paths, arguments and command output with ASCII escapes, for example `caf\u00e9`.
The commands in `Next:` keep the original path characters so that you can paste them into your shell.

Under jj the carry makes its commits with `git commit-tree` and shows them to jj through refs under `refs/heads/legion-carry/`, which it removes again (as jj bookmarks, then `jj git export`) on every way out.
It never deletes such a ref with git and then imports: jj would abandon every commit only that ref reached.

## Open pull requests no Legion session holds

After M merges, the move's implementer lists the open pull requests whose diff touches the map's `reads` or `writes`.
`gh pr list --json files` returns at most the first 100 files of each pull request, so read every file of the larger ones page by page:

```bash
gh pr list --repo cybermonklabs/legion --state open --limit 1000 --json number,headRefName,author,changedFiles,files > open.json
jq -r '.[] | select(.changedFiles > 100) | .number' open.json |
  while read -r n; do gh api --paginate "repos/cybermonklabs/legion/pulls/$n/files" --jq '.[].filename' > "files-$n.txt"; done
```

Keep those whose branch is not a Legion tree's (`legion/<KEY>`), and post one comment on each:

> Structural move `<id>` merged into `main` in #<move pull request>: it moves `<sources>` to `<destinations>`.
> To merge `main` into this branch with your edits carried to the new paths, build `legion-carry` (`tools/moves/README.md`, "Build `legion-carry`") and run it in your checkout: `git fetch origin && legion-carry`.
> It commits the merge when it is clean, and leaves conflicts staged otherwise.

Nothing pushes onto that branch for its author.

## Delete a registry directory

A map stays while an open pull request's merge base predates its move.
Once none does, delete the whole `tools/moves/registry/<id>/` directory in a pull request of its own; the map test allows deleting a whole merged directory and refuses any other edit of one.
To check, with M the commit that added the map on `main`:

```bash
set -o pipefail
heads=$(gh pr list --repo cybermonklabs/legion --state open --limit 1000 --json headRefOid --jq '.[].headRefOid') ||
  { echo "UNKNOWN: gh could not list the open pull requests"; exit 1; }
n=$(printf '%s\n' "$heads" | grep -c . || true)
[ "$n" -gt 0 ] || { echo "UNKNOWN: gh listed no open pull request; check that it can read the repository"; exit 1; }
for head in $heads; do
  git fetch -q origin "$head" || { echo "UNKNOWN: cannot fetch $head"; exit 1; }
  git merge-base --is-ancestor <M> "$(git merge-base "$head" origin/main)" || echo "predates the move: $head"
done
echo "checked $n open pull requests"
```

The map may go when the last line reads `checked <N> open pull requests` and no `predates the move` line came before it; an `UNKNOWN` line means nothing was checked.

## Check the scanner against TypeScript

The specifier rewrite of a `file_rename` reads each file with a scanner of its own, not with TypeScript's parser, so a TypeScript move wave checks the scanner before its map merges.
`specifier-corpus` compares the two: for each file of a list, the relative specifiers the scanner finds, each with its byte range, its form and its text, must equal those a walk of TypeScript's `createSourceFile` tree finds.
The list holds every tracked TypeScript and JavaScript file of a commit, set (a), and each such file that an open pull request adds or changes under `packages/dispatch`, `packages/proof-editor`, `docs/site/media`, `packages/pi-legion/scripts` or `scripts/e2e`, read at that pull request's head, set (b).
It needs Bun on `PATH`, and TypeScript at the version `bun.lock` pins:

```bash
set -euo pipefail
run=$(mktemp -d)
mkdir "$run/ts"
bun add --cwd "$run/ts" typescript@<the version bun.lock pins>
gh pr list --repo cybermonklabs/legion --state open --limit 1000 --json number,headRefOid,baseRefOid \
  --jq '.[] | [.number, .headRefOid, .baseRefOid] | @tsv' > "$run/prs.tsv" ||
  { echo "UNKNOWN: gh could not list the open pull requests"; exit 1; }
[ "$(wc -l < "$run/prs.tsv")" -lt 1000 ] || { echo "UNKNOWN: gh listed 1,000 pull requests, so the list may not be whole"; exit 1; }
cut -f2,3 "$run/prs.tsv" | tr '\t' '\n' | sort -u | xargs -r -n 200 git fetch -q --no-tags origin
go -C tools run ./moves/cmd/specifier-corpus list -C "$PWD" --head "$(git rev-parse origin/main)" --pull-requests "$run/prs.tsv" > "$run/list.tsv"
go -C tools run ./moves/cmd/specifier-corpus -C "$PWD" --typescript "$run/ts/node_modules/typescript/lib/typescript.js" --out "$run/corpus" < "$run/list.tsv"
```

`list` exits 1, naming the pull request, where a head or a base commit is missing or the two have no single merge base, and writes no list.
The comparison prints `files (a): <n>`, `files (b): <n>` and `specifiers: <n>`, then a `differs:` line, with both lists, for each file whose lists differ, that the scanner refuses, or that TypeScript reads with a parse error.
A comparison that counts no file or no specifier prints an `UNKNOWN:` line, since it proves nothing.
It exits 0 only when it counts both and no file differs.
`specifier-corpus compare <scanner.jsonl> <typescript.jsonl>` compares the two lists a run wrote again; it counts only the files that have a line in either list, so its file counts can be lower than the run's.
For a file that TypeScript parses with no diagnostic, a difference between the two lists, or a refusal by the scanner, is a scanner defect: fix the scanner before the map merges, since a specifier the scanner misses keeps its old path.
A file whose `differs:` line names a TypeScript parse diagnostic holds invalid source, which no scanner change fixes: its author fixes it.
