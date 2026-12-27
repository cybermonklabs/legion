# A trace of what testkeys parses, type-checks and opens

`testkeys` counts the packages it analyses and prints that count.
This trace counts them from outside the tool, so a claim about how much a run analysed rests on something the tool does not write.

`goroot-trace.patch` adds four calls to the Go toolchain's source, and one package that writes them out.
`build-traced-testkeys.sh` copies that source to a scratch directory, applies the patch to the copy and builds `tools/testkeys` against it.
The tool's own source is read as it stands.
Each added call appends one line to the file `TESTKEYS_TRACE` names, and writes nothing when the variable is unset or empty.

```bash
tools/testkeys/check/trace/build-traced-testkeys.sh /tmp/testkeys-trace   # prints the binary's path
cd tools
TESTKEYS_TRACE=/tmp/testkeys-trace/run.tsv /tmp/testkeys-trace/testkeys-traced \
  keys -store /tmp/testkeys-trace/store ./packages/envoy/internal/cistore
```

A second run of the script with the same Go toolchain and the same patch keeps the patched copy and builds the binary again, so an edit to the tool costs one build.
A copy that no longer holds the whole patch, after a hand edit, is named and refused rather than built against.
`traced-build-note.txt` in the scratch directory names the Go version, the toolchain it was copied from, and the patch with its SHA-256.

## The records

Each line is tab-separated, written whole under a mutex: a `parse` or `check` line as the call begins, an `open` line once the open has succeeded.

| line | from | means |
| --- | --- | --- |
| `parse<TAB><filename>` | `go/parser.ParseFile` | the parser was given a file |
| `check<TAB><package path><TAB>bodies` | `go/types.(*Config).Check` | the type checker was given a package, bodies included |
| `check<TAB><package path><TAB>decls` | `go/types.(*Config).Check` with `IgnoreFuncBodies` | the type checker was given a package, declarations alone |
| `open<TAB><name>` | `os.openFileNolog` and `os.openDirNolog` | the `os` package opened a file or a directory |

A `parse` line does not mean a file was read: `ParseFile` takes source that is already in memory, which is how the tool parses the files it hashed.
A `check` line is one call, whatever the number of files in it, so the count of `check` lines is the count of packages the run type-checked.
An `open` line is written after the open succeeded, so a lookup that misses — a record the store does not hold — writes nothing, and every line names a file the run read or wrote.

The trace file is opened at the first line through the `syscall` package, which no patch here instruments, so the trace neither records itself nor calls back into the patched `os`.
It is opened once: a path that `TESTKEYS_TRACE` names later in the same process is not read again.
When the open or a write fails, the patch writes one line to standard error, beginning `testkeys trace:`, and drops every line after it; it never fails the program.
`TESTKEYS_TRACE` must name a regular file, which the trace appends to; a second run with the same path adds to the first run's lines.

## What the trace cannot see

- **The `go list` subprocess.**
  The tool reads the packages of a binary by running the `go` command, which is another process, and the `go` command in the patched toolchain is the one the Go release ships, not a build of the patched source.
  `go list` parses every package's metadata on every run, in both arms of any comparison, and none of that work is in the trace.
- **Any other subprocess**: `git`, the C compiler the tool asks for a file's dependencies, and whatever those read.
- **Work that reaches neither function.**
  Type checking entered through `types.NewChecker` and `Checker.Files` rather than `(*Config).Check` writes no `check` line; parsing entered through `ParseExprFrom` writes no `parse` line; reading a package's exported API from export data (`gcexportdata`) parses nothing and writes nothing.
- **Opens that do not go through `os.openFileNolog` or `os.openDirNolog`**: a file opened through `os.Root` or removed by `os.RemoveAll`, which use `openat`, a file opened by the `syscall` package itself, and a file mapped or read through a descriptor the process already holds.
- **How much of a package was checked**, how long anything took, and anything about another process writing to the same trace file.

The patch is for a unix toolchain: the opens it instruments are the ones in `src/os/file_unix.go`.

## Reading the output

```bash
cut -f1 run.tsv | sort | uniq -c                                  # how many lines of each kind
awk -F '\t' '$1 == "check" { print $2 }' run.tsv | sort -u | wc -l  # how many packages were type-checked
awk -F '\t' '$1 == "check" { print $3 }' run.tsv | sort | uniq -c   # with bodies, or declarations alone
awk -F '\t' '$1 == "parse" { print $2 }' run.tsv | sort -u | wc -l  # how many files were parsed
```

The reads of a store under `DIR` are its record files, whose names are a hex SHA-256 under a two-character directory.
A record that a run writes is first opened under a name of the form `<key>.<digits>`, so the records a run read, rather than wrote, are those whose key has no such line before it.

```bash
awk -F '\t' -v dir="$PWD/DIR/" '
  $1 != "open" || index($2, dir) != 1 { next }
  { name = $2; sub(/.*\//, "", name) }
  name ~ /^[0-9a-f]{64}\./ { key = name; sub(/\..*/, "", key); written[key] = 1; next }
  name ~ /^[0-9a-f]{64}$/ && !(name in written) { print $2 }
' run.tsv
```

## The keys are the tool's own

The patch adds no input to any key: a traced binary and an ordinary one print the same keys for the same tree, platform and build settings.
The store is another matter.
`testkeys` names every record it writes by the SHA-256 of its own executable, so a traced binary and an ordinary one share no record.
Give each its own `-store` directory; a store that both write holds two sets of records.

`build-traced-testkeys.test.sh` beside this file checks all of that, over the module in `testdata/fixture`.
Bazel runs it as `//tools/testkeys/check/trace:build_traced_testkeys_test`, with both binaries as declared inputs: `traced.bzl` builds the traced one against a second Go SDK, which `MODULE.bazel` takes from `go.work` and patches with `goroot-trace.patch`.
Nineteen of its twenty-one checks read what the two binaries do; the last two give the script a scratch directory inside the Go toolchain, which it refuses before it copies anything.
The copy, the patch and the stamp above run only when a developer runs the script, which this file's own run does.
By hand it runs from anywhere, and builds each binary that it is not given:

```bash
tools/testkeys/check/trace/build-traced-testkeys.test.sh --scratch /tmp/testkeys-trace-test
```
