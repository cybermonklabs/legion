# testkeys

`testkeys` gives each top-level test function of a Go test binary a key that changes when something the test uses changes.
A comment edit, a reformat, or an edit to code the test cannot reach leaves the key as it was.
A test whose key is unchanged since a run that passed could be skipped; nothing skips a test yet, and no job decides anything by a result that `testkeys` writes.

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

- `keys` prints the key of each top-level test, or why it has none, and the tests that share state (below). A subtest has no key of its own: it runs again with its parent.
- `explain` computes the keys at `-against` (and at `-at`, by default the working tree) and names what changed for each test whose key changed: a setting, the init order or a declaration it reaches.
- `check` computes the keys from the store and from nothing and fails when they differ.
- `ci` reads one Bazel Go test target's Build Event Protocol file and test reports, writes a table to the job summary, and stores a candidate pass for each test that ran and passed.

`-store` names a directory, or the HTTP address of a bazel-remote cache.

## What a key covers

A key holds every declaration of the repository's own modules that the test can use, and the versions of everything else.

**One rule finds the declarations.**
A key starts with the test's function, `TestMain`, and all code that runs when a package of the binary initializes.
It then holds each declaration that one it already holds mentions: a declaration mentions what Go's type checker resolves each of its identifiers to.
A type also mentions each of its methods, exported or not, with a value or a pointer receiver, because code that holds a value of the type can call one without naming it: through an interface, a constraint, reflection, or a type that embeds this one.

The rule has no case for a conversion, an embedded field, an alias, a type argument or a range over a function, so a new way to write one of these cannot get past it.

**Each declaration is hashed by its source,** as tokens without comments or positions, with what each identifier resolves to, the compiler directives in its file, and the language version.
So a renamed local variable changes the key, and a new line break does not.
A constant is hashed by its value.
A variable with a `//go:embed` before it is hashed with every file its package embeds, whatever the patterns say.

**Initializers.**
A package-level variable is followed by its name alone only when its initializer is one of these forms, which run no code: a constant, `nil`, a function's name or literal, a composite literal of these with constant keys, the address of one, a constant or `nil` converted to a type, `new` of a type, or `make` of a type without a size.
Any other initializer runs before every test, so it is in every key of the binary, with all that it mentions.
The order in which packages and their initializers run is in the key too.

**Everything else is in every key of the binary:**

- the Go version, `GOOS`, `GOARCH`, `GOFLAGS`, `GOEXPERIMENT`, the C compilers and `CGO_*` flags, the build tags, the default `GODEBUG` and the workspace's `go`, `toolchain` and `godebug` lines;
- the path, version and checksum of each module dependency, with those of the module that replaces it. The Go version fixes the standard library's code, and these fix that of the module cache, so neither is in a key itself. A dependency that a `replace` takes from a directory is read as our own code;
- the files that decide how Bazel builds and runs every Go test: `MODULE.bazel` with the files it includes and its lock, `.bazelrc`, `.bazelversion`, every file in `patches`, `bazel/patches`, `bazel/go` and `bazel/sh`, and each other `.bzl` file below `bazel` that the Go test macro loads. A patched module or a patched rules_go is therefore never taken for its plain version;
- in `ci`, the options of the `bazel test` command, except a list of those that only schedule, cache, select or report, and the link-time values (`x_defs`), arguments and environment that the rules of the target and its libraries set;
- the platform: `LEGION_PLATFORM`, the digest that `setup-bazel` records of the system programs and libraries a test can read outside its declared inputs, libc and the dynamic loader among them.

**What the rule cannot follow.**
A key takes every declaration of the binary, and `keys` prints the reason, when one of our own packages has a `//go:linkname`, assembly, C or `.syso` files, or when code of the binary can list all its types, through a module dependency that links to the runtime's list of them. `github.com/modern-go/reflect2` is one, and it counts only in a binary where some code names its functions that read the list.

A test has no key, and so is never reusable, when:

- one of our own packages in its binary does not type-check;
- a cgo package in it links a library outside its files (`-l` other than the C library's own, `-L`, a `.a`, `.so` or `.o` file, or `pkg-config`), or one of our own reads headers from another directory (`-I`);
- in `ci`, Bazel compiles other files into a package than the go command lists, or one of our own rules sets an attribute that `testkeys` does not model, such as `race`, `goarch` or `gc_goopts`, or a link-time value from the workspace status, or lists its files in another order than by name.

**What no key shows yet:**

- the files, environment and services that a test uses when it runs;
- source positions and the bytes of the test binary. An edit that only moves lines changes no key, not even that of a test that reads line numbers through `runtime.Caller` or hashes its own binary;
- the state that another test left behind (below).

The stored summary of a package is named by the hashes of its files and by the shapes of what it imports: their source without function bodies.
So an edit to a body analyses its own package again and no other.

Without `LEGION_PLATFORM`, on a developer's machine for one, the keys are local: `keys`, `explain` and `check` work and say so, and `ci` compares no key and writes no pass. A local key is never equal to a CI key, since the platform is part of every key.

## Tests that share state

Top-level tests of one binary run one after another in one process, so a test can leave state that changes another test's result: a package-level variable, a file, a row, a server.
A key covers what its test reaches, not what other tests leave behind.
When an edit makes test A leave other state, A's key changes; the key of test B, which reads that state, does not, unless B reaches the edited code as well.

Known limit: the full run of main after a merge runs all tests together, so a changed test that breaks an unchanged one through leftover state shows there, not on the pull request.
The comparison that `ci` makes while nothing is skipped shows it as well: a test that fails although a stored pass covers its key is listed in the table by name.

`ci` reports, for each target and with no effect on any key, the top-level tests that share state: two tests share state when both reach a package-level variable of the repository's own modules that the code of some top-level test writes directly.
A use writes a variable directly when it, or a field, element or pointee reached from it, is assigned or incremented, has its address taken, receives or sends on a channel, is the first argument of `delete`, `clear`, `close`, `copy` or `append`, or is the receiver of a method whose pointer receiver takes its address.
The code a test runs is what the walk reaches from the test's own function, without what only a variable's initializer runs.
The table gives the number of such groups, the tests in them and the largest, and lists the variables that join the most tests.

## Records

The store holds the summaries, the keys of each binary and the candidate passes, each under a key that starts with its kind and format.
A candidate pass names its target, test, key, binary, commit, run, shard and attempt; it is written only when the whole shard attempt passed.
Any job that writes the store can write a pass, so none counts as a skip until a pull request cannot have written it.
