# Structural moves and `legion-carry`

A structural move renames files, splits a file into one file per entry, extracts declarations into a new Go package, or folds Go modules into a root module.
A rename, a split or an extraction changes no behaviour.
A module fold combines the folded modules' build lists and selects one version of each dependency, so code that built against a lower version of a dependency builds against the higher one.
Each move ships a map, `tools/moves/registry/<id>/manifest.json`, and lands through the merge queue like any other pull request: no queue pause.
Every open pull request then crosses the move with one local command, `legion-carry`, in its owner's own git checkout or jj workspace.

The carry applies every map the target added since the branch's merge base B to B and to the branch head H, and merges the target U with T(H) over T(B) with `git merge-tree`.
The branch's own edits, new files under a moved directory and new callers of a moved package included, end up at the new paths.
A branch edit that overlaps a hunk of a map's patch stays a conflict for you to resolve ("Patches after a kind transform", below).

This build handles `file_rename`, `file_split`, `go_decl_extract` and `module_merge`.
A build that parses a kind but has no transform for it refuses that kind's maps as `unsupported-kind`.
A build older than a map's kind or one of its fields refuses that map as `bad-move-map`, with a reason that says the kind is none of the kinds the build knows, or that the map is not the manifest schema because of an unknown field ("Build `legion-carry`", below).
A map of any supported kind may also apply full-index diffs with `patches` and `patches_base`.
A map may also set `bazel_format: true` to run native Gazelle after its kind and patches, with buildozer and buildifier ("Bazel files after a move", below).
A map may also set `biome_format: true` to run Biome on changed TypeScript, JavaScript, JSON, JSONC and CSS files after its kind, patches and `bazel_format` ("TypeScript and JSON files after a move", below).

## Build `legion-carry`

The worker image holds `legion-carry` at `/opt/legion/bin/legion-carry`, with buildozer and buildifier beside it, all on `PATH` and built from the `tools/` module at the commit of its build.
It also installs the Bazelisk launcher selected by the `bazelisk` row of `.github/ci-tools.yaml` as `bazel` on `PATH`; it follows the carried checkout's `.bazelversion`.
The image's `~/.bazeliskrc` sets `BAZELISK_HOME=/opt/bazelisk`, a root-owned directory that holds only the Bazel the image's own `.bazelversion` pins.
A Bazel at another version, which a carried checkout's `.bazelversion` can name, is not there and cannot be downloaded there: set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
Workers use these binaries from their pinned image when that image's source commit includes the required operation.
The presence of `legion-carry` alone does not prove that.
`legion version` prints `legion (devel) commit <sha>`, where `<sha>` is the image's source commit, the one it was built from.
Build the tools yourself when the pod has no `legion-carry`, when that binary refuses a map as `unsupported-kind`, or when it refuses a map that `main` holds as `bad-move-map`, with a reason that says the map's kind is none of the kinds it knows, or that the map is not the manifest schema because of an unknown field.
Build them too when that binary refuses a map that `main` holds as `malformed-split`, with a reason that says the starts name the entries in a list that holds one path twice in a row: a build that reads one start for each entry, not one for each run of an entry, refuses a joiner whose entries hold several runs.
Also build them when a map needs `bazel_format` and the image lacks matching buildozer or buildifier.
Also build them when a map needs `biome_format` and the image lacks `biome` on `PATH`.

For a developer checkout or an older image, build from cybermonklabs/legion's fetched `main`, not from the branch being carried, which may predate the tool or the required transform.
When you carry a branch of cybermonklabs/legion, build in a worktree of the fetched `origin/main`:

```bash
git fetch origin
src=$(mktemp -d) && git worktree add --detach "$src" origin/main
GOWORK=off GOTOOLCHAIN=local go -C "$src/tools" mod download
bin="$HOME/.local/bin/legion-carry"
GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go -C "$src/tools" build -o "$(dirname "$bin")/" ./moves/cmd/legion-carry tool
git worktree remove "$src"
```

When you carry a branch of another repository, that repository holds only its move maps under `tools/moves`.
Build in a clone of cybermonklabs/legion of its own, outside the carried checkout, then run that binary in the carried checkout:

```bash
src=$(mktemp -d) && git clone --quiet --depth 1 --filter=blob:none --sparse https://github.com/cybermonklabs/legion.git "$src"
git -C "$src" sparse-checkout set --no-cone /tools/ /packages/envoy/go.mod
GOWORK=off GOTOOLCHAIN=local go -C "$src/tools" mod download
bin="$HOME/.local/bin/legion-carry"
GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go -C "$src/tools" build -o "$(dirname "$bin")/" ./moves/cmd/legion-carry tool
rm -rf -- "$src"
```

`GOWORK=off` excludes the root workspace from the build.
Without it, `go mod download` fetches the modules of every workspace member.
`tools/go.mod` replaces Envoy with `../packages/envoy`.
Go needs `packages/envoy/go.mod` to load that module graph.
The sparse checkout and archive include that file beside `tools/`.
Building `legion-carry` needs no Envoy package source.

`go mod download` checks external modules against `tools/go.sum`.
The `GOPROXY=off` build then uses the module cache, so a dependency update cannot change a reviewed move.
Go neither downloads the local Envoy replacement nor records it in `tools/go.sum`.
The build writes `legion-carry`, `buildozer` and `buildifier` into the directory that holds `$bin`; `tools/go.mod` pins the two buildtools commands with `tool` directives.
The Go build makes no Gazelle binary.
The source-build route also needs native Bazel on `PATH`: use the Bazelisk launcher selected by the `bazelisk` row of `.github/ci-tools.yaml` as `bazel`.
Put the directory that holds `$bin`, buildozer and buildifier on `PATH` before carrying a map with `bazel_format: true`.
`bazel_format` uses the transformed checkout's own native Gazelle target and configuration.

In a jj workspace of cybermonklabs/legion, set `src` to a temporary directory outside the workspace so jj does not snapshot build files into `@`.
After `jj git fetch --remote origin --branch main`, extract `main`'s `tools/` and `packages/envoy/go.mod` into `src` with `git --git-dir="$(jj git root)" archive origin/main tools packages/envoy/go.mod | tar -x -C "$src"`.
Set `bin="$src/legion-carry"` and run the two Go commands above on that copy, without resetting `bin`.
Call the built binary by its path, `"$bin"`.
Remove the temporary directory when the merge attempt finishes or you stop.

It needs git 2.43 or later, and jj on `PATH` for a jj workspace.
A `go_decl_extract` carry also needs `go` on `PATH`: it reads the installed standard-library export data to resolve a possible `unresolved-member` refusal.
A `module_merge` also needs `go` on `PATH`, with support for the folded modules' Go versions and the `go mod edit -tool` and `-ignore` flags.
A map with `bazel_format: true` also needs `bazel`, buildozer and buildifier on `PATH` ("Bazel files after a move", below).
A map with `biome_format: true` also needs `biome` on `PATH` ("TypeScript and JSON files after a move", below).
A carry or a move that reads TypeScript or JavaScript files needs Bun on `PATH`.
Its first run installs TypeScript from the `bun.lock` embedded in the binary into `legion-carry/` under your user cache directory, with `bun install --frozen-lockfile`, which checks it against the hash the lock records and reads npm's registry once.
It computes the merge without your global and system git configuration and attributes, so no merge driver, rename setting or conflict style of yours changes it, and it keeps only the `GIT_SSH*`, `GIT_ASKPASS`, `GIT_TERMINAL_PROMPT`, `GIT_TRACE*` and identity variables of your environment for that.
In a Git checkout, the carry writes and commits with your Git configuration, including signing, hooks and filters.
In a jj workspace, it uses the name and email from jj for the merge commit.
It does not run Git commit hooks or use jj's signing configuration.
In a partial clone a blob the merge needs is fetched with the repository's own configuration alone: for a private repository, set its credential helper in the repository (`git config credential.helper <helper>`).

The Bazel tests for the carry command, carry, check, transform and the TypeScript bridge use a read-only installation from the bridge's `bun.lock`.
Only the bridge's reinstall test runs `bun install`, from declared download inputs.
Routine split and join fixtures run as Bazel-built executables.
Tests that compile or vet a moved Go tree or run a splitter from registry source use a private cache seeded by Bazel.
The public `patch_jj_test` reserves four CPUs in Bazel's scheduler for its parallel executable and native checks.

## The map

```json
{
  "id": "20261201120000-asks",
  "kind": "file_rename",
  "sources": ["packages/envoy/internal/dispatch/asks"],
  "destinations": ["packages/envoy/internal/dispatch/modules/asks"],
  "non_go_targets": [".dispatch/architecture/dispatch-model.md", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"],
  "symbols": {"internal/dispatch/asks": "internal/dispatch/modules/asks"},
  "symbols_scope": "module",
  "reads": ["packages/envoy/**"],
  "writes": ["packages/envoy", ".dispatch/architecture/dispatch-model.md", ".github/workflows/docs-pages.yaml", "packages/dispatch/e2e/acceptance/root-deletes.txt"]
}
```

- `id` is `<YYYYMMDDHHMMSS>-<slug>`: the UTC second you made the move, and a lower-case slug.
  The registry directory has the same name.
  Maps apply in the order of `main`'s first-parent history, never by ID; maps one merge brings at once (a stacked parent's carry merge) keep the order of that merge's second parent's history, and one commit that adds two maps is refused (`unordered-move-map`).

- `kind` is `file_rename`, `file_split`, `go_decl_extract` or `module_merge`; anything else is refused.

- A `file_rename` pairs each source (a file, or a directory and everything under it) with the destination at the same index.
  It moves every tracked path under the source, rewrites Go imports of the moved package and of the packages below it (the import path comes from the nearest `go.mod`), and, where the directory's last element changes, renames the package clause and names the import in each importer, so qualified references still compile.
  It rewrites each relative TypeScript and JavaScript specifier (one that starts with `./` or `../`, or is `.` or `..`) that names a moved file, in the moved files and in the files `reads` selects: `import` and `export … from`, `import()` and `typeof import()`, `require()` and `import x = require()`, `new URL(…, import.meta.url)`, and `mock.module()`.
  It reads each file with TypeScript's parser (`createSourceFile`, at the version `tools/moves/internal/tsbridge/bun.lock` pins), every file in one Bun process.
  It resolves a module specifier to the union of what `ts.resolveModuleName`, with the importer's own `tsconfig.json` read with its `extends`, and `Bun.resolveSync` choose for it, with its `?…` or `#…` suffix cut first; it resolves a `new URL(…, import.meta.url)` by WHATWG URL resolution, to the file or directory the URL names where the tree holds it.
  It writes the path from the file's new directory to the target's new path in the specifier's own form: its quote, its ending or none, `.js` for a `.ts` file, a directory without `/index`, and a `?…` or `#…` suffix.
  Where that form cannot name the target, it writes the nearest form that does (`./lib/entry` for `./lib/widget` when `lib/widget/index.ts` becomes `lib/entry.ts`).
  A bare specifier, a specifier built at run time (a template with a substitution, or an argument that is no literal), and CSS and HTML are left as they are.
  It refuses `ambiguous-specifier` where a specifier's targets would move apart or the moved tree would make it name another file, `moved-under-source` for a tree on which a moved path lands at or under a source, which a second application would move again, and `no-bun` when no `bun` is on `PATH`.
  It refuses `unscanned-module` for a file TypeScript reports a syntax error in, a file nested too deep for TypeScript's parser, which runs out of stack on it, a specifier whose literal holds a byte that is not valid UTF-8 (the refusal names its line), a file that starts with a UTF-16 byte-order mark (the refusal names the mark), and a TS or JS file whose path is not valid UTF-8, since TypeScript's and Bun's resolvers take a path as text; a file that holds such a byte only outside its literals is carried.
  It refuses `occupied-destination` where it would put a file on other content the tree already holds, at one of two moments: before the specifier pass, in one refusal that lists every such path, a moved path that a directory needs or that lies under a file, and a path on which files the pass does not read land with another mode or other bytes once the move rewrote them (their Go imports or `non_go_targets` text), since the pass changes none of their bytes, so the clash is certain whatever the pass gives (and where they are `.json` files, the one kind whose content the pass's skeleton holds, the pass would resolve through the file already there); and after the pass, a path on which a file the pass reads lands with another mode or other bytes, on the bytes the rewrite gives it (its specifiers or `non_go_targets` text).
  Files that land on one path with the same mode and the same bytes are the move already made.
  `legion-carry specifiers` prints what it reads and resolves ("See what the specifier pass reads", below).

- `non_go_targets` selects the other files whose text it rewrites: each old import path, and for `file_rename` each source path and each key of `symbols`, matched at path boundaries (`internal/dispatch/asks` inside `internal/dispatch/askstats` is left alone).
  It never changes the text inside a relative specifier of a TypeScript or JavaScript file: only the specifier rewrite does.

- `symbols` is for a `file_rename`'s references written relative to a module, such as the package paths of a YAML file keyed by module directory.
  Without `symbols_scope`, a key is rewritten at every match at a path boundary in every target, whichever module the text is about.
  With `"symbols_scope": "module"`, a key is rewritten only in text relative to the sources' module: the directory of the nearest `go.mod` at or above the sources.
  Source paths and import paths are rewritten everywhere as before; only the `symbols` keys are scoped.
  A `.yaml` or `.yml` target is module-keyed when one of its top-level keys names a module directory, the root module's being `.`; a top-level key is the text before the first `:` of a line that starts with no space, tab, `#` or line end, trimmed of spaces and of one pair of matching quotes.
  In a module-keyed file a key is rewritten only in the section of the sources' module, from its top-level key to the next top-level line; every other top-level section, whether its key names a module or not, and the lines above the first top-level key are left alone.
  A `#` comment line at column 0 ends no section: it stays in the section above it.
  In such a file, a scoped map that moves `packages/envoy/internal/redact` to `packages/envoy/redact`, with `"symbols": {"internal/redact": "redact"}`, rewrites only the last line, the envoy section's, to `- redact`, and leaves the daemon section's line as it is:

  ```yaml
  packages/daemon:
    lane:
      1:
        - internal/redact
  packages/envoy:
    lane:
      1:
        - internal/redact
  ```

- With `"symbols_scope": "module"`, in every target, and in a module-keyed file only inside the sources' section, the module that owns a match decides whether the key is rewritten.
  The path before the key is the run of ASCII letters, digits, `_`, `-`, `.` and `/` right before it; where that run is empty or does not end with `/`, no module owns the match, and otherwise its last `/` is dropped.
  Of the module directories and module paths (the path each `go.mod` names) that the path before the key passes through as whole segments, the longest owns the match, the sources' own module included; at equal lengths, whichever comes first in the tree's order owns it.
  The root's `.` never counts as a directory, but the root's module path counts.
  The key is left alone where another module owns the match, and rewritten where the sources' module owns it or no module does.
  So in this repository, a scoped envoy map leaves `internal/redact` alone in `'packages/daemon/internal/redact/**'`, in `packages/daemon/cmd/internal/redact` and in `github.com/sjawhar/legion/daemon/internal/redact`, and rewrites it in `packages/envoy/cmd/tools/internal/redact`: of the module texts that path passes through, `packages/envoy` and `tools`, `packages/envoy` is the longer.
  In a tree whose only `go.mod` files are a root one that names `github.com/org/repo` and `packages/daemon/go.mod` that names `github.com/org/repo/daemon`, a root-module map rewrites the key in `https://github.com/org/repo/blob/main/packages/daemon/internal/redact`, since `github.com/org/repo` is longer than `packages/daemon`; with a root module path shorter than `packages/daemon` there, the daemon owns that match and the key is left alone.
  A scoped map is refused (`symbols-scope`) where a source sits in no module, where its sources sit in two or more modules, and where a source is a module's root or its `go.mod`, since the map would move that `go.mod`.
  A `symbols_scope` other than `module`, or one on a map with no `symbols`, is refused.
  A build older than the field refuses a map that has it as an unknown field: use a build that has it ("Build `legion-carry`", above).

- `reads`, `writes` and `non_go_targets` use [Git's pathspec dialect](https://git-scm.com/docs/gitglossary#def_pathspec).
  A pattern containing `*`, `?` or `[` is a `:(glob)` pathspec; every other pattern is a `:(literal)` pathspec.
  A literal path selects itself and everything under it, including a literal directory's descendants.
  In a glob, `**` matches any number of path segments.
  An empty list selects nothing.
  A `file_rename` reads for their specifiers the TypeScript and JavaScript files `reads` selects, and every moved file whatever `reads` says.
  A TypeScript move names in `reads` each tree whose files may import a moved file (for a file of `packages/dispatch`: `packages/dispatch/**`, `docs/site/media/**`, `packages/pi-legion/scripts/**` and `scripts/e2e/**`), and the same paths in `writes`.
  `writes` is the move's whole write set: the map test refuses any change outside it.

- Paths are repository-relative, clean, and never leave the tree.
  A `file_rename` refuses a destination under its own source or overlapping sources; an unknown field is refused for every kind.
  Keys are case-sensitive: a known field spelled in another case, such as `Kind`, is an unknown field.

### A file split

```json
{
  "id": "20261201160000-dispatch-readme",
  "kind": "file_split",
  "sources": ["packages/envoy/cmd/dispatch/README.md"],
  "destinations": ["packages/envoy/cmd/dispatch/readme"],
  "splitter": ["go", "run", "split.go", "packages/envoy/cmd/dispatch/README.md", "packages/envoy/cmd/dispatch/readme", "^## "],
  "joiner": ["go", "run", "join.go", "^@entry (.+)$", "packages/envoy/cmd/dispatch/README.md"],
  "reads": ["packages/envoy/cmd/dispatch/README.md"],
  "writes": ["packages/envoy/cmd/dispatch/README.md", "packages/envoy/cmd/dispatch/readme"]
}
```

A `file_split` splits one shared file into one file per entry and a skeleton that the shared file keeps.

- `sources` names the shared file, and only it.

- `destinations` names where the entries go, which hold the entries alone: a tree whose destinations already hold a file the split does not write is refused.
  A destination is a directory, which selects every file under it, or a glob beside the shared file, `<the shared file's directory>/<pattern>`, which selects each file of that one directory whose name the pattern matches as git's `:(glob)` pathspec reads `*`, `?` and `[...]`, the shared file excepted.
  A glob destination puts the entries among the directory's other files: `pkg/model/*_model.go` for `pkg/model/model.go`.
  A glob in another directory than the shared file's, a glob character outside the pattern's last segment, `**`, a pattern that selects the shared file itself as git's glob pathspec reads it, and a glob character in `sources` are refused (`bad-move-map`).
  Git reads a pattern whose `[` no `]` closes, such as `docs/entry-[`, as the literal path of that name.

- `splitter` is the command that splits the file.
  It runs from a copy of the map's registry directory as `main` holds it, never as the branch holds it, so the registry directory holds the splitter's source beside `manifest.json`.
  It runs with `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOWORK=off` and `-trimpath` added to `GOFLAGS`, so a Go splitter builds from what the machine already has and downloads nothing.

- `joiner`, which a map may leave out, is the command that joins a split back into the shared file.
  It runs as `splitter` runs, from the same copy of the registry directory and with the same environment.

- `writes` names the shared file and the destinations, not each entry: an entry a branch adds is then in `writes` too.

- `settle` may list the rules below.

The splitter reads the shared file on standard input.
It writes, each followed by a NUL byte, a path and a content for each entry, and last the skeleton at the shared file's path.
It is deterministic, and the skeleton split again gives the skeleton alone.
`tools/moves/internal/splittest/testdata/split.go` is one: it splits a file at the lines a regular expression matches, each with the `#` comment lines right above it.

The carry runs the splitter on the merge base's copy and on the branch's copy of the shared file.
It refuses a splitter that fails (`splitter-failed`, with every line from standard error) or gives invalid output (`malformed-split`).
It also refuses a non-regular shared file (`malformed-split`) or an entry outside `writes` (`split-outside-writes`).
When the splitter writes entries, the carry refuses an occupied destination (`occupied-destination`).
Each destination must be free or contain the exact entry the splitter writes.
Each refusal lists every offending line or path at once.
A map that is not a file split the carry can run (more than one shared file, no splitter, an empty joiner, an unknown settle rule, a glob destination that is no pattern beside the shared file) is refused as `bad-move-map`, and a splitter or a joiner that cannot start at all stops the carry with a `FAILED` line naming its command.

The joiner reads a split on standard input as the splitter writes it: a path and a content for each entry, and last the skeleton at the shared file's path, each followed by a NUL byte.
It writes, each followed by a NUL byte, the shared file, then, for each entry in the order it read the entries, a path and a start line for each run of the entry.
A run is a stretch of the entry's content that stands in one place of the shared file: an entry of one run names its path once, and an entry of several runs names it once for each run, in ascending order of their start lines.
A start line is the line of the shared file, counted from 1 and written in decimal, at which the run starts.
For an empty entry at the end of the file, a joiner would write a start after the last line, at no line of the file, and the carry refuses that start as output of another form, so the join fails.
The carry then refuses the split of the merge base's or the branch's copy as `malformed-split` (below), and where only the target's join names such a start, the target does not join, so the carry merges that map entry by entry (below).
The joiner is deterministic, and the skeleton it reads keeps the real syntax of its file: a Python skeleton, for one, keeps its `import` lines.
`tools/moves/internal/splittest/testdata/join.go` is one: it puts each entry back at the skeleton line that names it.

Where the map names a joiner, the carry joins each split of the merge base's copy and of the branch's, a split of a file with no entry included.
A split that writes the skeleton alone beside files the destinations select finds a tree that is split already: the carry leaves that tree as it is and does not join it.
It refuses the split as `malformed-split` unless the join gives back the copy's bytes and names the split's entries in their order; a joiner that exits non-zero, or writes output of another form, fails the join.
The map test and `legion-carry apply` check each split they make the same way.
Before it splits, `apply` joins a tree that holds the map's entry files: the skeleton and every file the destinations select, in path order.
A tree that holds the whole shared file and no entry file, as a resolved whole-file conflict leaves it (below), splits as it is.

Where the target or the branch moves an entry boundary inside lines that both change, a merge of the entries one by one moves lines between entry files, or between an entry and the skeleton, and adds a conflict that the merge before the move does not have.
So after the merge, and before the settle rules, the carry merges the shared file of such a map whole:

1. The target's whole file is the join of its skeleton and every file the map's destinations select, in path order.
   The merge base's and the branch's are the copies their splits read.

2. The target's and the branch's whole files are each aligned to the merge base's by the hunks of `git diff --histogram -U0`.
   An anchor is an entry start of the merge base that both keep: its line is unchanged on both sides, and each side's joiner names a start of the same path at that line.
   The start and the end of the file are anchors too, and two entries that start at one line with different paths are two starts.

3. The map merges whole when, between two adjacent anchors, the target or the branch has an entry start that is not one of the merge base's, or lacks one of the merge base's, and both change lines there.
   When no entry start of the merge base is an anchor, that holds for the whole file.

4. Splitting the target's whole file must give back the target's paths under the map, with the same bytes and modes, an executable bit and a symbolic link included.
   Otherwise a layout change of `main`'s, such as a renamed entry file or an entry made executable, would be undone by the split of the merge, with no conflict to show it.

5. The three whole files merge as one file in one `git merge-tree`, the merge base's as the base and the target's first, as the carry's own merge takes them.
   A clean result is split with the splitter, and its entries and its skeleton take the place of the map's paths: a file the destinations select that the split does not write leaves the tree.
   A conflicted result goes to the shared file's path as one conflicted file, whose stages are the three whole files, and every file the destinations select leaves the tree, so the file stands as it did before the move.

The carry prints `legion-carry: MERGED WHOLE [clean]: map <id>: <shared path>: base lines <lo>-<hi>`, or `[conflict]`, for each map it merges whole, where `<lo>-<hi>` is the first run of the merge base's lines between two anchors that decided it, or `before base line 1` where that run holds only lines added at the top of the file.
For a conflict, the last `Next:` line gives the command that finishes the merge once you have resolved it and then splits the shared file ("Carry a branch across the moves", below).
A map that merges its entries one by one for a reason prints `legion-carry: NOT MERGED WHOLE: map <id>: <reason>`: it names no joiner, a later map of the moves writes its shared file or its destinations, a side holds no copy of the shared file that its split read whole, the target does not join or does not split back to itself, a patch conflict's ancestor or postimage does not join, or the clean merge does not split.
A map whose entry boundaries agree wherever both sides change lines merges its entries one by one and prints nothing.
The settle rules leave a map merged whole alone.

After the merge, each rule a split declares settles one overlap on an entry file that git leaves in conflict:

- `removed`: one side removed the entry, and the other changed only its comment lines.
  The entry is removed.

- `reason`: both sides added the entry with the same lines other than comments, and only one wrote comment lines.
  That copy is kept.

- `appended`: one side only added comment lines, and in each copy the comment lines come before the others.
  The other side's copy is kept, with the added lines after its own comment lines.

Empty lines at the end of an entry are not compared: an entry in the middle of the shared file ends with the blank line before the next one.
An executable-mode change is not a comment-only change.
The rules leave the conflict if they would discard that mode change.
The rules also leave a conflict if the splitter did not emit the file as an entry on a transformed side that has it.
If a later map changes the entry at that path, the earlier split's rules no longer apply there.

A comment line is a line whose first byte is `#`.
Declare no rule for entries whose `#` lines are not comments, such as Markdown headings.
The carry prints `legion-carry: SETTLED [<rule>]: <path>: ...` for each entry it settles, and leaves every other conflict for you.

#### A Go file split

`tools/moves/gosplit/split.go` and `tools/moves/gosplit/join.go` split a Go file into part files beside the package's other files, and join them back.
Both build with `tools/moves/gosplit/common.go`, which holds the code they share.
A map copies all three into its registry directory beside `manifest.json` and a table, and names them with a glob destination:

```json
{
  "id": "20261220120000-model-modules",
  "kind": "file_split",
  "sources": ["pkg/model/model.go"],
  "destinations": ["pkg/model/*_model.go"],
  "splitter": ["go", "run", "split.go", "common.go", "-local", "example.com/m", "table", "pkg/model/model.go"],
  "joiner": ["go", "run", "join.go", "common.go", "-local", "example.com/m", "table", "pkg/model/model.go"],
  "reads": ["pkg/model/model.go"],
  "writes": ["pkg/model/model.go", "pkg/model/*_model.go"]
}
```

`go run` builds each leading argument that ends in `.go`, so it builds `common.go` with the program, and `-local` and the table come before the shared path.
Each of the three files starts with `//go:build ignore`: no package of the `tools` module builds the copies in a registry directory, and `go run` of the files still builds them.

The table is a file of the registry directory with one line per start, `<part file name> <start declaration>`; blank lines and lines that start with `#` are left out.
A start declaration is the name of a top-level func, type, const or var, or `T.M` for the method `M` of the type `T`; any name of a parenthesized `type` group names the whole group.
Each spec of a parenthesized `var` or `const` block is a declaration of its own, which its first name names, and a const or var declaration with no parentheses is one declaration.
A part file name is a file name of the shared file's directory, which the destination must select, and the part `-` keeps a run in the skeleton.
A start begins at the first line of its declaration's doc comment, or at the declaration where it has none.
A run begins at a start and ends where a start of another part begins or at the end of the file, so starts of one part with no start of another part between them make one run.
The lines before the first run stay in the skeleton, and a start the file does not hold has no run.
A map's table lists its lines in the shared file's order, so adjacent lines of one part make one run: the joiner, which does not see the file's order, reads the table's (below).
A table may, and a map's table should, name every top-level declaration and every spec of a block, so that a declaration that a branch renames or adds, which the table does not name, goes with the declaration above it and moves no other.
A part may hold several runs, so the split takes no line out of its order: a part file holds its runs in file order, one blank line between two.
The skeleton holds one line, `//carry:part <part file name>`, in place of each run of a part, followed by the run's trailing blank lines.

A run may begin and end inside a block.
Where a block holds runs of more than one part, or of a part and `-`, the skeleton keeps the block's doc comment, its parentheses and its specs of `-`, and a `//carry:part` line in place of each run of a part: gofmt indents that line inside a block that keeps a spec, and not inside one that keeps none.
The part holds such a run's specs in a `var` or `const` block of its own, with no doc comment.
A comment group inside such a block that stands alone, with a blank line above it and no spec it documents, goes with the spec below it.
A run inside a block ends at the block's closing parenthesis, so starts of one part at the end of one block and at the start of the next, or at the end of a block and after it, make two runs.
A block that one part holds whole goes to that part with its doc comment and all its lines.

Each part is a whole Go file of the shared file's package: `package <name>`, a blank line, the import declaration of the imports its own runs use and a blank line where they use any, then its runs.
So the skeleton, the parts and the package's other files compile together.
Both programs write each file as `go/format` writes it, so each part and the skeleton align their own blocks, and a spec that a branch adds to a block realigns only its own part's lines.
The joiner cuts each part at its starts, and takes two starts that follow each other in the part as one run unless a start of another part, or of `-`, that the split holds comes between their lines in the table.
A block of the part with no doc comment, of the kind of a block that one of the part's `//carry:part` lines is inside, is one run on its own, whose specs go back between the parentheses of that line's block.
It puts a part's k-th run in place of the part's k-th `//carry:part` line, formats the file it joins with `go/format`, so each block's alignment comes back as gofmt computes it, and writes a start line for each run.
A split joins back into the shared file's bytes, and the skeleton split again is the skeleton alone.
A copy whose declarations are not in the table's order, such as a branch's copy that moves a declaration past one of another part, may not join back: the carry then refuses its split as `malformed-split`.

The go command presents a package's files to the compiler sorted by name, so part files, whose names sort apart from the shared file's, can change the order in which Go initializes the package's independent variables and runs its `init` functions.
Check that no initializer or `init` function of the package depends on that order.

The shared file's import declaration must be the canonical one, which `split.go` checks before it splits, naming the first line that differs, so you can fix the file before the move.
The canonical import declaration is one parenthesized `import (...)` block after the package clause and a blank line, with the standard library's paths (whose first element holds no dot), then the other paths, then the paths under `-local`, each group sorted by path and then by name, and a blank line between two groups; each import keeps its own line text, a trailing comment included.
The skeleton and each part hold the canonical block of the imports their own code uses, and the joiner rebuilds the shared file's from all of them, each line once.
Any blank `_` import but `embed`'s, and an import no code uses, stays in the skeleton.
Code uses an import where it selects a name from an identifier that no declaration of the file shadows and that is the import's name: its explicit name, or the name `goimports` assumes from its path.
A wrong guess, such as a package whose name is not the one its path suggests, shows as a compile error of a part, not as a silent change.
A `//go:embed` directive in the doc comment of a declaration or spec uses the blank import of `embed`: a part that takes such a declaration imports it, and the skeleton keeps it only while it holds one too.
A part, or the skeleton, may hold such a declaration where the shared file imports `embed` blank, or where the part's or the skeleton's own code selects from `embed` imported by name; otherwise `split.go` refuses it, naming the directive's line, since that part or the skeleton would need the blank import of `embed`, which would not join back into the shared file's own import line.

A run of a part, and a run after one, must begin after a blank line: a `//carry:part` line has the form of a directive, which gofmt moves to the end of a doc comment that it touches outside a block, so each one outside a block keeps a blank line on both sides; inside a block, gofmt leaves it in place.
`split.go` refuses a `const` block that the table cuts where a value uses `iota` or a spec repeats the values above it, naming the block's line: such a value depends on its place in the block.
It refuses a block with no doc comment that a part holds whole beside a run of that part inside a cut block of the same kind, since the part file could not tell the two apart: give that block a doc comment.
It names every problem on standard error and exits 1, so the carry refuses the split as `splitter-failed`.
A part whose header is not the form above, or whose runs and `//carry:part` lines differ in number or in which of them stand inside a block, fails the join: an edit of a part on `main` can do that, and the carry then merges that map's files one by one (above), while `legion-carry apply` refuses it as `malformed-split`.

### A `go_decl_extract` map

```json
{
  "id": "20261201153000-dispatch-anchors",
  "kind": "go_decl_extract",
  "sources": ["packages/envoy/internal/dispatch/model", "packages/envoy/internal/dispatch/model/anchor_test.go"],
  "destinations": ["packages/envoy/dispatch/wire/anchors/anchor.go", "packages/envoy/dispatch/wire/anchors/anchor_test.go"],
  "source_package": "github.com/sjawhar/envoy/internal/dispatch/model",
  "dest_package": "github.com/sjawhar/envoy/dispatch/wire/anchors",
  "types": ["Anchor", "AnchorInput"],
  "funcs": ["DecodeAnchor"],
  "aliases": true,
  "reads": ["packages/envoy/internal/dispatch/model"],
  "writes": ["packages/envoy/internal/dispatch/model", "packages/envoy/dispatch/wire/anchors"]
}
```

- The first source is the source package's directory.
  The first destination is the Go file that receives the moved declarations; its directory is the destination package, which the move makes where it does not exist yet.

- Each further source is a `_test.go` file of the source directory that moves whole, to the destination at the same index, with its package clause renamed.

- `source_package` and `dest_package` are the two import paths, and must be the ones the tree's `go.mod` gives the two directories.

- `types`, `funcs` and `consts` name the top-level declarations that move.
  The destination includes their doc comments and uses the standard Go formatter.
  A method a production file declares on a moved type moves with it, a branch's new one included; a `var` never moves, since an alias cannot keep its identity.

- With `aliases: true` the source package keeps a `//go:fix inline` alias, constant or forwarding function for each exported name that moved, so its callers build unchanged.
  With `aliases: false` every reference to a moved name, in the source package and in every Go file importing it, is rewritten to the destination package.

- A tree whose source package holds none of the names, or only the forwarders a move left, is returned as it is: the move is made, or the tree predates the names.

### A `module_merge` map

```json
{
  "id": "20261210120000-root-module",
  "kind": "module_merge",
  "sources": ["packages/envoy", "packages/daemon", "packages/envoy/infra", "tools", "scripts/nats-census"],
  "module": "github.com/cybermonklabs/legion",
  "replace": ["github.com/gorilla/websocket=github.com/gorilla/websocket@v1.5.4-0.20240701034025-d67f41855da4"],
  "ignore": ["./packages/envoy-client/test/fixtures", "./packages/pi-legion/scripts/skill-scenarios", "./docs/research/internet-of-cognition", "node_modules"],
  "non_go_targets": ["**/BUILD.bazel", "**/*.bzl"],
  "patches": ["diffs/configuration.diff"],
  "patches_base": "e1d913cca477f8dc94e99aa99fec09691b0d4e78",
  "bazel_format": true,
  "writes": [
    "**/*.go", "**/BUILD.bazel", "**/*.bzl",
    "**/go.mod", "**/go.sum", "**/go.work", "**/go.work.sum",
    "go.mod", "go.sum", "go.work", "go.work.sum", "MODULE.bazel"
  ]
}
```

This example folds the modules of the Bazel preparation tree at the recorded `patches_base`.
Create `diffs/configuration.diff` against that commit's kind-transformed tree, as the patch procedure below describes.
It changes `go_sdk.from_file` and `go_deps.from_file` in `MODULE.bazel` from `go_work = "//:go.work"` to `go_mod = "//:go.mod"`, and the `srcs` of `//:go_work` to `["go.mod", "go.sum"]`.
Those changes must be in the patch before native Bazel evaluates the merged graph.
`//tools/moves/registry:registry_format_test` checks such a map, whose head has no `go.work`, as it checks each other map with `bazel_format`.

- `sources` names the module-root directories to fold.
  Nested module roots are allowed.
  Files stay in their directories: module `example.com/old` in `a` becomes `example.com/root/a`.
  Go imports throughout the tree and references in `non_go_targets` get the new module prefix.
  A folded module path with no dot in its first element, such as `census`, is also an ordinary word, so in `non_go_targets` it is rewritten only as an `importpath` value, exact or followed by `/`.
  Where old module paths overlap, the longest prefix wins.
  Go strings that are not imports stay unchanged.

- `module` is the new repository-root module path.
  A `module_merge` has no `destinations`.
  Only `module_merge` accepts `module`, `replace` and `ignore`.

- `replace` holds arguments in the exact dialect of `go mod edit -replace`, `old[@version]=new[@version]`.
  Go validates them.
  These apply after the folded modules' remote, version-target replacements.
  Folded modules that disagree on the target of one `old[@version]` are refused, unless an entry here replaces that `old[@version]` or every version of `old`.
  Local-directory replacements from the folded modules are dropped.
  To keep a directory replacement in the root, list its new root-relative form here.

- `ignore` holds paths in the exact dialect of `go mod edit -ignore`.
  These tell Go which directories to ignore when it finds packages.

The transform deletes `go.mod`, `go.sum`, `go.work` and `go.work.sum` at each folded root, and deletes the repository-root `go.work` and `go.work.sum`.
Modules not listed in `sources` keep their module and workspace files.
The new root `go.mod` comes from `go mod edit`, with the highest folded Go and toolchain versions, the maximum required version of each outside module, and no requirement of a folded module.
The union of the folded `tool` directives survives; tool paths inside a folded module get the same prefix rewrite as imports.
A tool a branch adds is included when that branch is carried.

`go mod tidy` then writes the final requirements and `go.sum`; old checksum files are not combined.
The carry uses the module proxy, module cache and checksum settings of the caller's environment, so populate the cache first for an offline carry or supply a reachable proxy.
A proxy/cache miss or checksum failure stops the carry with Go's diagnostics before writing the checkout.
An enclosing or explicitly selected `go.work` does not affect this operation.
The Go commands also ignore `GOFLAGS` and read no `go env -w` file (`GOENV=off`), so an outside `-modfile` cannot redirect their writes.
Set any proxy or checksum setting they need as an environment variable.

Include every rewritten Go or non-Go path in `writes`, even an importer outside the folded directories.
A tree with no remaining source `go.mod` is returned unchanged, so applying the same map to its folded result makes no further change.
When source modules remain, an existing root `go.mod` is refused rather than overwritten.

### Patches after a kind transform

Any kind may add these fields:

```json
{
  "patches": ["diffs/configuration.diff", "diffs/build-rules.diff"],
  "patches_base": "<full commit ID>"
}
```

`patches` lists clean paths relative to the map's registry directory, in application order.
`patches_base` is the full commit ID of the main-branch tree against whose kind-transformed tree the diffs were made.
It must be a commit of `main`: the map test refuses a `patches_base` that `main` does not reach, such as a commit of the move's own branch, which a squash merge leaves out of `main`, and the carry refuses one that its target does not reach.
Neither a missing base nor a base with no patch files is accepted.
Each diff section must have exactly one full `index` line, including full zero IDs for new or deleted files.
The carry reads the files from the target's immutable registry tree, never from the carried branch's replacement files.

The order is always the kind transform, then each patch, then `bazel_format` when the map sets it, then `biome_format` when the map sets it.
Before applying the patches, the carry generates the kind transform of `patches_base` in the object store.
This makes generated preimage blobs available in a fresh clone even when the branch's merge base is older or newer.
Git applies each diff with `git apply --cached --3way` through a temporary index, without changing the checkout.
A patch that does not apply cleanly to its declared base is an invalid map.
A conflict on the transformed merge base also stops the carry before it writes anything.
`apply` and the registry map test require a clean result.

To create the diffs, start a move branch at the chosen `patches_base` and commit a map with its kind fields alone.
Apply that kind once, then record its staged tree:

```bash
base=$(git rev-parse origin/main)
# Start the move at "$base" and commit the kind-only manifest.
legion-carry apply <id>
kind_tree=$(git write-tree)
mkdir -p tools/moves/registry/<id>/diffs
# Edit, add or remove the configuration or other files the kind cannot express.
git add -- <changed-paths>
git diff --cached --full-index "$kind_tree" -- <changed-paths> > tools/moves/registry/<id>/diffs/configuration.diff
```

Stage the edits before recording the diff: `git diff` against a tree compares the working tree only at paths the index holds, so it leaves out a new file.
Add `patches` and `patches_base: "$base"` to the manifest, using the value of `base`, not the literal shell expression.
Include every patched path in `writes`, then stage the manifest and the diffs and commit the complete move.
The index and the working tree already hold the kind and patch result: do not apply the kind again.
For a second diff, set `kind_tree=$(git write-tree)` after you record the first, so it holds the first diff's staged result, then edit, stage and record the second against it: the files apply in their listed order.

A head-side patch conflict is left as exit 2, with Git's real conflict stages, or as a real conflicted jj commit.
Text conflicts show visible markers.
A modify/delete conflict keeps the modified working file and leaves the deletion side absent from the index stages, as Git normally does.
Git applies deletion entries directly even with `--3way`; when that rejects a modified head file, the carry uses Git's native tree merge of the validated preimage, patched tree and head to stage the conflict.
This recovery applies only to the carried head: a deletion patch that fails on its declared base or the transformed merge base still stops the map.
Clean patch hunks and independent branch and target edits survive, including edits elsewhere in the conflicted file.
The conflict ancestor is immediately before the latest patch that conflicts at that path, rather than before all the map's patches or at the already-patched transformed merge base.
Ordered patch files within one map keep a conflicted file at its final destination when a later patch renames it.
The carry follows the patch's explicit rename headers even below Git's default rename-detection similarity.
An ordinary target commit that matches the marker-free head probe does not by itself resolve the native patch conflict.
At a conflict path that the final merge leaves clean, the carry merges the patch's change against that result with Git, keeping independent target edits and showing the branch-versus-patch conflict.
This also applies when a `file_split` with a joiner merges its shared file whole: the native patch conflict follows that shared file instead of an entry path whose boundary moved.
When another hunk conflicts, the conflict also keeps the patch's line if, in each zone where the patch replaces the branch's line, the target holds either the branch's line or the patch's line.
Where the target had the branch's line in such a zone, the carry repairs the path, and a `legion-carry: PATCH REPAIRED:` line names the map and the path.
At a repaired path, stage 3 and the target side of the markers hold the target with the patch's change at each patched hunk where the target had your branch's line or already held the patch's change, and stage 2 is still your branch.
Where the target already held the patch's change in each such zone, the merge's own stages hold every choice, and the carry keeps them.

Every other path that the final merge leaves conflicted with a patch conflict is unresolved: the target has a line of its own in a patched zone, edits next to or across it, or lacks the patch, or the path is a symbolic link, a binary file or a deletion, its sides differ in mode, or it has a `merge` attribute.
The real path keeps the final conflict of the merge base, your branch and the actual target, with its clean hunks.
If a `file_split` settle rule then settles the real path (reported by a `legion-carry: SETTLED` line), the real path holds the settled result while the carry still keeps the companion and exits 2 so the patch's choices are not lost.
Beside it, the carry adds a companion path at the repository root that holds the original patch conflict as Git applied it: each side's blob and mode, any missing side, and the applied clean hunks.
These repair and companion rules also apply at the shared path of a joined `file_split` that merges whole.
Its companion retains the original entry's native patch conflict, including when a changed entry boundary puts those patched lines in another entry.
Native Git renders the companion using the original entry path's attributes, even when the associated real path is the shared file.
The companion's name is the first `.legion-carry-patch-<n>`, counting `n` from 0, that no tree, index entry or earlier companion of the carry holds and that is not in the working tree, ignored files, directories and symbolic links included, so the carry overwrites nothing.
A `legion-carry: PATCH COMPANION:` line names the map, the real path, whether the real path kept its conflict or was settled by a settle rule, and its companion.
At the companion, the base (stage 1, the middle of Git's markers) is the patch preimage, index stage 2 (the last side of Git's markers, and in jj your branch's side) is your branch's input, and index stage 3 (the first side of Git's markers, and in jj the side labelled `legion-carry: the target, <target>`) is the patch postimage, not the target.

To recover, resolve any other conflicted paths, and reconcile the choices and the clean hunks of the companion's conflict (and the real path's conflict, if it was not settled) into the real file.
In Git, stage the real file with `git add` (or its intended deletion with `git rm`), remove only the named companion with `git rm`, and commit with `git commit --no-edit`.
The `Next:` line gives the companion's own command, `git rm -q -- <companion>`; add each other path by name, so `git commit` still refuses while any conflicted path is left unstaged.
In jj, resolve the real file in `@`, delete only the named companion (the `Next:` line gives its `rm` command), describe the merge, and run `jj new`.
Where the carry names no companion, resolve the markers, stage each resolved file with `git add` and commit with `git commit --no-edit`, or in jj resolve the conflict in `@`, describe the merge, and run `jj new`.
Run the dependency, build and vet checks the move requires before committing or pushing.
The completed merge holds no companion.
The carry pushes nothing, and until each conflict, the companion's included, is resolved, `git commit` and `jj git push` refuse the merge.

If any later map changes a conflicted path on either the base or head side, the carry refuses before checkout writes with `patch-conflict-later-map`.
The refusal names the path, the map that produced the conflict and the later map.
A rename, removal, split, module fold, extraction, text rewrite or later patch can cause this refusal.
A map that changes only other paths does not.

The `Next:` line gives two carries, separated by `&&`.
Run the first carry to the parent of the commit adding the later map.
It leaves the earlier patch conflict with exit 2, so the shell does not run the second command.
Resolve and stage that conflict, run the move's checks, and commit the first carry.
Then run the second printed command to the original target.
The first command keeps an explicit `--base`; the second lets the newly committed merge establish its own base.
When one merge introduced both maps and its parent lacks the earlier map, no such intermediate carry exists.
The `Next:` line instead gives the Git or jj command to merge the target by hand.
Run that command, resolve all conflicts, run the required checks, and finish the merge.

### Bazel files after a move

`bazel_format: true` runs the transformed checkout's own `bazel run //:gazelle -- <dirs>`.
Use the Bazelisk launcher that the `bazelisk` row of `.github/ci-tools.yaml` pins, as `bazel` on `PATH`; it follows that checkout's `.bazelversion`.
The checkout must include its complete native Bazel inputs: `MODULE.bazel`, the root Gazelle target and directives, its Bazel support files, and its module files.
Bazel may fetch pinned repositories and toolchains on a cache miss.
No standalone Gazelle binary or substitute repository configuration is used.
Each carry runs Gazelle in a new scratch checkout and removes that checkout's output base afterwards.
Each of its Bazel commands names that output base, beside the scratch checkout, with `--output_base` on its command line, which wins over a `startup --output_base` of any rc file, so the carry never removes another workspace's output base.
A `common --disk_cache=<dir>` line in your own `~/.bazelrc`, not the checkout's, lets later carries reuse Gazelle's build instead of compiling it again.
Buildozer and buildifier must also be on `PATH`, built by the build step above at the buildtools version that the carry source's `tools/go.mod` selects, or its root `go.mod` once a `module_merge` has folded `tools` into the root module.
A missing program is a `no-bazel-tool` refusal that names it.
Heavy native Bazel work uses the deployment's CI/build route, not an issue pod.

The formatter checks out the transformed tree in a scratch directory and makes these changes:

1. In each package a `file_rename` moved, parse its `BUILD.bazel` with buildtools.
   Select rules of Gazelle v0.54.0's Go kinds (`language/go/kinds.go`): `go_binary`, `go_library`, `go_proto_library`, `go_repository`, `go_test` and `go_tool_library`.
   Leave a rule alone when Gazelle's `rule.ShouldKeep` finds `# keep` on the rule, its `visibility` or a value of that attribute.
   Buildozer removes `visibility` from the selected rules, so Gazelle can write it from their new package path.
   A handwritten rule such as a filegroup keeps its visibility.

2. Buildozer sets the names in `bazel_renames`.
   That field maps an absolute label at a moved destination package to its new target name.
   It requires `bazel_format: true` and is not accepted on a declaration extraction.
   The carry's existing non-Go text rewrite follows each old label throughout `BUILD.bazel` and `.bzl` files, and each old name inside its package, including a kept `of = "old_test"` reference.
   List every library, binary and test whose name follows a changed last path element.

3. Native Gazelle updates the moved packages and every existing directory of a Go file the kind or patches added, changed or removed.
   This includes rewritten importers.
   A `go_decl_extract` moves no package: it skips visibility removal and renaming and updates the source, destination and rewritten importers without resetting their visibility or names.

4. Buildifier formats each changed `BUILD.bazel` or `.bzl` file.
   Only those Bazel files are read back into the tree.
   For each moved package whose last path element changed, native Gazelle also generates a fresh `BUILD.bazel` in scratch.
   Buildozer's `print kind name` lists all Go rules in each file, including rule-level-kept rules: keep markers protect edits, not exemption from this read-only name comparison.
   Different lists refuse the map with `bad-move-map`, naming the package and both lists: Gazelle's ordinary update and diff keep a library name matched by `importpath`, so those modes alone cannot detect a missing rename.
   The scratch checkout and its Bazel server/output base are removed afterwards.

For a `file_rename`, include the Bazel files in `non_go_targets` so the kind rewrites package labels and `importpath` before formatting:

```json
{
  "id": "20261210130000-stream",
  "kind": "file_rename",
  "sources": ["packages/envoy/cmd/listener"],
  "destinations": ["packages/envoy/cmd/stream"],
  "non_go_targets": ["**/BUILD.bazel", "**/*.bzl"],
  "bazel_format": true,
  "bazel_renames": {
    "//packages/envoy/cmd/stream:listener_lib": "stream_lib",
    "//packages/envoy/cmd/stream:listener": "stream",
    "//packages/envoy/cmd/stream:listener_test": "stream_test"
  },
  "writes": ["**/*.go", "**/BUILD.bazel", "**/*.bzl"]
}
```

The root-module example above composes all three stages.
When making its patch, record the diff after the kind-only transform, restore the checkout and index to the kind-only map commit, then commit the complete map and patch and run `legion-carry apply <id>` once.
Do not apply the patch again to its own output.

### Formatting left pending by a patch conflict

The clean base and each clean patched head receive `bazel_format`.
If a patch conflicts on the carried head, the carry keeps the conflict stages and clean hunks, skips native formatting on that head and reports `FORMATTING PENDING`, with the map ID.
A conflicted `MODULE.bazel` is not passed to Bazel after `module_merge` deletes `go.work`.
The carry still exits 2, not a native evaluation error.
The later-map refusal described above still applies.

Before committing that conflict recovery:

1. Resolve and stage the patch conflicts (`git add <paths>`; in jj, resolve them in `@`).
   Reconcile each companion into its real path and remove it, as "Patches after a kind transform" says.
   Keep the module/configuration inputs consistent with the transformed tree.
   Do not reapply the kind transform to this already-transformed tree.

2. Finish the standard-tool steps above for each pending map.
   Remove visibility only from the moved generated rules that hold no keep marker, using `buildozer 'remove visibility' //new/package:target`.
   Apply each pending name with `buildozer 'set name new_name' //new/package:old_name`.
   Repair references to that old label throughout BUILD and `.bzl` files and old names inside the package by the edits listed in the map, or standard buildozer commands such as `buildozer 'replace deps //new/package:old_name //new/package:new_name' //importer:target` and `buildozer 'set of new_test' //new/package:test_part`.
   Keep every other attribute and keep marker.
   Run `bazel run //:gazelle -- <moved-and-changed-Go-dirs>` and compare fresh-file names when the last path element changed.
   For a root-module map with no moved package, use `bazel run //:gazelle` over the whole tree.
   Run buildifier on the changed BUILD and `.bzl` files.

3. Require a clean whole-tree `bazel run //:gazelle -- -mode=diff`, then run the full native dependency, build and vet checks the move requires.
   Resolve any remaining reference to a name in `bazel_renames` before those checks.
   Stage the results and finish the git merge commit, or describe the resolved jj merge and run `jj new`.

### Test bazel_format

The five `TestBazelFormat` tests and `TestRegistryComposedMap` use complete fixtures from the pinned public preparation commit `e1d913cca477f8dc94e99aa99fec09691b0d4e78` (#6877), not a copy of a few Gazelle directives.
Each test fetches that commit into its own git repository, builds this checkout's real `legion-carry`, and runs it with buildozer, the fixture's native Gazelle target and buildifier.
The visibility test first uses the actual `module_merge` and configuration patch.
The extraction test prepares a destination package with native Gazelle, then extracts with aliases enabled and disabled.
The composed-map test checks regeneration, a real configuration-conflict carry and the recovery above.

Put the three native prerequisites on `PATH`, populate the Go module cache as in the build step, and set `LEGION_TEST_BAZEL_GRAPH` to a git repository or URL holding that commit.
For example, prepare a shallow fixture source outside the checkout:

```bash
graph=$(mktemp -d)
git -C "$graph" init -q
git -C "$graph" fetch --depth=1 --no-tags https://github.com/cybermonklabs/legion e1d913cca477f8dc94e99aa99fec09691b0d4e78
export LEGION_TEST_BAZEL_GRAPH="$graph"
go -C tools test ./moves/... -run 'TestBazelFormat|TestRegistryComposedMap' -timeout 60m -p=1 -count=1 -v
```

Run this on the permitted native build route, never in an issue pod.
The long package timeout covers repeated complete native checkouts and root-module tidy runs; it does not replace any assertion.
A shared Bazel disk cache in the runner's own `.bazelrc` avoids recompiling Gazelle in each scratch checkout.
Run at most two build steps concurrently, through that runner's standard Bazel resource settings.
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

The Bazel target supplies `biome` from the pinned `@biomejs/cli-linux-x64` binary through `//bazel/bun:biome`, so a map that sets `biome_format` runs in both Bazel and native Go.
### Native clock proof

The native clock proof is the clock control of `bazel_format`'s replay proof, on the whole tree of the same commit.
It has three parts: one build action that carries the tree and checks it in the tree's own module graph, small tests that read what that action wrote, and a build test that compiles the carried code in main's graph.

The action, `//tools/moves/cmd/legion-carry:native_clock_carried` (`NativeClockCarry`), runs `TestNativeClockCarry` with the tree's own Bazel.
Bazel reserves four CPUs and 2400 MB for the action; these are scheduling reservations, not limits on its processes.
It applies the compatibility patch `native_clock_compatibility.diff`, then the composed root-module map, then the move of `packages/envoy/internal/clock` with `testwait` and `logtest`, each with the built `legion-carry`.
It records Gazelle's diff of the whole tree (`bazel run //:gazelle -- -mode=diff`) before the first map and after each, buildozer's print of the moved packages, the packages they left and untouched `packages/envoy/internal/dispatch/model`, a fresh Gazelle run's names for the moved packages, and what `bazel mod tidy` changes in the module files.
It derives the Go targets the move reaches with that Bazel's own query: every `go_library`, `go_test` and `go_binary` rule of the moved packages with `model`, and of every importer, the packages of the moved packages' one-deep reverse dependencies and of the changed Go files, less the moved packages.
It reads the reverse dependencies from the rule inputs that `bazel query //...` prints, which loads the tree's own packages and not their closure: the closure holds `@bun_deps`, whose install reads the network.
It writes the trees of the clock move's map commit and of its output, with fixed commit metadata, so the same trees give the same bytes.
Its nested Bazel reads no network: `native_clock.bzl` makes its inputs from pins, the commit, held to its tree; a repository cache of each registry file, module archive, patch and overlay that the commit's `MODULE.bazel.lock` names by digest, with the Go SDKs of its facts, the coverage tools archive that Bazel 8.9.0 itself names, and the Bun binary that the commit's `.github/ci-tools.yaml` pins; and the module tree of the commit's sums files and its Gazelle's `go.sum`, which `native_clock.bzl` downloads at fetch time (`go_module_tree`, which runs `bazel/go/module-proxy.sh` in sums mode), so no build action of the proof reads the network.
Bazel 8.9.0, the commit's `.bazelversion`, comes from its release for each machine, held to its SHA-256.
The action gives its nested Bazel these through a `~/.bazelrc` of its own (`tools/moves/internal/sealedbazel`, which the registry test's `bazel_format` maps also use), which also turns its downloads off.
The carry's `go` commands run the commit's own Go SDK with the same module tree.
At its end, the repository cache must hold the files it was given and no other.
Bazel's cache answers the action while none of its inputs changes; a change to `legion-carry`, buildozer, buildifier, the compatibility patch or `native_clock.bzl` runs it again.
A remote worker gives the action only the files it lists, so the analysis test `:native_clock_inputs_test` refuses the action when it leaves out a file of `legion-carry`, Bazel, Git, buildozer or buildifier, such as the libraries that the pinned Git loads; it does not check the Go test binary.

The small test `:native_clock_test` reads what the action wrote.
It requires each Gazelle diff to be empty and `bazel mod tidy` to change neither `MODULE.bazel` nor a module file it includes (the lock it also rewrites is not compared).
It requires each moved package to keep its target names, its libraries to take the root's internal visibility and a fresh Gazelle run to give it the same names, and `model` to keep its rules.
It requires the derived targets, and the `go_test_part` targets among them that the build test leaves out, to be the ones `native_clock_targets.bzl` lists, and the action's two trees to be the pinned carried commits', naming the first path of the output that differs.
It requires no target of the build test's closure to carry `no-sandbox`, `requires-network` or `local`, which Bazel copies into the target's actions (`:native_clock_tagged`, a `genquery` of that closure).
The compatibility patch carries complete old and new files, generated with `git diff --full-index -U1000000`.
The test reconstructs both versions and verifies their Git blob IDs before parsing BUILD, `.bzl` and `MODULE.bazel` files with buildtools, Go module files with modfile, and Go source with `go/parser`.
It accepts edits only to existing `BUILD`, `BUILD.bazel`, `.bzl`, `MODULE.bazel`, `go.mod`, `go.work`, `go.sum`, `go.work.sum` and `.go` files; renames, copies, mode changes, additions, deletions, binary sections and incomplete file contents are refused.
It applies two checks and refuses the first failure with its file and changed line.

- The first check reads each added or removed line.
  It refuses a folded module's path in any file.
  It refuses a carried label (`//x`, `//:x`, `:x`, or their `@`, `@@` and `@legion` forms, but not `"//conditions:default"`) in a BUILD, `.bzl` or `MODULE.bazel` file.
  In Go source it reads each line of a decoded string literal and of each comment, where a bare `:x` is no label; for labels, not folded paths, it ignores `//conditions:default` in a string and `"//conditions:default"` in a comment.
  A comment whose text after its `//` starts with a label path (`//pkg/x` or `//:x`) is read with that `//`; otherwise the leading `//` is dropped, with a `go:`, `nolint`, `lint:` or `line` marker word after it, so a comment that starts with a one-segment package, such as `//ci:reads` or `//tools:go`, is not read as a label.
  It refuses `name =`, `visibility =` or `default_visibility =` in a BUILD or `.bzl` file.

- The second check parses both sides, takes out only the permitted dependency-edit forms, formats the rest, and refuses the first difference.
  The formatting drops the line-break choices the parser records for lists, dictionaries, calls and tuples; in `def` parameter lists and inside `def`, `if` and `for` bodies it still follows the source layout, so a reflow there is a difference.
  The permitted forms are strings in a literal `tags` list; outside-repository labels in literal `deps`, `data`, `srcs` and `embedsrcs` lists, also through `+` and `select`; and outside `load` paths, but not the symbols a load binds.
  Each of those attributes, `+` operands and `select` calls that this leaves empty goes too.
  So does an outside-keyed `select` entry left empty where the `select`'s default is empty, unless a non-empty entry's key in the same package names the first or last `_`-separated part of its name, as `linux` or `amd64` does for `linux_amd64`.
  In `MODULE.bazel` it takes out `bazel_dep`, `use_repo` and `go_deps.*` calls whose `patches` and Gazelle `resolve` directives name only outside labels.
  In `go.mod` and `go.work` it takes out `require`, `exclude`, `retract`, `go` and `toolchain` lines that name no folded module.
  It takes out sums files and Go source whole, since the first check covers them.
  In BUILD, `.bzl` and `MODULE.bazel` files it takes out every comment except `# keep` and a Gazelle directive other than a `resolve` to an outside label.

An outside label, call, `select` entry or emptied attribute with `# keep` stays in; only `tags` removes its `# keep`.
The guard evaluates no Starlark: bindings, aliases, mutations, defaults and moved entries remain differences and are refused.
One exception: an empty `deps`, `data`, `srcs` or `embedsrcs` keyword is taken out of any call that is there on both sides.
The native action checks the fixture's repository identity before and after applying the patch.
Whether a dependency change needs each hunk, and whether a Go hunk changes a declaration named by a carried map, stays with review.

The carried commits are pushed once to a tag of this repository, `fixtures/native-clock-carried-<n>`: the map commit on the fixture's head, and the output on it.
`@native_clock_carried` is the output commit, fetched as GitHub's archive of it, held to its SHA-256 and its tree.
Its packages belong to main's graph, so main's toolchain, its Go dependency versions and its Gazelle repository configuration build them, not the carried tree's own; the carried `MODULE.bazel` is checked by the action's `bazel mod tidy` alone.
The repository rule adds to each package that holds derived targets one public, test-only `native_clock_build` filegroup of their compiled archives (rules_go's `compilation_outputs` output group), after it checks the tree, writes the canonical name of each Go module that only the carried tree imports (`_CANONICALLY_NAMED`), and changes nothing else of a carried target; the build test `:native_clock_build_test` builds those filegroups, so it compiles every target `native_clock_targets.bzl` lists but the parts it leaves out, a `go_test`'s internal and external test archives included, as ordinary actions, each cached by its own inputs, and checks each carried dependency edge's visibility.
It links no test binary, which would cost CI's one job most of its time limit and run nothing.
A `go_test_part` compiles its base's sources and dependencies again under its own name, with its base's `gc_goopts` unless it gives its own, so the build test leaves out each derived part whose call sets only attributes that leave its compile as its base's (its name, base, arguments, data, environment, tags, size, timeout, flakiness, sharding, deadline, visibility and `testonly`), whose base is a derived target, which it builds, and whose base sets no compile attribute that its parts do not take, such as `gotags`; the action derives these parts from the carried tree's BUILD files.
Any other part, such as one that sets `gc_goopts` or `gotags` of its own, is built.
The compatibility patch removes `no-sandbox` and `requires-network` from the carried `go_test` and `go_test_part` targets the build test reaches, since nothing runs them.
When main's dependencies move on and the fixture's code stops compiling against them, extend the patch with what that dependency change needs (an outside module's require, sum, `use_repo`, override, dependency or import added, dropped or moved, Go source, or the `go` and `toolchain` lines raised to main's), name that change in the pull request, and pin again.
When a dependency change needs a kind of edit that the second check does not yet permit, the pull request adds the hunk to the patch, adds that permitted kind to the second check, and adds one test case for each direction; its reviewer approves all three together.
A permitted kind that could admit a change that the check forbids goes to the architect who holds the replay-proof requirement.
`native_clock.bzl` applies the patch to the sums whose module versions it downloads, so the carry's module source is the patched one.
When the carry's output changes, pin again:

```bash
tools/moves/cmd/legion-carry/native-clock-pin.sh fixtures/native-clock-carried-<next n>
```

It builds the action, pushes the two commits under the tag, and writes their pins into `native_clock_carried.bzl` and the derived targets and the parts the build test leaves out into `native_clock_targets.bzl`.
`native_clock.bzl`, whose rule makes `@native_clock_inputs`, loads neither file, so a new pin fetches `@native_clock_carried` again and not the action's inputs.

## Make a move

1. Write the map, with a split's splitter and the joiner it names beside it, and commit them alone.

2. Make the moved files with the map: `legion-carry apply <id>`, then commit what it left (`git commit`, or `jj describe` and `jj new`).

3. Commit nothing else: the head must be exactly the map applied to its merge base.
   A generated file whose text names a moved path is rewritten by the map itself (list it in `non_go_targets`, and a module-relative name in `symbols`, with `"symbols_scope": "module"` where another module's text names the same path);
   regenerating it by hand fails the map test when its output differs.

The move's own map test is `TestRegistryMoves` (`tools/moves/registry/registry_test.go`).
CI runs it as three Bazel targets, and one function, `registryTargetOf` in `tools/moves/registry/declared_test.go`, sends each map to one of them.
Each target checks the maps sent to the label that Bazel runs it as (`TEST_TARGET`), since the three run one shared test binary.
`//tools/moves/registry:registry_format_test` checks each map that sets `bazel_format`, whose check runs a nested Bazel, and runs the `bazel_format` fixture.
A build action, `//tools/moves/registry:format_report`, compares those maps with the head, since a map that folds the repository's modules takes minutes; it declares the nested Bazel's inputs and the module tree of a `module_merge`.
Its report names each comparison's base and head, the maps it compared and each difference it found, so a map that does not regenerate fails the test and not the build.
A comparison that cannot be made, because a tool is missing, a map is refused or the nested Bazel stops, fails the action, and a rerun makes it again.
A `file_split` map's splitter runs in the action too, with the declared Go and Bun, and otherwise with only what every machine has in `/usr/bin` and `/bin`.
The test reads the report, and works out from its own comparison which maps the report must hold: it fails on each problem, and on a report of another base, head or set of maps.
`//tools/moves/registry:registry_fold_test` checks each other `module_merge` map, and runs the fold's fixtures; it declares their module trees.
`//tools/moves/registry:registry_test` checks every other map, and that no map `main` has merged was edited, and runs `TestRegistryTargetsTestEveryMap` and the ordinary-map fixture (`TestDeclaredRegistryReadsPatchesBaseFromThePack`); it declares none of those tools or trees.
The six non-label-bound synthetic comparison and projection fixtures run in `//tools/moves/registry:registry_fixtures_test`, sharing the compiled test executable with its own 30-second deadline.
`TestRegistryTargetsTestEveryMap` requires each kind of map, with and without `bazel_format`, to go to the one target that declares what its check runs.
The ordinary-map, fold and formatter fixtures each check a nonempty comparison under their assigned label and both other labels.
Under Bazel, each fixture requires that assigned label to match `TEST_TARGET`; a direct Go run uses the fixture's assigned label without a target override.
Only the assigned label selects the fixture's map; either other label selects none.
On a pull request, a local run or a manual run outside `main`, the test checks the whole branch head.
For each added map, it applies that map to the head's merge-base tree with the base: `origin/main` in a native Go run, and in Bazel the commit named by `LEGION_BASE_SHA`, which CI sets to the commit the tested tree lands onto.
It compares the generated tree with the head, excluding the map's own registry directory.
All three run in the sandbox with no network; for a map that sets `bazel_format`, `format_report` declares the inputs of the map's nested Bazel, as the end of this section says.
The target supplies `biome` from the pinned `@biomejs/cli-linux-x64` binary through `//bazel/bun:biome`, so a map that sets `biome_format` runs in both Bazel and native Go.
Run it yourself with `go -C tools test ./moves/registry -run TestRegistryMoves -count=1 -v` after `git fetch origin main`.
In jj, resolve any conflicts and run `jj new` before the test, so the move commit is the working copy's single parent.
CI names its mode in `REGISTRY_MODE` and the head it checks in `REGISTRY_HEAD_SHA`; in head mode the test fails where the checkout stands on another head.
On a merge group (`REGISTRY_MODE=merged-range`), the base is the commit of `main` under the group.
The registry test checks each registry-changing commit on the group's first-parent line against that commit's first parent.
It does not include unrelated edits from another pull request in the move's comparison.
A manual CI run on `main` is a merged-range run too, whose base is the supplied migration base.
That base must be on the tested commit's first-parent history.
The registry test checks each registry-changing commit against its own first parent.
A map `main` has merged is never edited: fix one with a new move.
Bazel uses the Go software development kit that `MODULE.bazel` selects to collect the range's registry facts and complete base and head trees for new maps.
For each added map with `patches`, it also packs each eligible `patches_base` commit and its tree, but not its history, and records the eligible bases separately for each comparison.
Git indexes that pack once, where Bazel makes it.
Each test and the action `format_report` copy the pack and its index: Git sets the file time of a pack when it writes an object that the pack holds, and Bazel refuses an action that changes an input.
The test refuses a base that the comparison's `main` (the base, or a merged-range entry's first parent) does not reach, even when another comparison put that commit in the shared pack.
For each added `module_merge` map, it keeps the root `go.work.sum` and the `go.sum` of each folded module at the entry's base and, where the map has `patches`, at `patches_base`, and the head's root `go.sum`.
Bazel downloads every module version these files name into a module tree (`bazel/go/module_proxy.bzl`, mode `sums`), and the map's `go mod tidy` reads only that tree, with `GOPROXY=off` and `GOSUMDB=off`, so a fold whose tidy needs a version none of them names fails the test.
A map that sets `bazel_format` runs the head's `//:gazelle` with a nested Bazel of the head's own module graph, which reads no network.
`@registry_head_bazel` (`tools/moves/registry/inputs.bzl`) makes that Bazel's inputs from the checkout's pins, as the native clock proof's are made (`tools/moves/internal/sealedbazel/repository_cache.bzl`): a repository cache of each file `MODULE.bazel.lock` names by digest, with the Go SDKs of its facts, the coverage tools archive, the Bun binary that `.github/ci-tools.yaml` pins and the archives the graph's module extensions download by a digest the lock does not hold, among them the zig SDK that hermetic_cc_toolchain's own pins name for the machine; and the Bazel of `.bazelversion` for the machine, held to the digest of its `.github/ci-tools.yaml` row.
`//tools/moves/registry:head_modules` downloads the module versions that the head's sums and the `go.sum` of the lock's Gazelle module name.
The head's sums are `go.work.sum` and the `go.sum` of each module `go.work` uses, or, in a head that has no `go.work`, the root `go.sum`.
The test gives that Bazel a `~/.bazelrc` of its own that names them, with downloads off, and puts it, with this repository's buildozer and buildifier, on `PATH` (`tools/moves/internal/sealedbazel`); it leaves out each other directory of `PATH` that holds one of the three, so a program the target does not declare is a `no-bazel-tool` refusal.
That rc also stands rules_go's default analyzer in for the head's `go_sdk.nogo`, which builds from the head's own packages that the tree lacks, since Gazelle runs no analyzer.
A merged-range entry whose tree pins a module version the head's lock does not fails offline, naming that repository.
`TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph`, the `bazel_format` fixture, runs in `registry_format_test`.
Its tree holds the head's own `MODULE.bazel`, `MODULE.bazel.lock`, `.bazelversion`, `.bazelrc`, `REPO.bazel` and root `BUILD.bazel`, its Go module files, each file that `MODULE.bazel` or a file it includes names by a label, such as an include, a patch or the `.bzl` file of a `use_repo_rule`, the `BUILD.bazel` of each package of this repository that a line added by one of those patches names, each file that a `load` of those files names, and each file that an option or an `import` of `.bazelrc` names by its path, such as the downloader config, which `@registry_head_bazel` finds from them, copies and watches.
Its Go module files are `go.work`, `go.work.sum` and the `go.mod` and `go.sum` of each module `go.work` uses, or, in a head that has no `go.work`, such as one after a root-module fold, the root `go.mod` and `go.sum`.
A file or a target of this repository that they come to need and the tree lacks fails `//tools/moves/registry:gazelle_cache`, with Bazel's error naming it; the repair is in `registry_head_files` of `tools/moves/registry/inputs.bzl`.
It also holds an empty `BUILD.bazel` at each other package of the head, as `@legion_workspace_packages` (`bazel/go/workspace_packages_repository.bzl`) lists them, and at no other directory, so a macro of the root package that reads that list, such as `private_name_tests`, loads in the tree as it does in the head, and a glob stops at the head's package boundaries.
The tree's `.bazelrc` is the head's with one more line, which lets a glob match nothing, since the tree lacks most of the files that the root package's globs match.
On that tree a `bazel_format` map moves a package the test adds to the `tools` module, and the declared comparison regenerates the move's head with the tree's `//:gazelle`, with downloads off; the same comparison with git alone on `PATH` refuses the map with `no-bazel-tool`.
`//tools/moves/registry:gazelle_cache`, a build action, builds the tree's `//:gazelle` once with that sealed Bazel and keeps its disk cache, and vendors the two repositories whose fetch compiles a program: hermetic_cc_toolchain's `zig_config`, its Zig launcher, and Gazelle's `bazel_gazelle_go_repository_tools`, the Go programs that its `go_repository` runs.
Its `VENDOR.bazel` pins both, so the nested Bazel uses them as they are, and fails where one is missing.
Each map's nested Bazel uses the two as the head built them, also for a merged-range entry with another tree: they only help to build `//:gazelle`, and the `//:gazelle` that writes the map's files comes from the entry's own tree.
`format_report` and `registry_format_test` each copy that disk cache to private writable regular files, so Bazel can refresh their timestamps without changing the declared producer, and link the vendor directory without copying it.
Their nested builds reuse cached `//:gazelle` actions and compile none of those programs.
The fixture requires disk-cache hits when `LEGION_REGISTRY_GAZELLE_CACHE` supplies the cache; without it, the fixture still checks regeneration, map selection, repository-cache immutability and the missing-tool refusal.
The test gives no repository contents cache: a nested build with `--repo_contents_cache` waits in a repository fetch until the test times out.
The action's inputs are that Bazel, the tree, its repository cache and its module tree alone (`tools/moves/internal/gazellefill`), so a change to a file of the tree, such as the head's module graph or pins, or a package added to or removed from the head, runs it again, and no other change does.
Bazel keys each cached action on its inputs, so a tree whose module graph differs builds what the disk cache lacks, or fails offline.
The test reads these declared inputs in the sandbox, not the live Git checkout.
Set `CI_COMPARISON_KIND=none` only for a run with no comparison base; it skips the comparison, not the registry unit tests.

## Take `main` forward in a move

An ordinary merge of `main` into the move leaves `main`'s new files under the old path and its new callers on the old import path.
Apply the map again to `main`'s new tree instead:

```bash
git fetch origin
legion-carry apply <id> origin/main     # jj: legion-carry apply <id> 'remote_bookmarks(exact:"main", exact:"origin")'
git commit --no-edit                    # the merge of main into the move: parents the move, then main
```

In jj, `apply` leaves the merge itself as `@`, ready for `jj describe` and `jj new`.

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
   In a Legion issue pod, run that whole-module `go build ./...` where your deployment's instructions send heavy work (`packages/daemon/internal/prompts/roles/pod.md`), never in the pod; `go vet` of the packages P changes and one package's TypeScript typecheck stay in the pod.
   The merge queue finds a conflict or a broken build only between queued entries, and removes whichever is behind; this check finds both while P is not yet queued, so M waits for P rather than breaking it.

2. **P merges** at whatever head its own review approves.
   Nothing pushes to P for the move, and P never contains M.

3. **M takes `main`** with `legion-carry apply <id> origin/main`, committed as the merge of `main` into M (above).

4. **M's reviewer approves the refreshed head by its SHA**: the refresh rewrote files P added.

5. **Again**, steps 1 to 4, until no approved or queued priority pull request is broken by M.
   Then M enters the queue.

6. **The others carry** over M after it merges, with M's map read from `main` (below), a pull request labelled `priority` later included.

One race is left: a P approved after M's last check is overtaken.
M lands first and P carries over M with a review of its carried head; P's merge-group run builds P on `main` with M and fails until it does, so nothing broken reaches `main`.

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
Outside the Legion procedure, `legion-carry` also makes an ordinary merge if the target added no map.

| Exit | Meaning | What to do |
| --- | --- | --- |
| 0 | Clean: the merge is made with parents H then U (under jj, the merge is `@-` by default) | If you used `--no-commit`, finish the merge; then push it as you push the branch. |
| 1 | Refused or failed before anything was written | Do what the `Next:` line says, and run it again. |
| 2 | Conflicts left for you: exactly the paths git's merge leaves conflicted, and a companion beside each unresolved patch conflict | Resolve them: under git each path is staged with stage 2 your branch (moves applied) and stage 3 the target, and the markers show the target's side first; under jj `@` is the merge and holds a jj conflict at each path, which `jj git push` refuses, whose target side is labelled `legion-carry: the target, <target>` and whose branch side is labelled `legion-carry: your branch with the moves applied` or with the merge's own description (jj picks per conflict which one it shows as the snapshot), and `jj resolve --tool :ours <path>` takes your branch's version and `--tool :theirs` the target's; at a repaired patch path, stage 3 and the target side hold the target with the patch's change, and at a companion they hold the patch postimage, so reconcile a companion into its real path and remove it ("Patches after a kind transform", above). |
| 3 | Failed after writing began | Run the commands the `Next:` line names to undo what was written. |

A file split merged whole that conflicts (`legion-carry: MERGED WHOLE [conflict]: map <id>: <shared path>: ...`, "A file split", above) leaves one conflicted file at the shared file's path, as the merge before the move does, and none of the map's entry files.
Resolve that file whole, and under git `git add` it.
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

For a Legion merge-forward, treat exit `2` as a conflict only if a line of output starts with `legion-carry: CONFLICT:`.
Otherwise, handle it as a failure and read the last `Next:` line.

In a Legion merge-forward, finish an existing merge if the last `Next:` line says the merge is made or is `@`.
Run the commands that line gives, then return to the shared procedure to describe the merge and resolve any conflicts.
If the line instead gives a recovery command, run it and retry once.
An `abandon` command from this recovery applies only to commits created by this merge attempt.
If no `Next:` line gives a command or the retry fails, report the output to the architect and stop.
Do not use a plain merge in place of a failed move.

Each refusal prints `legion-carry: REFUSED [<kind>]: <subject>: <reason>`, then `Next: <command or edit>`: a dirty tree, a merge, rebase, cherry-pick or revert in progress (checked before any jj command in a colocated jj workspace), a criss-cross history with several merge bases, a `--base` the branch adds no commit past (`base-holds-branch`), maps whose order history does not give (`unordered-move-map`), and a branch that already holds a file where the move puts one (`occupied-destination`) among them.
A `--base` run also prints the base's commits the target does not hold, which it treats as already in the target.
Checkout discovery and Git-store command errors quote paths, arguments and command output with ASCII escapes, for example `caf\u00e9`.
The commands in `Next:` keep the original path characters so that you can paste them into your shell.
A refusal while transforming B says it is about the merge base and gives `legion-carry -C <root> [--base <B>] <P> && legion-carry -C <root> [<target>]` with the run's own checkout, `--base` and target, where P is the parent of the commit that added the map; carrying to P first moves the merge base past it.
When P itself cannot take the map, no tree the map applies to exists, and the refusal says to merge the target by hand.
A refusal of the map itself (`unsupported-kind`, a `go_decl_extract`'s `invalid-map`, a file split's `bad-move-map`) is printed as it is, since no tree takes that map.
A file split adds `splitter-failed`, `malformed-split`, `split-outside-writes` and `bad-move-map` ("A file split", above).
A `go_decl_extract` parses the tree, discovers moved declarations, analyzes the move, then generates edits.
Each stage lists every offending line it finds before the next stage; the carry transforms B before it transforms H.
It refuses the breakages it models; a rarer one, such as an anonymous struct type with unexported fields inside a moved declaration, shows as a `go build` or `go vet` error in the carried tree, so build and vet after carrying across a Go move.
Common refusals include:

- A moved declaration uses one the map leaves (`unmoved-dependency`).

- The old package uses a private member of a moved type (`private-method`).
  An unresolved selector whose name matches such a member also stops the carry (`unresolved-member`).
  A moved name the type check cannot bind for certain, such as a key of a literal whose type it cannot read, or a name in a function literal it does not reach, stops the carry too (`unresolved-reference`): qualify the reference or move it by hand.

- The old package constructs a moved struct with positional values (`unkeyed-literal`).

- A test adds a method to a moved type but remains in the old package (`test-method`).
  A test calls a test-only declaration that ends up in a different package (`moved-test-dependency`).

- A declaration shares a `type` or `const` block with a name the map leaves (`grouped-declaration`).

- A moved declaration is in a file with a build constraint (`build-constrained`) or uses cgo (`cgo`).

- The destination already holds other content or a moved name (`occupied-destination`).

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

## See what the specifier pass reads

`legion-carry specifiers` prints, one JSON object per line, each relative specifier of the TypeScript and JavaScript files of a commit's tree, and where the specifier pass of a `file_rename` resolves it in that tree.
Before a TypeScript move, run it on the revision the move applies to, with the move's sources and the paths its `reads` selects, to see which files each specifier resolves to:

```bash
go -C tools run ./moves/cmd/legion-carry specifiers -C "$PWD" HEAD -- packages/dispatch docs/site/media
```

It reads the tree of the revision it is given (default `HEAD`), and the paths after `--` select the files at or under them (every file when none is given), each relative to the repository's root.
The lines come in file path order, then in source order.
Each line holds `file`, `form` (`import`, `export`, `import-call`, `import-type`, `import-equals`, `require`, `new-url` or `mock-module`), `start` and `end` (the literal's byte range, quotes included), `text`, `quote` and `value`.
A module specifier (`"api":"module"`) adds `tsconfig` (the importer's own `tsconfig.json`, `""` for none), `configErrors`, `typescript` and `bun` (what each API resolves it to), and `targets`, their union.
A `new URL` (`"api":"url"`) adds `url` (the URL it resolves to, relative to the tree's root, `""` for none) and `targets`, the file or directory it names in the tree.
A line with two targets names files that a move must keep together: a move that takes them apart is refused as `ambiguous-specifier`.
A file TypeScript cannot parse is one line, `{"file":…,"diagnostics":[…]}`, and a file the pass refuses for another cause (a file TypeScript's parser runs out of stack on, a path or a specifier's literal that is not valid UTF-8, or a UTF-16 byte-order mark) is one line, `{"file":…,"refused":"…"}`, with the refusal's reason.
The command exits 1 after it prints every line when it prints either, and a carry refuses such a file as `unscanned-module`.
It needs Bun on `PATH`, as a carry does.

`tools/moves/internal/transform/testdata/specifiers` is its fixture: one importer for each form and each case of the pass, and `expected.jsonl`, what the command prints for it.
Its `README.md` lists the rows and says how the test checks them.
