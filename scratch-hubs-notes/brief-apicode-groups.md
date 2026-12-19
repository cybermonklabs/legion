# Brief: group apicode's refusal codes and conditions by module

## Goal

`packages/envoy/internal/dispatch/api/apicode/codes.go` (1,009 lines) and `conditions.go` (928 lines) hold every module's refusal codes and conditions in `var (...)` blocks grouped by API version or by kind of condition, so changes of many modules edit them.
A later move splits each file into one file per module in the same package (`<module>_codes.go`, `<module>_conditions.go`) with the carry's `file_split`, which cuts only between whole top-level declarations.
This hand pull request makes that possible: it cuts each `var` block that holds names of several modules into blocks of one module each, so each block belongs to one module.
It changes no name, no constructor call, no status, no condition text and no answer: only which block a declaration sits in, the block's doc comment, and gofmt's alignment.

## Workspace

- jj workspace `/legion/scratch/tmp/ws/apicode-groups` (main `b53a7a8dc628`). Absolute paths; `jj -R /legion/scratch/tmp/ws/apicode-groups` for jj. Do NOT commit, describe, push or create bookmarks.
- Writable: `packages/envoy/internal/dispatch/api/apicode/codes.go` and `conditions.go` only. Scratch under `$TMPDIR` (mktemp -d).

## Read first

- `AGENTS.md`, `packages/envoy/AGENTS.md`, `packages/envoy/cmd/dispatch/AGENTS.md`, `packages/envoy/ARCHITECTURE.md` ("The Dispatch server").
- The module notes `.dispatch/architecture/dispatch-*.md`: the module id is the note's name without `dispatch-` and `.md`; `paths:` says which packages each module owns.
- A scout's assignment of each block and name to a module (judged by name and doc comment, `[J]` marks judgment calls): `local://hubs-go-research.md`, sections 2 and 3. Read it with the `read` tool.

## Change

1. Assign every name in every `var` block of both files to one module (a module note id). Start from the scout's lists; settle each `[J]` and check a sample of the others by their users: `git -C /legion/scratch/tmp/ws/apicode-groups grep -n 'apicode\.<Name>\b' -- packages/envoy` and the module that owns the referencing files' packages (handlers in package `api` belong to the module whose routes they serve; read the route file names and the scout's notes). Codes of the platform module (shared request/answer refusals, such as `InvalidJSON`, `RequestTooLarge`, `KeyReused`) stay in the files' base part. Where a name truly serves several modules, give it to `platform` and say so in your report. Rewrite/Define names go to the module whose note claims the Rewrite/Define package (find it in the notes' `paths:`).
2. In each file, replace each mixed block with consecutive blocks, one per module, in module-id order, each block's names in their present relative order (alphabetical today). Keep a block that already holds one module's names as it is. Each new block gets a doc comment: the original block's comment, kept true for that block (a sentence that names a declaration now in another block moves with it or is reworded), so each block reads alone after the later split puts it in its module's file.
3. Keep the types, constructors and machinery (`Code`, `all`, `All`, `declare`, the five constructors, `Condition`, `Refusal`) where they are, at the top of each file.
4. Write, outside the repository (under `$TMPDIR`, and report its path), the later move's table for each file, in the carry Go splitter's format: one line per run, `<part file> <first declaration name of the run>`, where a run is a maximal stretch of consecutive blocks of one module after your edit, part files named `<module>_codes.go` / `<module>_conditions.go`, and `-` for the platform runs that stay in `codes.go` / `conditions.go`. Lines before the first run (the machinery) stay in the base file without a table line.

## Proof (each one run, its output in your report)

- `go -C packages/envoy build ./internal/dispatch/api/apicode/ && go -C packages/envoy vet ./internal/dispatch/api/apicode/ && go -C packages/envoy test -count=1 ./internal/dispatch/api/apicode/` from the workspace root (this package compiles in seconds and pulls in no `internal/dispatch/api`).
- `gofmt -l packages/envoy/internal/dispatch/api/apicode` prints nothing.
- The set of declared names, each with its right-hand side, is unchanged: a script that parses both files at main (`jj file show -r 'main@origin' <path>`) and at your tree with `go/parser` and compares the multiset of `name = expression` pairs (expression as source text) prints no difference; and the multiset of doc-comment-free lines minus `var (`/`)`/blank lines is unchanged apart from comment lines. Put the script under `$TMPDIR` and report its output.
- `All()`'s order changes; say which readers of `All()` depend on its order (the scout found `openapi.go:1120` builds a map, and `codes_test.go` uses the order only for which code a clash message calls earlier). Read each reader and report.
- Do not run anything that compiles `internal/dispatch/api` or `cmd/dispatch`: the implementer runs `openapi --check` in a build Job.

## Limits

- Shared pod: one compile at a time; no `go build ./...`/`go test ./...` over a module; nothing that compiles `internal/dispatch/api`.
- Comments: "Comments and guides hold what the code cannot show, such as an outside constraint or a reason that a reader might undo. A comment never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO: delete such a line where you find it. A link to an outside source, such as an upstream bug, stays. Evidence and history go to Dispatch, commits and pull requests." Existing comments that quote a Dispatch issue are not yours to rewrite unless your edit touches that comment.
- No issue key in a comment you write.
- Report: the module of every name (a table file under `$TMPDIR`, path in the report), each judgment call and why, the two table files, the proof outputs, and the readers of `All()`.
