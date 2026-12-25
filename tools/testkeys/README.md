# testkeys

`testkeys` gives each test function of a Go test binary a key that changes only when something the test uses changes.
A comment edit, a reformat, or an edit to code the test cannot reach leaves the key as it was.
A test whose key is unchanged since a run that passed could be skipped; nothing skips a test yet, and every result `testkeys` writes is a candidate that no job reads.

## Commands

```bash
go run ./testkeys keys -store DIR ./packages/envoy/internal/cistore
go run ./testkeys explain -store DIR -against COMMIT ./packages/envoy/internal/cistore [TestName]
go run ./testkeys check -store DIR ./packages/envoy/internal/cistore
go run ./testkeys ci -target //pkg:pkg_test -bep FILE -reports DIR -bazel-query FILE -commit SHA -store DIR
```

Run them from `tools/`, or with `bazel run //tools/testkeys -- …`.
A package is a directory from the repository's root: `BUILD_WORKSPACE_DIRECTORY` under `bazel run`, and otherwise the top level of the current Git checkout.
`-tags` names the build tags of the test binary, and each `-setting` a build setting the go command does not see, such as a Bazel `x_defs` value.

- `keys` prints the key of each test and subtest, or why it has none, and the tests that share state (below).
- `explain` computes the keys at `-against` (and at `-at`, by default the working tree) and names what changed for each test whose key changed: a setting, the init order, a declaration it reaches, the method set of a type that reaches an interface, or a reflective call.
- `check` computes the keys from the store and from nothing and fails when they differ.
- `ci` reads one Bazel Go test target's Build Event Protocol file and test reports, writes a table to the job summary, and stores a candidate pass for each test that ran and passed.

`-store` names a directory, or the HTTP address of a bazel-remote cache.

## What a key covers

The analysis reads the files the go command lists for the test binary and type-checks them.
It stores one summary for each package, under the hash of the package's files and of the summaries of what it imports, so an unchanged package costs a lookup.
A key covers:

- the build settings of the binary (`GOOS`, `GOARCH`, `GOFLAGS`, `GOEXPERIMENT`, the C compilers and `CGO_*` flags, the tags, the Go version of each package's module, the binary's default `GODEBUG`, the workspace and module versions), and the files of the checkout that decide how Bazel builds and runs Go tests;
- the platform: `LEGION_PLATFORM`, the digest that `setup-bazel` records of the system programs and libraries a test can read outside its declared inputs, libc and the dynamic loader among them;
- the order in which the binary's packages initialize, with the initializers that can do more than build a value, an initializer that can panic included;
- each declaration the test reaches, by the hash of its syntax without comments or positions, with the compiler directives that apply to it and the bytes of the files it embeds;
- each type whose values reach an interface, with the hash of its value and pointer method sets;
- the code the test can call through an interface, and, when it reaches a call of a method chosen by reflection, every exported method of each type that reaches an interface and the types of their signatures, as Go's linker keeps them;
- for a subtest, its parent's own code and the subtests that run before it;
- the bytes of each package's non-Go source files, and what its assembly names: the package's own functions, the symbols of other packages outside the standard library (the Go version decides the standard library's), and, when it includes `go_asm.h`, the package's types and constants;
- a package that compiles other Go files with cgo than without, as one unit: it is read as a cgo build compiles it, and a test that reaches any part of it reaches all of it, with the bytes of its cgo files (their C preambles included), C, header, assembly and `.syso` files.

A test has no key, and so is never reusable, when the binary or a declaration it reaches is outside what the analysis can follow: a cgo package that links a library outside its files (`-l` other than the C library's own, `-L`, a `.a`, `.so` or `.o` file, `pkg-config`, or in `ci` a Bazel `cdeps`), a cgo package of our own modules that reads headers from another directory (`-I`; a module dependency's headers are its module's, whose version is in the key), a `//go:linkname` or an assembly reference to a declaration no package of the binary has, a package that does not type-check, or a package whose files differ from the files Bazel compiles.

Without `LEGION_PLATFORM`, on a developer's machine for one, the keys are local: `keys`, `explain` and `check` work and say so, and `ci` compares no key and writes no pass. A local key is never equal to a CI key, since the platform is part of every key.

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
