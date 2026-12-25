# testkeys

`testkeys` gives each test function of a Go test binary a key that changes only when something the test uses changes.
A comment edit, a reformat, or an edit to code the test cannot reach leaves the key as it was.
A test whose key is unchanged since a run that passed could be skipped; nothing skips a test yet, and every result `testkeys` writes is a candidate that no job reads.

## Commands

```bash
go run ./testkeys keys -store DIR ./packages/envoy/internal/cistore
go run ./testkeys explain -store DIR -against COMMIT [-records FILE | -target LABEL] ./packages/envoy/internal/cistore [TestName]
go run ./testkeys check -store DIR ./packages/envoy/internal/cistore
go run ./testkeys record [-marks] [-alone] -o FILE -- BINARY [ARGUMENT]...
go run ./testkeys ci -target //pkg:pkg_test -bep FILE -reports DIR -bazel-query FILE -commit SHA -store DIR
```

Run them from `tools/`, or with `bazel run //tools/testkeys -- …`.
A package is a directory from the repository's root: `BUILD_WORKSPACE_DIRECTORY` under `bazel run`, and otherwise the top level of the current Git checkout.
`-tags` names the build tags of the test binary, and each `-setting` a build setting the go command does not see, such as a Bazel `x_defs` value.

- `keys` prints the key of each test and subtest, or why it has none, and the tests that share state (below).
- `explain` computes the keys at `-against` (and at `-at`, by default the working tree) and names what changed for each test whose key changed: a setting, the init order, a declaration it reaches, the method set of a type that reaches an interface, or a reflective call. With the records of a run at `-against`, from `-records` or from the stored passes of `-target`, it also names each path a test used then that differs now.
- `check` computes the keys from the store and from nothing and fails when they differ.
- `record` runs a test binary under strace and writes what each test used (below); `-marks` is for a binary that marks its tests, and `-alone` runs each top-level test in a process of its own.
- `ci` reads one Bazel Go test target's Build Event Protocol file, test reports and records, writes a table to the job summary, and stores a candidate pass, with what the test used when its run recorded it, for each test that ran and passed.

`-store` names a directory, or the HTTP address of a bazel-remote cache.

## What a key covers

The analysis reads the files the go command lists for the test binary and type-checks them.
It stores one summary for each package, under the hash of the package's files and of the summaries of what it imports, so an unchanged package costs a lookup.
A key covers:

- the build settings of the binary (`GOOS`, `GOARCH`, `GOFLAGS`, `GOEXPERIMENT`, the tags, the Go version of each package's module, the binary's default `GODEBUG`, the workspace and module versions), and the files of the checkout that decide how Bazel builds and runs Go tests;
- the order in which the binary's packages initialize, with the initializers that can do more than build a value, an initializer that can panic included;
- each declaration the test reaches, by the hash of its syntax without comments or positions, with the compiler directives that apply to it and the bytes of the files it embeds;
- each type whose values reach an interface, with the hash of its value and pointer method sets;
- the code the test can call through an interface, and, when it reaches a call of a method chosen by reflection, every exported method of each type that reaches an interface and the types of their signatures, as Go's linker keeps them;
- for a subtest, its parent's own code and the subtests that run before it;
- the bytes of each package's non-Go source files, and what its assembly names: the package's own functions, the symbols of other packages outside the standard library (the Go version decides the standard library's), and, when it includes `go_asm.h`, the package's types and constants.

A test has no key, and so is never reusable, when the binary or a declaration it reaches is outside what the analysis can follow: Go files only a cgo build compiles, a `//go:linkname` or an assembly reference to a declaration no package of the binary has, a package that does not type-check, or a package whose files differ from the files Bazel compiles.

## What a test used

The scheduled full run of `main` (`bazel/full-suite.sh`) runs every test under `--run_under=//tools/testkeys/recorder`, which runs `//bazel/sh:test_path_ci` as `--config=ci` does.
A Go test whose environment holds `GO_TEST_RUN_FROM_BAZEL=1`, which is every Go test without services, runs under the pinned strace (`//bazel/tools:prepush_strace`) from its first process, and the recorder writes `testkeys/records.json` to the test's undeclared outputs.
Any other test runs as before, and the recorder never changes a test's exit status: when strace cannot start the test, the test runs without it and the record says why.
A pull request's `ci` job runs no recorder, so a test whose key changed in a pull request runs there unrecorded.

With `TESTKEYS_MARKS=1`, the test main that Legion's rules_go patch generates stats `/.testkeys-mark/run/<test>` as each top-level test starts and `/.testkeys-mark/end/<test>` after its subtests and cleanups end, so strace splits the trace by test and stops at no write.
A subtest takes its top-level test's record.

A test's record holds:

- each path it looked at, found or not, with what it found: absent, a file by the hash of its content, a directory, a listed directory by its names, or a link;
- the environment of the test process, by the hash of each value, less the variables in `record.RunVars`, which Bazel or the runner sets anew for each run, each listed with its reason; a path in a value is hashed by its name in the record, and a path in a scratch directory by that directory's variable, so a value such as `PATH` or `HOME` that names a fresh directory of each run hashes the same in every run;
- the paths it created, changed or removed outside the run's scratch directories.

What the run did before its first test (the loader's libraries, package initialization, `TestMain`'s setup) and what the processes that start the test do (a harness that copies the tree before the test, for example) join every test's record.
A record leaves out `/proc`, `/sys`, `/dev`, the directories the test action has to itself, the paths the run wrote before it read them, and the binary under test, whose code the key covers.
A record is incomplete, and its test never reusable, when the test looked at a path another test wrote outside the run's scratch and temporary directories, connected to a server that no process of the run started, looked at a path the run changed afterwards, did not finish, or the trace could not be read.
Go tests with services are not recorded yet: their servers start outside the test binary, and a record would need each server's image.

A Go process reads its environment from memory, so strace sees no read of a variable: the record holds the whole environment, and a change to any variable outside `record.RunVars` changes every record of its target.
A test's code enters its key only by what the test can reach, not by what it executed.

`ci` stores each fresh pass with the record of its run.
A stored pass covers a test only while its record is complete and each path and variable it names is the same now; the table says why each other pass does not cover, and which variables kept a pass from covering.

## Tests that share state

Top-level tests of one binary run one after another in one process, so a test can leave state that changes another test's result.
A key covers what its test reaches, not what other tests leave behind, so shared state does not enter any key.

Known limit: the full run of main after a merge runs all tests together, so a changed test that breaks an unchanged one through leftover state shows there, not on the pull request.

The replay task adds a second guard: it runs each top-level test alone once on main, and a test that fails alone but passes with the others is marked and always reruns with its whole target.

`ci` reports, for each target and with no effect on any key, the top-level tests that share state: two tests share state when both reach a package-level variable of the repository's own modules that the code of some top-level test writes directly.
A use writes a variable directly when it, or a field, element or pointee reached from it, is assigned or incremented, has its address taken, receives or sends on a channel, is the first argument of `delete`, `clear`, `close`, `copy` or `append`, or is the receiver of a method whose pointer receiver takes its address.
The code a test runs is what its walk reaches from the test's own declaration; code that only init runs writes nothing for this count.
The table gives the number of such groups, the tests in them and the largest, and lists the variables that join the most tests.

## Records

The store holds the summaries, the keys of each binary and the candidate passes, each under a key that starts with its kind and format.
A candidate pass names its target, test, key, binary, commit, run, shard and attempt; it is written only when the whole shard attempt passed.
Any job that writes the store can write a pass, so none counts as a skip until a pull request cannot have written it.
