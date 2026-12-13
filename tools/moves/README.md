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

## Build `legion-carry`

The worker image holds `legion-carry` at `/opt/legion/bin/legion-carry`, with buildozer and buildifier beside it, all on `PATH` and built from the `tools/` module at the commit of its build.
It also installs the Bazelisk launcher selected by the `bazelisk` row of `.github/ci-tools.yaml` as `bazel` on `PATH`; it follows the carried checkout's `.bazelversion`.
Workers use these binaries from their pinned image when that image's source commit includes the required operation.
The presence of `legion-carry` alone does not prove that.
Build the tools yourself when the pod has no `legion-carry`, when that binary refuses a map as `unsupported-kind`, or when it refuses a map that `main` holds as `bad-move-map`, with a reason that says the map's kind is none of the kinds it knows, or that the map is not the manifest schema because of an unknown field.
Also build them when a map needs `bazel_format` and the image lacks matching buildozer or buildifier.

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
A carry or a move that reads TypeScript or JavaScript files needs Bun on `PATH`.
Its first run installs TypeScript from the `bun.lock` embedded in the binary into `legion-carry/` under your user cache directory, with `bun install --frozen-lockfile`, which checks it against the hash the lock records and reads npm's registry once.
It computes the merge without your global and system git configuration and attributes, so no merge driver, rename setting or conflict style of yours changes it, and it keeps only the `GIT_SSH*`, `GIT_ASKPASS`, `GIT_TERMINAL_PROMPT`, `GIT_TRACE*` and identity variables of your environment for that.
In a Git checkout, the carry writes and commits with your Git configuration, including signing, hooks and filters.
In a jj workspace, it uses the name and email from jj for the merge commit.
It does not run Git commit hooks or use jj's signing configuration.
In a partial clone a blob the merge needs is fetched with the repository's own configuration alone: for a private repository, set its credential helper in the repository (`git config credential.helper <helper>`).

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

- `symbols` is for a `file_rename`'s references written relative to a module, as in `.github/go-legs.yaml`.
  Without `symbols_scope`, a key is rewritten at every match at a path boundary in every target, whichever module the text is about.
  With `"symbols_scope": "module"`, a key is rewritten only in text relative to the sources' module: the directory of the nearest `go.mod` at or above the sources.
  Source paths and import paths are rewritten everywhere as before; only the `symbols` keys are scoped.
  A `.yaml` or `.yml` target is module-keyed when one of its top-level keys names a module directory, the root module's being `.`; a top-level key is the text before the first `:` of a line that starts with no space, tab, `#` or line end, trimmed of spaces and of one pair of matching quotes.
  In a module-keyed file a key is rewritten only in the section of the sources' module, from its top-level key to the next top-level line; every other top-level section, whether its key names a module or not, and the lines above the first top-level key are left alone.
  A `#` comment line at column 0 ends no section: it stays in the section above it.
  In this legs file, a scoped map that moves `packages/envoy/internal/redact` to `packages/envoy/redact`, with `"symbols": {"internal/redact": "redact"}`, rewrites only the last line, the envoy section's, to `- redact`, and leaves the daemon section's line as it is:

  ```yaml
  packages/daemon:
    daemon-go:
      1:
        - internal/redact
  packages/envoy:
    envoy-go:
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

- `destinations` names the directories the entries go to, which hold the entries alone: a tree whose destinations already hold a file the split does not write is refused.

- `splitter` is the command that splits the file.
  It runs from a copy of the map's registry directory as `main` holds it, never as the branch holds it, so the registry directory holds the splitter's source beside `manifest.json`.
  It runs with `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOWORK=off` and `-trimpath` added to `GOFLAGS`, so a Go splitter builds from what the machine already has and downloads nothing.

- `joiner`, which a map may leave out, is the command that joins a split back into the shared file.
  It runs as `splitter` runs, from the same copy of the registry directory and with the same environment.

- `writes` names the shared file and the entries' directories, not each entry: an entry a branch adds is then in `writes` too.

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
A map that is not a file split the carry can run (more than one shared file, no splitter, an empty joiner, an unknown settle rule) is refused as `bad-move-map`, and a splitter or a joiner that cannot start at all stops the carry with a `FAILED` line naming its command.

The joiner reads a split on standard input as the splitter writes it: a path and a content for each entry, and last the skeleton at the shared file's path, each followed by a NUL byte.
It writes, each followed by a NUL byte, the shared file, then a path and a start line for each entry, in the order it read the entries.
The start line is the line of the shared file, counted from 1 and written in decimal, at which the entry's content starts.
It is deterministic, and the skeleton it reads keeps the real syntax of its file: a Python skeleton, for one, keeps its `import` lines.
`tools/moves/internal/splittest/testdata/join.go` is one: it puts each entry back at the skeleton line that names it.

Where the map names a joiner, the carry joins each split of the merge base's copy and of the branch's, a split of a file with no entry included.
A split that writes the skeleton alone beside files under the destinations finds a tree that is split already: the carry leaves that tree as it is and does not join it.
It refuses the split as `malformed-split` unless the join gives back the copy's bytes and names the split's entries in their order; a joiner that exits non-zero, or writes output of another form, fails the join.
The map test and `legion-carry apply` check each split they make the same way.
Before it splits, `apply` joins a tree that holds the map's entry files: the skeleton and every file under the destinations, in path order.
A tree that holds the whole shared file and no entry file, as a resolved whole-file conflict leaves it (below), splits as it is.

Where the target or the branch moves an entry boundary inside lines that both change, a merge of the entries one by one moves lines between entry files, or between an entry and the skeleton, and adds a conflict that the merge before the move does not have.
So after the merge, and before the settle rules, the carry merges the shared file of such a map whole:

1. The target's whole file is the join of its skeleton and every file under the map's destinations, in path order.
   The merge base's and the branch's are the copies their splits read.

2. The target's and the branch's whole files are each aligned to the merge base's by the hunks of `git diff --histogram -U0`.
   An anchor is an entry start of the merge base that both keep: its line is unchanged on both sides, and each side's joiner names an entry of the same path that starts at that line.
   The start and the end of the file are anchors too, and two entries that start at one line with different paths are two starts.

3. The map merges whole when, between two adjacent anchors, the target or the branch has an entry start that is not one of the merge base's, or lacks one of the merge base's, and both change lines there.
   When no entry start of the merge base is an anchor, that holds for the whole file.

4. Splitting the target's whole file must give back the target's paths under the map, with the same bytes and modes, an executable bit and a symbolic link included.
   Otherwise a layout change of `main`'s, such as a renamed entry file or an entry made executable, would be undone by the split of the merge, with no conflict to show it.

5. The three whole files merge as one file in one `git merge-tree`, the merge base's as the base and the target's first, as the carry's own merge takes them.
   A clean result is split with the splitter, and its entries and its skeleton take the place of the map's paths: a file under the destinations that the split does not write leaves the tree.
   A conflicted result goes to the shared file's path as one conflicted file, whose stages are the three whole files, and every file under the destinations leaves the tree, so the file stands as it did before the move.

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
The carry uses the caller's module proxy, module cache and checksum settings, so populate the cache first for an offline carry or supply a reachable proxy.
A proxy/cache miss or checksum failure stops the carry with Go's diagnostics before writing the checkout.
An enclosing or explicitly selected `go.work` does not affect this operation.
The Go commands also ignore `GOFLAGS`, so an outside `-modfile` cannot redirect their writes.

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
Neither a missing base nor a base with no patch files is accepted.
Each diff section must have exactly one full `index` line, including full zero IDs for new or deleted files.
The carry reads the files from the target's immutable registry tree, never from the carried branch's replacement files.

The order is always the kind transform, then each patch, then `bazel_format` when the map sets it.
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

### Native clock build in CI

`TestNativeClockBuild`, behind the `nativeclock` Go build tag, is the complete clock-closure compile scenario.
It calls the same `newNative` and `rootModule` helpers, then moves clock, testwait and logtest together with one actual `file_rename` map and `bazel_format`.
Root preparation uses the kind-only `module_merge` and records its configuration diff.
The actual root output then comes from a composed `module_merge` plus full-index patch CLI apply, without root `bazel_format`, matching the frozen clock proof.
It checks target names, root-internal visibility, unchanged model visibility and whole-tree native Gazelle parity.
Ordinary formatter tests and the default test target do not acquire this compile.

The slow `envoy-infra-go` job in `.github/workflows/ci-job-envoy-infra-go.yaml` runs its live and native-clock Bazel units on separate matrix rows.
Its job-level `if:` requires the `envoy-infra-go` caller and a selected unit.
Selection fails open when `changes` did not succeed; otherwise `bazel_units` must list `envoy-infra-go/envoy-infra-go` or `envoy-infra-go/native-clock`.
`matrix.unit` lists exactly the selected units, `envoy-infra-go` and/or `native-clock`, with both on fail-open.
With no selected unit the job is skipped before the matrix expands.
`fail-fast: false` keeps either row running if the other fails.
Shared setup runs on each row.
Each unit is a configuration of `.github/ci/configurations.json`: `envoy-infra-go` and `envoy-infra-go-native-clock`, whose source `envoy-infra-go/native-clock` the job names in `CONFIGURED_GROUP_2`.
Each gives its row as its executor's `unit` coordinate.
The image pulls and the live test each require the live row and the live unit's existing presence/fail-open term.
The budget step and native build each require the native row and the native unit's existing presence/fail-open term.
A clock-only selection pulls no image.
The live unit keeps its configuration: its patterns, its flags and the natslive filter the plan derives from its `tag`.
The clock unit has no infra-only filter and runs no existing formatter test again.

The live row keeps the check name `envoy-infra-go / envoy-infra-go-share`.
The native row is `envoy-infra-go / envoy-infra-go-share (native-clock)`.
Each row ends with its own ci-ok report under `if: always()`.
GitHub makes the caller's result, which ci-ok reads, from every row; a failed or cancelled row fails the call.
When the job is skipped under the `envoy-infra-build` caller or with no selected unit, GitHub shows the skipped check under the `name:` expression's text, as daemon-go's legs do.
None of these check-run names is required.

`.github/ci/pull-request-held-back.json` holds the whole `envoy-infra-go` caller on a pull request, so neither row runs there.
Merge groups, the daily run and ordinary dispatches request every configured population, so each of their calls runs both rows.
The unit's fixed target is `//.github/ci/jobs:legion_carry_native_clock`, outside text-checks' `//tools/...` patterns.
Its data edges cover the carry's test and transitive Go sources, including the tagged test file, the native setup/tool/configuration inputs and the infra source tree.
There is no extra path selector or command/ref workflow input.
The caller, unit IDs, per-unit BEP artifact names (`bazel-bep-envoy-infra-go-<unit>-1`), cache keys and ci-ok dependency are unchanged.
No new caller, workflow or required check is added.

The workflow supplies `CARRY_NATIVE_CLOCK_HEAD_SHA` from the event's pull-request head, merge-group head or tested commit, and `TMPDIR` from runner scratch.
The script requires a 40-character lowercase hexadecimal SHA and shallow-fetches that exact public source commit.
The test and the real CLI it builds come from that source, not a pull request's synthetic merge-only checkout.
The old infra tests still use their usual checkout.
Buildozer and buildifier use that source's `tools/go.mod` tool directives through the standard `go mod download` and offline `go build ... tool` route.
The transformed fixture is always the complete pinned `e1d913cca477f8dc94e99aa99fec09691b0d4e78` tree with its actual module merge and full-index configuration patch.
`LEGION_TEST_BAZEL_GRAPH` names the public HTTPS repository; `newNative` owns the frozen SHA and fetches it once through the recorded Git shim.
No current-checkout repository configuration or standalone Gazelle is substituted.

The unit preserves the runner's `HOME`, `BAZELISK_HOME`, pinned Bazelisk launcher and standard Go/Bazel caches from setup-bazel.
It does not inherit the outer checkout's `BAZELISK_VERIFY_SHA256`.
Bazelisk selects and, if needed, acquires the native backend through its normal path from the frozen fixture's own `.bazelversion`.
The scenario records that backend's reported release and install identity, checks its release against the fixture pin, and records its binary SHA256 against Bazelisk's native version/platform download metadata.
Missing programs, fixture source, receipt setup or required repository-cache/disk-cache configuration fail rather than skip, and the failure names each missing input.
An additional native Bazel rc sets `build --jobs=2`; host Go uses `GOMAXPROCS=2` and `GOFLAGS=-p=2`.

Both rows pass `job: envoy-infra-go` to `.github/actions/setup-bazel/action.yml`, so they share cache keys.
The repository cache is restore-only.
The disk cache is restore-only except on a same-repository pull request, where the caller does not run, so neither row saves one.
Where setup-bazel starts the shared remote cache (`.github/ci-notes/ci-caches.md#the-remote-cache`), the lines it adds to the preserved `~/.bazelrc` also give the nested fixture Bazel that cache.
`cache-policy.txt` records only the two local cache-path lines; `runner-bazelrc.sha256` hashes the whole file, remote-cache lines included.

The native test stops only its fixture's Bazel servers, never the outer unit's server.
Go's timeout can end the test before its synchronous `t.Cleanup` expunge finishes, leaving writers alive.
`.github/scripts/prove-carry-native-clock.sh` starts the timed scenario with `setsid` in its own process group.
On exit it lists every live process in that group or whose arguments name a path under its scratch.
This also finds each nested Bazel server, whose output base is under scratch and which runs in its own session.
It sends SIGTERM and waits up to 10 seconds, then SIGKILLs any remaining writers and waits up to 5 seconds.
If a writer remains or listing fails, it keeps scratch and exits non-zero.
A failed scratch removal also exits non-zero.
Cleanup never replaces the script's existing non-zero status.
If the script itself gets SIGKILL, no trap runs: writer termination and scratch removal can stay incomplete until the runner is torn down.

Each row uses its own `ubuntu-24.04-arm` standard runner and its own unchanged 32-minute job limit.
On the native row, the workflow calls `_gh_read_deadline` from `.github/scripts/gh-read.sh` in its own shell, where the actual `Runner.Worker` ancestry is available.
The helper reads that row's start, so live work no longer reduces the native allowance.
The workflow leaves 60 seconds before the whole-job deadline for the action's evidence upload and ci-ok report, then caps the remaining allowance at 1,500 seconds, the configuration's `--test_timeout`.
It passes that fixed absolute deadline to the test as `CARRY_NATIVE_CLOCK_DEADLINE`, so Bazel startup and other time already spent cannot reset it.
An unreadable deadline or an allowance of at most 60 seconds fails by name, rather than skipping the unit or starting a fresh 1,500-second budget.
A configuration's flags are literal (`tools/bazelci/configurations`), so the outer target's own `--test_timeout` stays 1,500 seconds even where less remains; the setup script bounds its own work by the fixed deadline instead (below).
The same 32-minute row limit also covers the job's post steps: the remote-cache drain where setup-bazel started that cache.
The drain waits up to 60 seconds for queued uploads, and the workflow's 60-second reserve does not guarantee that it finishes.
The outer invocation takes the configuration's flags:

```bash
bazel test --config=ci --test_timeout=1500 \
  --test_env=HOME --test_env=TMPDIR --test_env=CARRY_NATIVE_CLOCK_HEAD_SHA --test_env=CARRY_NATIVE_CLOCK_DEADLINE \
  //.github/ci/jobs:legion_carry_native_clock
```

The setup script, `.github/scripts/prove-carry-native-clock.sh`, compiles the tagged Go test binary once.
Before the positive run, it runs that same binary once for each required prerequisite with that one input taken away and every other one present: buildozer, buildifier and Bazel (each absent from a PATH that holds the other native programs), the fixture source (`LEGION_TEST_BAZEL_GRAPH` empty) and the cache configuration (a `HOME` without the runner's `.bazelrc`).
Each quick control must execute `TestNativeClockBuild`, fail before any build, and name exactly its missing prerequisite (`native clock requires <tool> on PATH`, `native clock requires LEGION_TEST_BAZEL_GRAPH: fixture source is not set` or `native clock requires cache configuration: …`), with no skip.
A pass, a skip, a tool-launch error, an empty event stream, an unrelated setup failure or another named prerequisite is not accepted as a control.
The positive native invocation is `go tool test2json -p github.com/sjawhar/legion/tools/moves/cmd/legion-carry -t <binary> -test.v=test2json -test.run=^TestNativeClockBuild$ -test.count=1 -test.timeout=<budget>s`.
Its `<budget>` is the smaller of Bazel's remaining `TEST_TIMEOUT` after setup and the controls, and the seconds left until `CARRY_NATIVE_CLOCK_DEADLINE`, less 60 seconds for event checks and receipts.
The script requires the fixed deadline at startup and fails by name if either bound leaves no positive Go timeout.
Before setup and before each control, it checks the seconds left until `CARRY_NATIVE_CLOCK_DEADLINE`, less the same 60 seconds, and fails by name when too few remain: any at all for setup, and 60 for a control, which runs under a one-minute Go timeout.
It runs each setup step that fetches or compiles (the head's fetch and checkout, the module download, the buildtools build and the test compile) under `timeout` set to those seconds, and names the step that overruns them.
Go's timeout is below both the outer target and whole-job deadlines, allowing time for its goroutine dump and events; GitHub cancellation or work that overruns the reserved margins can still interrupt capture or upload.
Its event reader requires exactly that named scenario to run and pass, with no skipped, failed, extra or absent test result.

The native query is the original one-deep reverse dependencies union changed Go directories, excluding the moved packages.
For both the moved packages plus model and every importer package, it queries all `go_library`, `go_test` and `go_binary` rules.
The two complete target sets are derived from this transformed pinned tree by that native query, not read from a list: the moved packages plus untouched `model`, and every importer package.
A failed query, an empty set or a moved package or `model` with no Go target fails the scenario.
The frozen clock proof recorded 10 moved/model targets and 300 importer targets on the same pinned tree; those counts are a historical baseline kept beside each derived count in `targets/derivation.json`, not a gate.
Each derived set is saved and built whole with `bazel build --keep_going --target_pattern_file=<saved-derived-file>`, keeping its native BEP.
The build's own events must report each derived base target completed successfully with an empty aspect; an aspect-only completion cannot satisfy it.
Immediately before each actual build, after its queries, `states/before-build-<group>/` binds HEAD, index, full working diff and current configuration to that invocation; `states/after-build-<group>/` retains any changes the build generates.
A missing query/build result or nonzero child exit cannot pass.

The existing bazel-test action uploads `bazel-bep-envoy-infra-go-native-clock-1`.
Under the target's undeclared outputs, `native-clock/` holds:

- `commands/<tool>.<id>/command.json`, `stdout`, `stderr`, `exit`, `stdout.exit`, `stderr.exit` and `finished` for recorded CLI, Git, Go, Bazel and buildtools children, including children the real CLI starts.
  Both stream writers are waited on by PID and must succeed; a failed evidence write cannot return command success.
  Commands retain their complete argv, cwd, times and allowlisted effective policy, not a full environment or process listing.

- `controls/<prerequisite>.jsonl`, `.stderr`, `.exit` and `.accepted.json` for each missing-prerequisite control, and `native-events.*` and `events-accepted.json` for the positive scenario.

- `maps/` and `states/<stage>/` for actual maps and patches, commit/index/tree identities, status, full generated diffs and original/native-generated module and Bazel configuration states.

- `targets/clock-build-*.txt` and `clock-build-*.bep.json` for each complete derived set and its build, with `targets/derivation.json` (derived counts, targets by package and the historical baseline) and the derivation's inputs, `targets/importer-rdeps.txt`, `changed-go-directories.txt`, `emptied-go-directories.txt` and `importer-packages.txt`.

- Source identity, selected tool/module pins, actual tool build information and binary/SDK hashes, plus explicit compile/cache policy.
  `compile-policy.txt` records the actual exported `GOMAXPROCS`, `GOFLAGS`, `GOTOOLCHAIN`, `GOWORK` and `GOENV` values, not an environment dump.
  `native-bazel.txt`, `native-bazel-metadata.txt` and `native-bazel.sha256` identify the fixture-selected backend independently of the outer checkout's backend.
  The runner's own `.bazelrc` is hashed (`runner-bazelrc.sha256`), not copied, and only its two local cache-path lines are kept (`cache-policy.txt`), so authentication configuration is not published.

When both units are selected, two physical standard runners run instead of one.
The conservative ceiling is 64 ARM runner-minutes instead of 32.
At the observed gross rate of USD 0.005/minute, that is USD 0.320 instead of USD 0.160 per caller execution, a ceiling rather than a prediction.
For observed live-only, native-only and both-unit attempts `L`, `N` and `B`, runner attempts go from `L+N+B` to `L+N+2B`.
One execution is a sample, not a p90 or a worst-runner margin.
Run this compute-bearing scenario in CI only, never in an issue pod or a builds Job.


## Make a move

1. Write the map, with a split's splitter and the joiner it names beside it, and commit them alone.

2. Make the moved files with the map: `legion-carry apply <id>`, then commit what it left (`git commit`, or `jj describe` and `jj new`).

3. Commit nothing else: the head must be exactly the map applied to its merge base.
   A generated file whose text names a moved path is rewritten by the map itself (list it in `non_go_targets`, and a module-relative name in `symbols`, with `"symbols_scope": "module"` where another module's text names the same path);
   regenerating it by hand fails the map test when its output differs.

The move's own map test is `TestRegistryMoves` (`tools/moves/registry/registry_test.go`).
CI's text-checks job runs it with the rest of the tools module.
On a pull request, a local run or a manual run outside `main`, the test checks the whole branch head.
For each added map, it applies that map to the head's merge-base tree with `origin/main`.
It compares the generated tree with the head, excluding the map's own registry directory.
Run it yourself with `go -C tools test ./moves/registry -run TestRegistryMoves -count=1 -v` after `git fetch origin main`.
In jj, resolve any conflicts and run `jj new` before the test, so the move commit is the working copy's single parent.
On a merge group, text-checks points `origin/main` at the commit of `main` under the group.
The registry test checks each registry-changing commit on the group's first-parent line against that commit's first parent.
It does not include unrelated edits from another pull request in the move's comparison.
For a manual CI run on `main`, text-checks points `origin/main` at the supplied base.
That base must be on the tested commit's first-parent history.
The registry test checks each registry-changing commit against its own first parent.
A map `main` has merged is never edited: fix one with a new move.

## Take `main` forward in a move

An ordinary merge of `main` into the move leaves `main`'s new files under the old path and its new callers on the old import path.
Apply the map again to `main`'s new tree instead:

```bash
git fetch origin
legion-carry apply <id> origin/main     # jj: legion-carry apply <id> main@origin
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

On the merge-forward wake, use a checkout with no changes of its own.
In a jj workspace, start with an empty `@` on the branch head.

For a Legion merge-forward, use the pull request's current base, not necessarily `main`.
Read its branch name with `gh pr view <n> -R <owner>/<repo> --json baseRefName -q .baseRefName`.
Set `ref` to that name, and fetch it with `jj git fetch --remote origin --branch "exact:$ref"`.
Use the Git store from `jj git root` to find the merge base of the issue bookmark and `origin/$ref`.
From that commit to each tip, list added `tools/moves/registry/*/manifest.json` paths with `git diff --no-renames --name-only --diff-filter=A`.
For the jj commands below, set `target=$(jq -n --arg ref "$ref" '$ref')@origin` so a branch name with revset punctuation stays quoted.

When a case below needs the tool, select the binary on `PATH`:

```bash
bin=$(command -v legion-carry) || bin=
```

If `bin` is empty, [build it from cybermonklabs/legion's `main`](#build-legion-carry) before you run the command.
If the selected binary refuses a map as `unsupported-kind`, or refuses a map that `main` holds as `bad-move-map` with a reason that says the map's kind is none of the kinds it knows or that the map is not the manifest schema because of an unknown field, build it the same way and run the same command again with the new `"$bin"`.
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
"$bin"                       # target: origin/main under git, main@origin under jj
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
