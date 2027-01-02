# Structural moves and `legion-carry`

Each move ships a map, `tools/moves/registry/<id>/manifest.json`, and lands through the merge queue like any other pull request: no queue pause.
Every open pull request then crosses the move with one local command, `legion-carry`, in its owner's own git checkout or jj workspace.

## Build `legion-carry`

The worker image holds `legion-carry` at `/opt/legion/bin/legion-carry`, with buildozer and buildifier beside it, all on `PATH` and built from the root module at the commit of its build.
It also installs the Bazelisk launcher selected by the `bazelisk` row of `.github/ci-tools.yaml` as `bazel` on `PATH`; it follows the carried checkout's `.bazelversion`.

Before you apply or carry a map that uses `module_merge`, `patches` or `bazel_format`, check that the image holds all three operations, with the private Bazel output directory that `bazel_format` needs.
The presence of `legion-carry` alone does not prove that; any other map needs no check.
`legion version` prints `legion (devel) commit <sha>`, where `<sha>` is the image's source commit.
In a checkout of cybermonklabs/legion that is not shallow, run `git merge-base --is-ancestor d7cdc414e2d97284c06ee2546de4237e67c570fc <sha>`, which asks whether the image includes the commit of `main` that completed the three.
Exit 0 means that it does: use the image's tools.
Exit 1 means that it does not: build the tools yourself from `main`, as below.
Any other status means the check failed and says nothing about the image.
Exit 128 with `Not a valid commit name` means the checkout lacks one of the two commits: run `git fetch origin main <sha>` and check again.

The image's `~/.bazeliskrc` sets `BAZELISK_HOME=/opt/bazelisk`, a root-owned directory that holds only the image's pinned Bazel and is not writable by workers.
Another Bazel version cannot be downloaded there.
If the checkout's `.bazelversion` names another version, select a private writable cache with `export BAZELISK_HOME="$(mktemp -d "$TMPDIR/bazelisk.XXXXXXXX")"` before running the carry.
An environment setting of `BAZELISK_HOME` overrides the file; if the pod already sets a writable cache, keep it.

Build the tools yourself when the pod has no `legion-carry`, when that binary refuses a map as `unsupported-kind`, or when it refuses a map that `main` holds as `bad-move-map`, with a reason that says the map's kind is none of the kinds it knows, or that the map is not the manifest schema because of an unknown field.

For a developer checkout or an older image, build from cybermonklabs/legion's fetched `main`, not from the branch being carried, which may predate the tool or the required transform.
When you carry a branch of cybermonklabs/legion, build in a worktree of the fetched `origin/main`:

```bash
git fetch origin
src=$(mktemp -d) && git worktree add --detach "$src" origin/main
bin="$HOME/.local/bin/legion-carry"
GOTOOLCHAIN=local go -C "$src" build -o "$(dirname "$bin")/" ./tools/moves/cmd/legion-carry \
  github.com/bazelbuild/buildtools/buildozer github.com/bazelbuild/buildtools/buildifier
git worktree remove "$src"
```

The build writes `legion-carry`, `buildozer` and `buildifier` into the directory that holds `$bin`; the root `go.mod` pins the two buildtools commands with `tool` directives, beside other tools that a carry does not need.
The source-build route also needs native Bazel on `PATH`: use the Bazelisk launcher selected by the `bazelisk` row of `.github/ci-tools.yaml` as `bazel`.
Put the directory that holds `$bin`, buildozer and buildifier on `PATH` before carrying a map with `bazel_format: true`.

In a jj workspace of cybermonklabs/legion, set `src` to a temporary directory outside the workspace so jj does not snapshot build files into `@`.
After `jj git fetch --remote origin --branch main`, extract `main`'s `go.mod`, `go.sum` and `tools/` into `src` with `git --git-dir="$(jj git root)" archive origin/main go.mod go.sum tools | tar -x -C "$src"`.
Set `bin="$src/legion-carry"` and run the Go command above on that copy, without resetting `bin`.
Call the built binary by its path, `"$bin"`.
Remove the temporary directory when the merge attempt finishes or you stop.

It needs git 2.43 or later, and jj on `PATH` for a jj workspace.
A `go_decl_extract` carry also needs `go` on `PATH`: it reads the installed standard-library export data where it cannot tell which declaration a member or the key of a composite literal names.
A `module_merge` also needs `go` on `PATH`, with support for the folded modules' Go versions and the `go mod edit -tool` and `-ignore` flags.
A map with `bazel_format: true` also needs `bazel`, buildozer and buildifier on `PATH` ("Bazel files after a move", below).
A map with `biome_format: true` also needs `biome` on `PATH` ("TypeScript and JSON files after a move", below).
A carry or a move that reads TypeScript or JavaScript files needs Bun on `PATH`.

## The map

```json
{
  "id": "20261201120000-asks",
  "kind": "file_rename",
  "sources": ["packages/envoy/internal/dispatch/asks"],
  "destinations": ["packages/envoy/internal/dispatch/modules/asks"],
  "non_go_targets": [".dispatch/architecture/dispatch-model.md", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"],
  "symbols": {"internal/dispatch/asks": "internal/dispatch/modules/asks"},
  "reads": ["packages/envoy/**"],
  "writes": ["packages/envoy", ".dispatch/architecture/dispatch-model.md", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"]
}
```

- `id` is `<YYYYMMDDHHMMSS>-<slug>`: the UTC second you made the move, and a lower-case slug.
  The registry directory has the same name.
  Maps apply in the order of `main`'s first-parent history, never by ID; maps one merge brings at once (a stacked parent's carry merge) keep the order of that merge's second parent's history, and one commit that adds two maps is refused (`unordered-move-map`).

- `kind` is `file_rename`, `file_split`, `go_decl_extract` or `module_merge`; anything else is refused.

- `merge.sum`, beside a `module_merge`'s `manifest.json`, is needed only where the merge reads a module version that no checksum file names.
  CI applies the map without network, from the versions named in the `go.sum` of each folded module, the `go.work.sum` and the head's root `go.sum`.
  One `go.mod` can select a version that none of the separate ones selected, and CI then fails with `module lookup disabled by GOPROXY=off`.
  Name each such version on a `<module> <version>/go.mod h1:<hash>` line, as `go.sum` does; `go mod download -json <module>@<version>` prints the hash as `GoModSum`.

### Patches after a kind transform

To recover, resolve any other conflicted paths, and reconcile the choices and the clean hunks of the companion's conflict (and the real path's conflict, if it was not settled) into the real file.
In Git, stage the real file with `git add` (or its intended deletion with `git rm`), remove only the named companion with `git rm`, and commit with `git commit --no-edit`.
The `Next:` line gives the companion's own command, `git rm -q -- <companion>`; add each other path by name, so `git commit` still refuses while any conflicted path is left unstaged.
In jj, resolve the real file in `@`, delete only the named companion (the `Next:` line gives its `rm` command), describe the merge, and run `jj new`.
Where the carry names no companion, resolve the markers, stage each resolved file with `git add` and commit with `git commit --no-edit`, or in jj resolve the conflict in `@`, describe the merge, and run `jj new`.
Run the dependency, build and vet checks the move requires before committing or pushing.
The completed merge holds no companion.
The carry pushes nothing, and until each conflict, the companion's included, is resolved, `git commit` and `jj git push` refuse the merge.

### Bazel files after a move

`bazel_format: true` runs the transformed checkout's own `bazel run //:gazelle -- <dirs>`.
Use the Bazelisk launcher that the `bazelisk` row of `.github/ci-tools.yaml` pins, as `bazel` on `PATH`; it follows that checkout's `.bazelversion`.
Buildozer and buildifier must also be on `PATH`, built by the build step above at the buildtools version that the carry source's root `go.mod` selects.
A missing program is a `no-bazel-tool` refusal that names it.

Buildozer sets the names in `bazel_renames`.
That field maps an absolute label at a moved destination package to its new target name.
It requires `bazel_format: true` and is not accepted on a declaration extraction.
The carry's existing non-Go text rewrite follows each old label throughout `BUILD.bazel` and `.bzl` files, and each old name inside its package, including a kept `of = "old_test"` reference.
List every library, binary and test whose name follows a changed last path element.

For each moved package whose last path element changed, the carry then compares the kinds and names of its Go rules with those that Gazelle writes in a fresh file.
It refuses the map as `bad-move-map` where they differ, for example because a `bazel_renames` entry is missing or wrong, or because the package carries a Go rule that a fresh Gazelle run does not write; the two lists alone do not show which cause applies.

### Formatting left pending by a patch conflict

The clean base and each clean patched head receive `bazel_format` and `biome_format`.
If a patch conflicts on the carried head, the carry keeps the conflict stages and clean hunks, skips formatting on that head and reports `FORMATTING PENDING`, with the map ID.

Before committing that conflict recovery:

1. Resolve and stage the patch conflicts (`git add <paths>`; in jj, resolve them in `@`).
   Reconcile each companion into its real path and remove it, as "Patches after a kind transform", above, says.
   Keep the module/configuration inputs consistent with the transformed tree.
   Do not reapply the kind transform to this already-transformed tree.

2. Remove visibility only from the moved generated rules that hold no keep marker, using `buildozer 'remove visibility' //new/package:target`.
   Apply each pending name with `buildozer 'set name new_name' //new/package:old_name`.
   Repair references to that old label throughout BUILD and `.bzl` files and old names inside the package by the edits listed in the map, or standard buildozer commands such as `buildozer 'replace deps //new/package:old_name //new/package:new_name' //importer:target` and `buildozer 'set of new_test' //new/package:test_part`.
   Keep every other attribute and keep marker.
   Run `bazel run //:gazelle -- <moved-and-changed-Go-dirs>` and compare fresh-file names when the last path element changed.
   For a root-module map with no moved package, use `bazel run //:gazelle` over the whole tree.
   Run buildifier on the changed BUILD and `.bzl` files.

3. Require a clean whole-tree `bazel run //:gazelle -- -mode=diff`, then run the full native dependency, build and vet checks the move requires.
   Resolve any remaining reference to a name in `bazel_renames` before those checks.
   Stage the results and finish the git merge commit, or describe the resolved jj merge and run `jj new`.

4. If the map sets `biome_format`, run `biome format --write` on the TypeScript, JavaScript, JSON, JSONC and CSS files the map changed, then stage the results.

### Test bazel_format

The five `TestBazelFormat` tests and `TestRegistryComposedMap` use complete fixtures from the pinned public preparation commit `e1d913cca477f8dc94e99aa99fec09691b0d4e78` (#6877), not a copy of a few Gazelle directives.

Put the three native prerequisites on `PATH`, populate the Go module cache with `go mod download` at the root, and set `LEGION_TEST_BAZEL_GRAPH` to a git repository or URL holding that commit.
For example, prepare a shallow fixture source outside the checkout:

```bash
graph=$(mktemp -d)
git -C "$graph" init -q
git -C "$graph" fetch --depth=1 --no-tags https://github.com/cybermonklabs/legion e1d913cca477f8dc94e99aa99fec09691b0d4e78
export LEGION_TEST_BAZEL_GRAPH="$graph"
go -C tools test ./moves/... -run 'TestBazelFormat|TestRegistryComposedMap' -timeout 60m -p=1 -count=1 -v
```

Run this on the permitted native build route, never in an issue pod.
Without `bazel`, buildozer, buildifier or the fixture source, the native tests skip with the missing prerequisite and this setup path.
A verification run must supply all of them and have no FAIL or SKIP.

### TypeScript and JSON files after a move

`biome_format: true` runs `biome format --write` on every changed TypeScript, JavaScript, JSON, JSONC and CSS file of the transformed tree.
The checkout must include a `biome.json` configuration at its root.
Biome must be on `PATH`.
The worker image installs the pinned `@biomejs/biome` from the root `package.json` as `biome` on `PATH`.
A missing `biome` is a `no-biome-tool` refusal that names it.

The formatter checks out the transformed tree in a scratch directory and runs Biome on the changed files.
Only files whose extension Biome handles (`.ts`, `.tsx`, `.js`, `.jsx`, `.mjs`, `.cjs`, `.json`, `.jsonc`, `.css`) are passed.
Symlinks are skipped.
The formatted output is read back into the git tree.

The order is always the kind transform, then each patch, then `bazel_format` when the map sets it, then `biome_format` when the map sets it.
A map may set both `bazel_format` and `biome_format`.

For a `file_rename` that moves TypeScript or JSON files onto a different Biome scope (a directory whose `biome.json` overrides differ), include the Biome-formatted files in `writes`:

```json
{
  "id": "20261228120000-envoy-biome",
  "kind": "file_rename",
  "sources": ["packages/claude-envoy"],
  "destinations": ["plugins/claude-code-envoy"],
  "biome_format": true,
  "reads": ["packages/claude-envoy/**"],
  "writes": ["packages/claude-envoy/**", "plugins/claude-code-envoy/**", "biome.json"]
}
```

If a patch conflicts on the carried head, the carry skips formatting on that head and reports `FORMATTING PENDING`, the same as for `bazel_format`.
Once the conflict is resolved, run `biome format --write` on the files the map changed, then commit.

The Bazel target supplies `biome` from the pinned `@biomejs/biome` binary through `//bazel/bun:biome`, so a map that sets `biome_format` runs in both Bazel and native Go.

### Native clock proof

The native clock proof carries a whole tree of this repository with `bazel_format` and compiles the result in main's graph.
[The sealed Bazel of CI's map proofs](sealed-bazel.md#native-clock-proof) says how it works, which edits its compatibility patch may hold and how to pin its tree again.

## Make a move

1. Write the map, with a split's splitter and the joiner it names beside it, and commit them alone.

2. Make the moved files with the map: `legion-carry apply <id>`, then commit what it left (`git commit`, or `jj describe` and `jj new`).

3. Commit nothing else: the head must be exactly the map applied to its merge base.
   A generated file whose text names a moved path is rewritten by the map itself (list it in `non_go_targets`, and a name relative to a directory such as `packages/envoy` in `symbols`);
   `"symbols_scope": "module"` keeps a `symbols` key out of the text of another Go module, but `packages/daemon`, `packages/envoy` and `tools` share the root module, so it does not keep them apart: where a target names the same relative path of another of these trees, leave the name out of `symbols` and change its text with `patches`;
   regenerating it by hand fails the map test when its output differs.

The move's own map test is `TestRegistryMoves` (`tools/moves/registry/registry_test.go`).
CI runs it as `//tools/moves/registry:registry_format_test` for every map that sets `bazel_format`, `//tools/moves/registry:registry_fold_test` for every other `module_merge` map, and `//tools/moves/registry:registry_test_shard_1` for all remaining maps and to check that no map `main` has merged was edited.

Run it yourself with `go -C tools test ./moves/registry -run TestRegistryMoves -count=1 -v` after `git fetch origin main`.
In jj, resolve any conflicts and run `jj new` before the test, so the move commit is the working copy's single parent.

## Carry a branch across the moves

On the merge-forward wake, use a checkout with no changes of its own.
In a jj workspace, start with an empty `@` on the branch head.

For a Legion merge-forward, use the pull request's current base, not necessarily `main`.
Read its branch name with `gh pr view <n> -R <owner>/<repo> --json baseRefName -q .baseRefName`.
Set `ref` to that name, and fetch it with `jj git fetch --remote origin --branch "exact:$ref"`.
Use the Git store from `jj git root` to find the merge base of the issue bookmark and `origin/$ref`.
From that commit to each tip, list added `tools/moves/registry/*/manifest.json` paths with `git diff --no-renames --name-only --diff-filter=A`.
For the jj commands below, set `target=$(jq -nr --arg ref "$ref" '"remote_bookmarks(exact:" + ($ref | @json) + ", exact:\"origin\")"')` to select only the branch at origin.

When a case below needs the tool, select the binary on `PATH`:

```bash
bin=$(command -v legion-carry) || bin=
```

If `bin` is empty, [build it from cybermonklabs/legion's `main`](#build-legion-carry) before you run the command.
In a worker pod, build it too when a map to apply or carry uses `module_merge`, `patches` or `bazel_format` and the image check in that section exits 1.
If the selected binary refuses a map as `unsupported-kind`, refuses a map that `main` holds as `bad-move-map` with a reason that says the map's kind is none of the kinds it knows or that the map is not the manifest schema because of an unknown field, or refuses a map that `main` holds as `malformed-split` with a reason that says the starts name the entries in a list that holds one path twice in a row, build it the same way and run the same command again with the new `"$bin"`.
Build at most once for one carry.
For any other refusal, failure or conflict, follow the handling below, and do not build.

- If neither tip adds a map, make a plain merge: one new commit of the issue bookmark and `"$target"` (`jj new "legion/<KEY>" "$target" -m "<message>"`), left as `@`.

- If the branch adds one map the target lacks, run `"$bin" apply <id> "$target"` in jj.
  Use the map's directory name as `<id>`.

- If the branch adds more than one map the target lacks, stop.
  The move procedure takes one map.

- If no map is unique to the branch and the target added maps, carry the branch across them.
  Count a map that both sides added as a target map, including when a stacked branch already contains the move.
  In a Legion merge-forward in jj, run `"$bin" --no-commit "$target"` so the shared procedure can describe and finish the merge at `@`.

```bash
"$bin"                       # target: origin's main branch
"$bin" <parent head>         # a stacked branch: onto its parent's carried head
"$bin" --base <sha>          # a stacked branch whose parent squash-merged: <sha> is the parent's last head this branch holds
```

`-C <dir>` runs it in another checkout.
Use `--no-commit` to leave a clean merge for you to commit: staged under git, or as `@` in jj.

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | Clean: the merge is made with parents H then U (under jj, the merge is `@-` by default) | If you used `--no-commit`, finish the merge; then push it as you push the branch. |
| 1 | Refused or failed before anything was written | Do what the `Next:` line says, and run it again. |
| 2 | Conflicts left for you: exactly the paths git's merge leaves conflicted, and a companion beside each unresolved patch conflict | Resolve them: under git each path is staged with stage 2 your branch (moves applied) and stage 3 the target, and the markers show the target's side first; under jj `@` is the merge and holds a jj conflict at each path, which `jj git push` refuses, whose target side is labelled `legion-carry: the target, <target>` and whose branch side is labelled `legion-carry: your branch with the moves applied` or with the merge's own description (jj picks per conflict which one it shows as the snapshot), and `jj resolve --tool :ours <path>` takes your branch's version and `--tool :theirs` the target's; at a repaired patch path, stage 3 and the target side hold the target with the patch's change, and at a companion they hold the patch postimage, so reconcile a companion into its real path and remove it ("Patches after a kind transform", above). |
| 3 | Failed after writing began | Run the commands the `Next:` line names to undo what was written. |

`legion-carry: left out, since your branch changed no file that they write ...: <ids>` names file splits that the carry did not apply: the merge takes the target's files there.
A split that shares a path with a map the carry applies is applied too.

A file split merged whole that conflicts (`legion-carry: MERGED WHOLE [conflict]: map <id>: <shared path>: ...`) leaves one conflicted file at the shared file's path, as the merge before the move does, and none of the map's entry files.
Resolve that file whole, and under git `git add` it.
Where both sides added a declaration that the map's table names, put the declarations in the order of the table: the split can refuse another order.
The last `Next:` line then gives one command that finishes the merge and, for each map merged whole, runs `legion-carry apply <id>` and commits what it writes, so the resolved file is split into the move's layout: `git -C <root> commit --no-edit && legion-carry -C <root> apply <id> && git -C <root> commit --allow-empty -m 'legion-carry apply <id>'`, or in jj `jj -R <root> new && legion-carry -C <root> apply <id> && jj -R <root> describe -m 'legion-carry apply <id>' && jj -R <root> new`.
Under git that commit may be empty: a resolution that keeps no entry leaves `apply` nothing to write.
In a Legion merge-forward, run it with `"$bin"` in place of `legion-carry`.
If an `apply` in that command refuses, do what its `Next:` line says, ending in the same `apply` command, then run the rest of the command after that `apply`.
Push nothing before it has run: the merge alone holds the shared file whole, as before the move.

For a map with `patches`, this recovery uses `legion-carry apply --kind-only <id>` instead.
`--kind-only` runs only the map's kind transform, with no patches and no `bazel_format`; normal `apply` is unchanged.
The resolved whole file already holds the patch choices you kept, and applying the patch again can conflict at an entry path the new boundary no longer puts that hunk in.
If that map also sets `bazel_format`, the `Next:` line finishes the merge but leaves its split and commit as separate commands.
Run the split command, finish the standard buildozer, native Gazelle and buildifier steps and native dependency/build checks in "Formatting left pending by a patch conflict", then run the commit command.
Repeat the printed steps in map order, and push nothing until every map is in its moved layout and those checks pass.

`legion-carry: NOT MERGED WHOLE: map <id>: <reason>` names why the carry kept the merge part by part.
Where the target's own parts join and the merged parts do not, the carry refuses (`parts-apart`) and writes nothing.
For any other reason the carry may not have checked the merged parts: compare the `//go:build` line of each part with the one of the shared file before you push.
`legion-carry: PARTS APART: map <id>: <reason>` says why the merged parts did not join where the carry then merged the file whole, and asks nothing of you.
The map `20261228230000-root-module` rewrites the import lines of a Go file, not its strings and comments.
After you carry a branch across it, run `bash scripts/old-import-paths.sh <base>`, with the branch's base for `<base>`.
It names each line that the branch adds with an import path from before the root module; with `--fix` before `<base>` it writes the new path.
An old name in `-ldflags -X` fails no build, so no other check finds it.

For a Legion merge-forward, treat exit `2` as a conflict only if a line of output starts with `legion-carry: CONFLICT:`.
Otherwise, handle it as a failure and read the last `Next:` line.

In a Legion merge-forward, finish an existing merge if the last `Next:` line says the merge is made or is `@`.
Run the commands that line gives, then return to the shared procedure to describe the merge and resolve any conflicts.
If the line instead gives a recovery command, run it and retry once.
An `abandon` command from this recovery applies only to commits created by this merge attempt.
If no `Next:` line gives a command or the retry fails, report the output to the architect and stop.
Do not use a plain merge in place of a failed move.
