# Brief: the carry's glob destination, with a Go splitter and joiner

## Goal

The carry's `file_split` (tools/moves, command `legion-carry`) must split a Go file into one compilable Go file per part in the same package directory, beside the package's other files, and join them back to the exact bytes.
Later maps use it on `packages/envoy/internal/dispatch/model/model.go`, `.../api/apicode/codes.go`, `.../api/apicode/conditions.go` and `.../api/search.go` (each into `model_<module>.go`-style files in the same directory), and on handler files of later module moves.
This pull request adds the carry support and the splitter and joiner programs, with tests. It adds no map.

## Workspace

- jj workspace: `/legion/scratch/tmp/ws/carry-glob` (at main `b53a7a8dc628`). Use absolute paths, and `jj -R /legion/scratch/tmp/ws/carry-glob` for jj. Do NOT commit, describe, push or create bookmarks: the implementer commits.
- Writable paths: `tools/moves/**` only (and the `BUILD.bazel` files Gazelle writes under it).
- Scratch: only under `$TMPDIR` (mktemp -d), never inside the workspace.

## Read first

- `tools/moves/README.md` whole, especially "A file split".
- A scout's map of the code (file:line at main b53a7a8), with #7997's overlap: read `agent://CarrySplit`.
- `skill://test-driven-development`: write each test first, see it fail for the right reason, then make it pass.

## What exists

- Glob destinations already mostly work: every split path matches destinations through `manifest.MatchAny`/`Match` (segment-wise `path.Match`), and the shared file is excluded by explicit checks. `Parse` does not refuse a glob in `destinations`.
- The one place that treats a destination as a directory is `writesInto` (`internal/carry/whole.go:164-176`): `manifest.Under(w, d)`. With a glob `d` it misses a later map's write that the glob selects.
- Test splitters live in `internal/splittest/testdata/` (`split.go`, `join.go`, `gosplit.go`, `pysplit.go`), embedded by `internal/splittest` (`BUILD.bazel` `embedsrcs`) and written into a registry dir by `splittest.WithRegistry`.
- An open pull request, #7997, rewrites `manifest.Parse`, `Match`/`MatchAny` (into pathspecs), `writesInto`'s signature and parts of `transform/split.go` and the README. Keep your edits to those files small and local so whichever merges second resolves few hunks; prefer new code in new files and in files #7997 leaves alone (`internal/splittest/**`, `internal/testrepo/**`, `transform/split_test.go`, `carry/settle_test.go`, `registry/*`).

## Change

### 1. The glob destination (carry)

- A `file_split` destination may be a glob beside the shared file: `<dir of the shared file>/<pattern>`, where only the last segment holds glob characters (`*`, `?`, `[`), no `**`, and the pattern does not select the shared file itself. Example: sources `["pkg/model/model.go"]`, destinations `["pkg/model/model_*.go"]`, writes `["pkg/model/model.go", "pkg/model/model_*.go"]`.
- Refuse, as `bad-move-map` in `checkSplitMap` (`internal/transform/split.go`, where the split-specific map checks live): a glob destination in another directory than the shared file's, a glob in a segment other than the last, `**`, a pattern that matches the shared file's own name, and a glob character in `sources`. A plain directory destination keeps today's meaning.
- "The files under the destinations" for a glob is each tracked path the glob selects in that one directory, the shared file excluded, in byte order of path: confirm each reader (the already-split check, the occupied check, `MapEntries`, `Rejoin`, the whole-file merge's step 1, settle's owner) gives that, and fix any that does not.
- `writesInto`: a later map's write that a glob destination selects counts as writing the destinations.
- Refusal and progress messages that say "directories" or "entries under %s" read right for a glob too.

### 2. The Go splitter and joiner (programs a map copies into its registry directory)

Two single-file programs, standard library only (a map runs them from a copy of its registry directory with `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOWORK=off` and `-trimpath`, outside any module), each starting with `//go:build ignore` so the `tools` module's build and Gazelle skip them, and `go run <file>` still runs them (checked: `go run` of an ignore-tagged file named on the command line works). Put them where a map author finds them, e.g. `tools/moves/gosplit/split.go` and `tools/moves/gosplit/join.go`, with the package's tests beside them; you choose the exact place and document it in the README.

Protocol: the carry's (README, "A file split"): the splitter reads the shared file on stdin and writes `path\0content\0` per entry, then the skeleton at the shared path; the joiner reads that and writes the shared file, then `path\0startline\0` per entry in input order. Both deterministic; the skeleton split again gives the skeleton alone; join(split(x)) == x byte for byte.

Command lines (`go run` takes every leading argument ending in `.go` as a source, so a non-`.go` argument must come before the shared path):

- splitter: `go run split.go -local <module path prefix> <table> <shared path>`
- joiner: `go run join.go -local <module path prefix> <table> <shared path>`

The table (a file in the registry directory, read relative to the working directory): one line per run, `<part file name> <start declaration>`; blank lines and `#` lines ignored. A start declaration is a top-level name: a func, a type, a const or var name (for a grouped `const`/`var`/`type` block, any name in the block names the block), or `T.M` for a method (receiver type without `*`). A part file name is a base name in the shared file's directory (the entry's path is `<dir of shared>/<name>`). The part name `-` means "from this declaration on, the skeleton keeps the lines". A run begins at the first line of its start declaration's doc comment (or the declaration's first line) and ends just before the next run's start (or end of file). Lines before the first start stay in the skeleton.

One part may have several runs: the real `model.go` interleaves modules (one module's declarations sit in eight separate runs), and the splits must not reorder it, since a reorder breaks every open branch that edits a moved declaration, while the carry takes edits inside a declaration across the split. So a part file holds each of its runs, in file order.

- A table start that the file does not hold is no error (a branch may have deleted it): that run is absent.
- Refuse (exit 1, every problem named on stderr): input that does not parse as a whole Go file; a NUL byte; a build constraint or a cgo `import "C"` in the shared file; a dot import; two table lines with one start; a start inside a declaration group (a parenthesized `const`/`var`/`type` block) that does not begin the group, or two table lines naming one group; a shared file whose import declaration is not the canonical form below (name the first difference, so an author can fix the file first).

Skeleton: the shared file with each run's lines replaced by one line `//carry:part <part file name>` (a directive-style comment, as the repository's `//ci:reads` lines are), followed by the run's trailing blank lines, which stay in the skeleton; and its import declaration reduced to the canonical block of the specs that the skeleton's remaining code uses (blank `_` imports always stay in the skeleton; no import declaration when none remain).

Part file: `package <name>\n\n`, then, if the part's runs use any import, the canonical import declaration of just those specs and a blank line, then its runs in file order, each without its trailing blank lines, separated by one blank line (so the file ends in one newline and is gofmt-clean).

Join: the joiner reads the same table. For each part it reads the body (the part file after its header: package clause, blank line, optional import block and blank line), cuts it into runs at the declarations that the table names as that part's starts (a run begins at its start declaration's doc comment), and puts the k-th run in place of the part's k-th `//carry:part` line in the skeleton. It rebuilds the shared file's import declaration as the canonical block of the union of the skeleton's and every part's specs (deduplicated by line text). The start line it reports for an entry is its first run's. A part whose header is not that form, or whose runs do not match its markers in number, fails the join (exit 1, naming why), so the carry merges that map entry by entry: a later edit of a part can make that happen, which is the carry's fallback, not an error of the split.

Which imports a run uses: walk its declarations' AST (parsed with object resolution on, the default) for selector expressions whose `X` is an identifier with `Obj == nil` (so a local variable of the same name does not count) and whose name is the import's local name: the explicit name of a named import, else the name Go assumes from the path (last element; drop a `vN` major-version element and a `go-` prefix and `.vN` suffix as goimports' `importPathToAssumedName` does). A wrong guess shows as a compile error of the part in CI, not a silent change.

Canonical import declaration: one parenthesized `import (...)` block right after the package clause and one blank line; groups in this order, each non-empty group sorted by import path then name, groups separated by one blank line: (1) standard library (first path element has no dot), (2) other, (3) paths under the `-local` prefix. Each spec keeps its source line text (a trailing comment included).

The real files and their import blocks (canonical already, with `-local github.com/sjawhar/envoy`): `model.go` (std; local), `apicode/codes.go` (std; local), `apicode/conditions.go` (no imports), `api/search.go` (std; pgx; local).

### 3. README

Update "A file split" in `tools/moves/README.md`: a destination may be a glob beside the shared file, what files it selects, the new refusals; and a short subsection on the Go splitter and joiner (where they are, that a map copies both into its registry directory, the command lines, the table, the `//carry:part` lines, the canonical import rule and its refusal, that each part compiles on its own). One sentence per line, as the file is written. No history, no issue keys.

## Tests (extend what exists; each with a failing control you see first)

- `transform/split_test.go` (`TestSplitTransform`): a split into a glob destination beside the package's other files leaves those files alone; a selected file the split does not write is refused (`occupied-destination`); an entry outside the glob is refused; each new `bad-move-map` row.
- `carry/split_test.go`: a carry across a glob-destination split, entry by entry and merged whole, and the `writesInto` case (a later map writing a path the glob selects gives NOT MERGED WHOLE).
- The Go programs: a test (in the programs' package, embedding them, building each once into a temp binary rather than `go run` per case) that, on a fixture file with several runs, `-` runs, a grouped const block, a method run, named and blank imports and a local variable that shadows an import name: join(split(x)) == x; the skeleton split again is the skeleton alone; the skeleton and every part parse, are gofmt-clean, and together compile as one package (write them with a `go.mod` into a temp dir and run `go vet` there, with `GOFLAGS=-mod=mod GOPROXY=off` and only standard-library imports in the fixture, or `go/types` with the source importer); each refusal above with its message. And one end-to-end carry test that applies a map using these programs (copied into the registry dir as a map author would) through the carry, carries a branch's edit inside one run to its part file, and a branch's new import.
- Follow the existing Bazel test patterns for tests that run `go` (see `internal/splittest/BUILD.bazel` and the carry tests' BUILD targets).

## Checks you run (pod limits below)

- `go -C tools test ./moves/... -run '<your test names>' -count=1` while iterating (name the tests; never a whole-module run).
- `gofmt -l tools/moves`, `go -C tools vet ./moves/...`.
- After adding or moving a Go file: `bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 --sandbox_default_allow_network //:gazelle -- tools/moves` from the workspace root, then `bazel --output_user_root="$TMPDIR/bazel" shutdown`. If it passes 3 minutes, stop it and report.
- One named Bazel test of a target you changed, with the same bounds: `bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 --sandbox_default_allow_network //tools/moves/<pkg>:<target>`, then shutdown.

## Limits

- Shared pod, 2.5 CPUs: one compile, test or build at a time; no `&` loops; no `go build ./...`, `go test ./...` or `go vet ./...` over the whole `tools` module; nothing that compiles `packages/envoy/internal/dispatch/api`.
- Comments: "Comments and guides hold what the code cannot show, such as an outside constraint or a reason that a reader might undo. A comment never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO: delete such a line where you find it. A link to an outside source, such as an upstream bug, stays. Evidence and history go to Dispatch, commits and pull requests."
- No issue key (such as `INFRA-123`) in any file.
- Report: what you changed (files), each test name with its failing control and its pass output, the gofmt/vet/gazelle results, and any design point you decided differently from this brief and why.
