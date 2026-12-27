# testkeys

`testkeys` gives each test of a Go test binary a key that changes when something the test uses changes.
A comment edit, a reformat, or an edit to code the test cannot reach leaves the key as it was.
A test whose key is unchanged since a run that passed could be skipped; nothing skips a test yet, and no job decides anything by a result that `testkeys` writes.

A test here is what a plain `go test` runs: a `Test` function, a `Fuzz` target, or an `Example` that states its output.
A constant-named subtest has a key of its own as well, under the name a `go test` run reports: its parent's name, a `/` and its own, with Go's own rewriting of a space into `_` and of a character that is not printable into its quoted form, and `#01`, `#02` … for each registration after the first that makes one full name.
A benchmark runs only when asked for, and has no key.

## Which subtests have a key

The analysis reads each call of `t.Run` whose name is a constant.
The subtest has a key where the `t` is the `*testing.T` of the function or closure the call is written in, no loop and no other function literal encloses the call, and its body is one of these:

- a function literal;
- a function or a method value of our own modules, such as `requireOrder` or `rig.check`. The key holds its declaration. The code that registers the subtest mentions each such declaration, the receiver and what that is made from, so the key of each subtest beside it holds them too: where `t.Run("raise", r.raise)` changes `r`, an edit to `raise` moves the key of the `t.Run("check", r.check)` after it.

A test may also register its subtests through a helper of our own modules that receives the test as `*testing.T` or `testing.TB`, in the test's own package or another.
Where the call names the helper, a function or a method of a value, its names stand below the test that called it.

Every other constant name in the source has no key, and `keys` prints it with the reason:

- a loop, a `goto` back to a label before it or a function literal registers it, so the source does not say how often, or its name holds a number that `testing` gives to another (below);
- its body is the value of a variable, what a call returns, a method of an interface or a function of another module, so the source does not say here which code it runs. The reason is enough: the test around it holds that code;
- a function of another module registers it, as a conformance suite of that module does with the test that it is given. The reason is enough here too: what it runs is that module's code, which the test around it holds by its version;
- the subtest around it has no key;
- the source does not say which name a run gives it: below a subtest whose name the code computes, in a function that only a value or an interface names, given to a function of ours that registers it, or beside another registration of the same name, which has the key or has none either. The line then starts with `?` and the place, as in `?<package>/<file>:<line>/<name>`, so each place has a line of its own.

A subtest without a key runs again with its parent, whose key holds its code, and so does the key of each subtest beside it.

**A number in a name.**
`testing` numbers the registrations that make one name, so a name such as `same#01` can be taken by the second `same`.
Then the order in which the code registers them decides which one has the name, and neither has a key.
A number that `testing` cannot reach costs nothing: only the 4,558th subtest named `before ` could take the name `before #4557`.
`names_test.go` asks `testing` itself, over every order of many sets of names.

**What `testing` counts is counted, whether it has a key or not; what the source does not count costs the names beside it their key, with a line that says why.**
A registration without a key still takes its number, so `t.Run("same", body)` with a variable as its body moves the closure of the next `t.Run("same", …)` to `same#01`, and what that closure registers to `same#01/…`.
The source does not count a registration that a loop, a `goto` back or a function literal makes, that a function of another module makes, or one with a name that the code computes; nor what code registers that the walk does not read: a function value, a method of an interface or a body of another module that gets the test, a test that a value keeps, and a function that registers itself.
Beside a registration that a loop, a `goto` or a function literal makes, a name that holds a number of its name, written or before a slash, has no key, and nor has the name itself; beside one whose name the source does not give, every such name of the space and of each space below it.
A name without such a number keeps its key: whichever closure of its name runs under it, and however many of them came before, the key holds all of them, and the code that the walk does not read is in the code around it.

**Code that keeps the test.**
Code of our own modules can keep a test in a value, take it as another interface, or register with it from a function literal.
All of that code is in the function that registers the subtests or in what it mentions, so each of those subtests holds all of it, with every closure beside its own.

**Code of another module.**
Code of another module is in the keys by its version alone, so `testkeys` reads at that version which of its declarations can register a subtest.
A declaration can where its code names the type of `Run`, as each call of `t.Run` does, or a method `Run` of an interface that a test has, as generic code does that never imports `testing`.
So can each declaration that uses such a one, a type with a method that does, and the initialization of a package that does.

The names of a scope have no key where code that runs for the scope uses such a declaration, with the reason, as for a conformance suite.
What gives that code a test does not matter: it runs only where code of ours that runs for the test leads to it, and a key holds all of that code.

Two more things cost names their key:

- Code of ours takes the method `Run` of a test as a value: it names the method without calling it there, as in `maps.DeleteFunc(m, t.Run)`, in `(*testing.T).Run` or in `x.Run` in generic code. Any code that gets the value can call it, so nothing says where that is. A local variable of the type of `t.Run` that the code only calls, as in `run := t.Run; run("x", f)`, is no such value. Nor is a function of ours that calls `t.Run` itself: another module may decide when it runs, but the call is our code, which the keys hold.
- The initialization of a linked module uses such a declaration. It can give it to any code before a test runs, so no name of the binary has a key then.

`require.NoError(t, err)` leaves the names their keys, and so does `testing/synctest.Test`: `Run` panics on the test that it gives its function.

## Which subtests share a key

Several registrations can make one full name, as two registrations of one name do, as a name holding a `/` and a nesting of that depth do, and as two packages of one binary with a test of one name do. Which closure `testing` then runs under which of the names turns on the order in which they register, which the source does not say, so each of those names holds the closures of all of them and they share one key.
The subtests of one test keep keys apart from each other only while they cannot see one another: where a closure uses a variable the code around it declares, where the code takes the value of a `t.Run` call, where it reads its own test after it registered a closure, or where it gives the test to a helper or to another module, every name of that test holds every closure of it and all of them move together. A helper can read how any subtest of its caller went, at a time the source does not say, which is why handing the test over is enough. The function or the method value that a subtest runs is in the key of every subtest beside it in any case (above).
Measured on three real test programs, that rule leaves few siblings apart: of the parents with two or more keyed subtests, the subtest keys are all distinct for 0 of 10 in `internal/dispatch/telemetry`, 0 of 4 in `cmd/event-jobs` and 2 of 9 in `internal/dispatch/graphstore`; `TestCodeSurvivalLive`'s eight subtests carry one key, as do `TestANodeStatesItsProjectOnce`'s five.
Nearly every test of this repository hands its test to a setup helper, which is what holds its subtests together, so an edit inside one subtest moves the keys of its siblings as well, and the gap a skip reports for one subtest can name code that only a sibling runs.
The static key decides no skip, so this costs no correctness: it costs precision in what a skip's gap list names and in what a static-only comparison can show.

## Commands

```bash
go run ./testkeys keys -store DIR ./packages/envoy/internal/cistore
go run ./testkeys explain -store DIR -against COMMIT ./packages/envoy/internal/cistore [TestName]
go run ./testkeys check -store DIR ./packages/envoy/internal/cistore
go run ./testkeys ci -target //pkg:pkg_test -bep FILE -reports DIR -bazel-cquery FILE -bazel-runfiles RUNFILES -bazel-repos REPOS -commit SHA -store DIR
```

`ci` reads the output of these commands, run with the options that the job gave `bazel test`, which `OPTIONS` stands for. The first is the graph of what the target is built from:

```bash
bazel cquery OPTIONS --transitions=lite --notool_deps --noimplicit_deps --noproto:default_values \
  --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto 'kind(rule, deps(//pkg:pkg_test))' > FILE
```

It also reads Bazel's list of what the test gets, from a second cquery with the same options, and the directory that Bazel fetches each repository into:

```bash
bazel cquery OPTIONS --output=starlark --starlark:file=tools/testkeys/runfiles.bzl //pkg:pkg_test > RUNFILES
bazel mod dump_repo_mapping "" > REPOS
```

The build events name Bazel's own directory, where `ci` reads the fetched files, so it runs on the machine that ran the test.

`--transitions=lite` is what makes Bazel write which build of a library each rule takes; the options after it only make the output smaller.

Run them from `tools/`, or with `bazel run //tools/testkeys -- …`.
A package is a directory from the repository's root: `BUILD_WORKSPACE_DIRECTORY` under `bazel run`, and otherwise the top level of the current Git checkout.
`-tags` names the build tags of the test binary, `-race` builds it with the race detector, as a Bazel target with `race = "on"` does, and each `-setting` a build setting the go command does not see, such as a Bazel `x_defs` value.

- `keys` prints the key of each test and subtest, or why it has none, each constant name of a subtest in the source that has no key, with the reason, and the top-level tests that share state (below).
- `explain` computes the keys at `-against` (and at `-at`, by default the working tree) and names what changed for each test whose key changed: a setting, the init order or a declaration it reaches.
- `check` computes the keys from the store and from nothing and fails when they differ.
- `ci` reads one Bazel Go test target's Build Event Protocol file and test reports, writes a table to the job summary, and stores a candidate pass for each test and subtest that ran and passed. When no test of the target has a key, the report starts by saying so and why. A macro can number test targets as shards are numbered (`x_test_shard_2`) and give each arguments of its own; where the target's arguments do not deal its tests out, the report names such targets and counts none of their results.

`-store` names a directory, or the HTTP address of a bazel-remote cache.
`keys`, `explain` and `check` read the packages as the go command that runs them builds them, with its `CGO_ENABLED`; `ci` reads them with cgo, as rules_go builds them.

## What a key covers

A key holds every declaration of the repository's own modules that the test can use, and the versions of everything else.

**One rule finds the declarations.**
A key starts with the test's function — for a subtest, its own body and the code above it that runs it — with `TestMain` and all code that runs when a package of the binary initializes.
It then holds each declaration that one it already holds mentions: a declaration mentions what Go's type checker resolves each of its identifiers to.
A type also mentions each of its methods, exported or not, with a value or a pointer receiver, because code that holds a value of the type can call one without naming it: through an interface, a constraint, reflection, or a type that embeds this one.

The rule has no case for a conversion, an embedded field, an alias, a type argument or a range over a function, so a new way to write one of these cannot get past it.

**Each declaration is hashed by its source,** as tokens without comments or positions, with what each identifier resolves to, the compiler directives in its file, and the language version.
So a renamed local variable changes the key, and a new line break does not.
A constant is hashed by its value.
A variable with a `//go:embed` before it is hashed with every file its package embeds, whatever the patterns say.
A `//line` or `/*line*/` directive is hashed into every later declaration in its file as well, because it shifts the source positions that the code after it reports through `runtime.Caller`.

**Initializers.**
A package-level variable is followed by its name alone, its content in no key but those of the tests that read it, only when its initializer runs no code: a constant, `nil`, a function's name or literal, a composite literal of these with constant keys, the address of one, a constant or `nil` converted to a type, `new` of a type, or `make` of a type without a size.
Any other initializer runs before every test, so it is in every key of the binary, with all that it mentions.
A package initializes before every test, in an order Go derives from which packages import which and which have initialization code to run.
The key records those inputs — each package's imports, and for the repository's own packages which declarations run or allocate at initialization, in order — not the order itself, which turns on code in the standard library and in dependencies that `testkeys` does not read.
A map literal, `new` and `make` allocate, so each makes its package's initialization task although it runs no Go code.

**Everything else is in every key of the binary:**

- the go command's settings, the Go version, `GOOS`, `GOARCH`, `GOFLAGS`, `GOEXPERIMENT`, the C compilers and `CGO_*` flags among them, without those that only name a place or say how modules are fetched; the build tags, the default `GODEBUG` and the workspace's `go`, `toolchain` and `godebug` lines;
- where the go command builds C or C-preprocessed assembly, the headers that each file reads, by name and in order, and the bytes of each one from outside its module and the compiler's own include directories, wherever `-I`, `CPATH` or an absolute path finds it;
- the path, version and checksum of each module of the binary, with its replacement, our own modules included: `runtime/debug.ReadBuildInfo` shows them to a test. The Go version fixes the standard library's code, and a version with its checksum fixes that of the module cache, so neither is read into a key. A dependency that a `replace` takes from a directory, or that is vendored, is read as our own code;
- the files that decide how Bazel builds and runs every Go test: `MODULE.bazel` with the files it includes and its lock, `.bazelrc`, `.bazelversion`, every file in `patches`, `bazel/patches`, `bazel/go` and `bazel/sh`, the package of the checker that judges each test's cases (the `BUILD.bazel` and the Go files of `bazel/casecap`, without its tests), and each other `.bzl` file below `bazel` that the Go test macro loads. A patched module or a patched rules_go is therefore never taken for its plain version;
- in `ci`, the options of the `bazel test` command that can change how a test runs, and the linker options that `.bazelrc` or the command gives rules_go (`gc_linkopts`);
- in `ci`, what the rules of the run say, each attribute with its value under the label of its rule (next paragraph);
- in `ci`, each file that the test gets when it runs (the paragraph after that);
- the platform: `LEGION_PLATFORM`, the digest that `setup-bazel` records of the system programs and libraries a test can read outside its declared inputs, libc and the dynamic loader among them.

**One rule holds for every attribute of the rules of the run.**
These are the public test, the rules between it and the binary, the binary's own rule, and the repository's libraries in the binary.
A test with services has up to three rules before its binary: `x_test`, which holds the deadline, `x_test_service`, which starts the servers, and `x_test_run`, whose environment names the tools and the memory cap (`bazel/go/test_pipeline.bzl`).
Each attribute that Bazel writes of such a rule is in one of three lists in `bazel.go`, and an attribute in none of them leaves the binary no key and is named:

- compiled: what the analysis reads and compares with the go command, such as `srcs`, `embedsrcs` and `importpath`;
- joined: in every key with its value, such as `args`, `env`, `size`, `tags`, `services` and `x_defs`. A size that the rule leaves out is no line, so `size = "small"` never equals Bazel's default, which is `medium`;
- inert: changes nothing that a key has to show, with the reason beside it, such as `visibility`.

**Every file that the test gets has a place.**
`ci` starts from Bazel's own list of the target's files, its runfiles (`runfiles.bzl`). Bazel's execution log shows what the test action gets beside them, and each is fixed by a file that is in every key: `test-setup.sh` and `generate-xml.sh` by `.bazelversion`, `_repo_mapping`, the names of the repositories, by `MODULE.bazel` and the list itself, and the program of `--run_under` with its own files, which `ci` accepts only from `bazel/sh`.
Each file on the list is exactly one of these, and `runfiles.go` holds the rule:

1. in the keys by something finer: the binary, and each Go file that the go command compiles into it, by the declarations that the test uses;
2. in every key by its content: every other file of the checkout, such as a file of `testdata`, a script or the test's own case caps; and every file that Bazel fetched, such as a tool or the server's own files, read where Bazel put it. A file that a rule makes, such as a program that the test starts, a server or a generated file, is there by all that Bazel builds it from: each file of the checkout, the attributes of each rule, and, where a Go module is in it, `go.work` and the `go.mod` and `go.sum` files. For the files of a Bazel module or a Go module, the version in `MODULE.bazel` or `go.mod` stands;
3. the reason why no test of the binary has a key.

A file that is none of the three is a fault of `testkeys`, and leaves no key as well, so nothing is left out in silence.
An edit to a file of the second kind changes every key of the target, a comment in a program included, since the analysis of a test ends where the test opens a file or starts another program.

**A compiled Go file that the test can read as text is in both the first place and the second.**
Bazel puts a package's Go files before its test (`test_files`), so a test can parse them, and then a declaration that no test uses can change its result.
`source.go` reads the test's own package for that.
Where the test gets the go command, which it can run over its own package, or where the package imports a reader of Go source, such as `go/parser`, or holds a pattern such as `"*.go"`, every compiled file that the test gets is in every key by its text.
Where a string only names a file, such as `"rooms.go"`, or is a format that can make its name, such as `"room%s.go"`, that file is.

**The build constraint of each of our Go files in the binary is in every key.**
`tools/tagged-tests` reads those lines to pick the tests of a tag, so an edit to a `//go:build` line that still holds, which compiles the same code, can change which tests run.

## When a test has no key

The analysis does not follow everything a Go build can do.
Where it does not, no test of the binary has a key, so none is ever reusable, and `keys` prints the reason.
A subtest the analysis does not follow is a different thing: it runs with its parent, its line says why (above), and the top-level tests of the binary keep their keys.

Our own code:

- a package does not type-check;
- a package compiles code that is not Go (cgo, assembly, C or `.syso`), or has a `//go:linkname`.

A module dependency, which is otherwise not read:

- imports one of our packages, or names one of our symbols in a `//go:linkname`, in assembly or in C code;
- compiles native Go assembly from a module version and checksum that `auditedC` does not list, or whose include audit fails. GCC's `__ASSEMBLER__` view is not Go's preprocessor, so native assembly uses the same compiler-independent module audit as Bazel C, never GCC's dependency list. Under the go command the audit reads the files that the go command says the package compiles, and what those include, rather than every file of the module, and it reads an include that climbs from the package's own directory, where the go command runs the assembler, when the file it names is inside the module. In `ci` it reads the whole module and refuses a climbing include, so a module that fails that reading leaves no key there although the go command gives one: `github.com/pjbgf/sha1cd` and `github.com/cloudflare/circl` both do, and for some of the `packages/envoy/infra` targets that is the first reason why their tests have no key in `ci`; the others are refused first because a rule of a kind that `testkeys` does not know makes a file that the test gets. The open way to a key for them is not a wider audit, which would have to model how rules_go builds the assembler's search list, but the inputs of Bazel's own compile action: an outside module whose assembler action gets no file of the checkout cannot be changed by an edit here;
- where the go command builds it, compiles C for which the C compiler cannot say what it reads. `testkeys` asks it, with the `CC`, `CXX`, flags and environment of the build, for each file's dependencies (`-M`), and reads the module's own headers for the names in them. There is no key when the compiler fails, or names a file it does not find (other than `go_asm.h` and `_cgo_export.h`) or one that cannot be read, or when the code reads a file through `.incbin` or `.include`;
- in `ci`, compiles C and is not a version that `testkeys` has audited. Bazel compiles C with the toolchain that `MODULE.bazel` pins, which `testkeys` cannot ask what it includes, so `ci` keys C code only from the versions, by checksum, that `auditedC` lists (`internal/keys/audit.go`). On each, it reads every C, C++, assembly and header file of the module and each cgo preamble, taking no side of any `#if`. There is no key when an include names an absolute path, holds `..` or is a name that a macro makes, when a file that this repository tracks ends with an included name (Bazel also searches the workspace's root), or when the code reads a file through `.incbin` or `.include` or holds a trigraph or a raw string literal. A missing module header passes only for a relative name without `..` that matches no repository path suffix;
- can reach code that nothing mentions: it compiles a `.syso`, SWIG or Fortran file, or links into the Go runtime other than to the functions a short list holds. `github.com/modern-go/reflect2` links to the runtime's table of all types. The one version whose code was read counts only in a binary where some code names `TypeByName` or `TypeByPackageName`, which read that table;
- builds C code with a flag that can bring in a file or a library from outside its module (`-l` other than the C library's own, `-L`, a path, `pkg-config`), also when the flag comes from `CGO_*FLAGS`.

The command:

- `GOFLAGS` holds a flag `testkeys` does not know;
- in `ci`, Bazel compiles other files into a package than the go command lists, or lists them in another order than by name; it cannot embed a file that the go command embeds, or one of our own rules embeds a file that is not in the checkout, such as a generated one; or the library that a test embeds has another import path than the go command gives it. A file that a rule can embed and the go command does not list, as where the race detector leaves out the source that names it, is in every key by its content instead;
- in `ci`, the output of cquery leaves open what Bazel builds: a source group or a rule whose files it does not show, a linked rule that is no `go_library`, a dependency that a rule takes in two configurations, or a build option of the test's configuration that neither the command nor the rule's `race` and `gotags` explain, as a transition of another rule can set. The reason names it;
- in `ci`, the rules from the public test on do not lead to one that runs the binary, or one of them is of a kind that `testkeys` does not know;
- in `ci`, one of the two cqueries ran with other options than the test, so its configuration is not the one the test ran in, or the first without `--transitions=lite`. Starlark cannot show an option of every type, so the list can differ from the run in `--test_env` with no word of it;
- in `ci`, one of our own rules sets an attribute that is in no list, such as `pure`, `goarch` or a library's own `gotags`, a compiler option (`gc_goopts`), a link-time value from the workspace status, or a `race` that is none of `on`, `off` and `auto`;
- in `ci`, the test gets a file that has none of the three places above: a rule of a kind that is not in `hides` (`runfiles.go`) makes it or a part of it, such as a `genrule`, an image or a JavaScript bundle, since such a rule can read a file that cquery leaves out; a rule on the way takes a tool that Bazel builds to run in the build, which cquery leaves out too; cquery does not show the rule that makes it; it is a directory; or it cannot be read. The reason names the rule or the file;
- in `ci`, the `bazel test` command holds an option or a Starlark flag that `testkeys` does not know, such as `--platforms`, `--config=race`, `--config=memory` or a `--run_under` with a program outside `bazel/sh`, or the Build Event Protocol file does not list the options.

## What no key shows

- the headers in the C compiler's own include directories, those it searches with no `CPATH` or `*INCLUDE_PATH` variable set, such as `/usr/include` with libc's `stdio.h` and the kernel's `linux/futex.h`, and the compiler itself. In `ci` they are those of the toolchain that `MODULE.bazel` pins, and `MODULE.bazel` is in every key. The Go toolchain's `textflag.h` and `funcdata.h` are fixed by the Go version, and `go_asm.h` is made from the package's own Go code;
- what a dependency's `__has_include` changes in the compiled code without changing which files are read, such as a macro that it sets: no key holds the preprocessed text. Where the go command builds the code and the answer changes which file is read, the key moves; `ci` does not ask the compiler, so no key shows the answer there;
- the text of a compiled Go file that a test reads with no word of it in its own package, as through a helper of another package that lists a directory, or `os.ReadDir(".")`: the keys hold its declarations as the test uses them (`source.go`). And what a test reads that Bazel does not give it, such as the environment that it takes from the machine;
- source positions and the bytes of the test binary. An edit that only moves lines changes no key, not even that of a test that reads line numbers through `runtime.Caller` or hashes its own binary;
- the list of tests and examples that `testing.M` holds, which a `TestMain` could read only by reflection into private fields;
- the state that another test left behind (below);
- whether a subtest ends the test binary by a panic, after which the tests of its run never run at all;
- a subtest that code registers without a name for `Run` in the source: by reflection on the test, by a template that names `Run` in a string, or by a function that `unsafe` reads out of the method table of an interface value;
- the state a subtest leaves to a later subtest of the same test in a place that both reach by themselves: a package-level variable, the environment, a file, a server. A closure that uses a variable the code around it declares is in the key of every subtest of that scope; code that uses such a place is not, and the report of tests that share state is over top-level tests alone (below).

The store keeps the analysis of each package under the hashes of its files and the shapes of what it imports: their source without function bodies.
A run parses or type-checks the packages it has no stored analysis of, which are the changed packages and those that depend on them, and no others.
For every other package it reads the shape and the summary, and the types its importers need come from the export data the record holds, so an unchanged package is only hashed.
The record of a package outside our own modules also holds which declarations of that package and of its imports lead to a use of `Run` (above), so the function bodies of a package that can have such a declaration are read once for each version.
An importer takes its imports' types from export data also when the same run type-checked them, so that one package is one set of types in a run, whatever the store held.
A record is named by the build as well: another build tag, or the race detector, reads none of a plain build's records.
`keys -analysed FILE` writes the ID of every package a run parsed or type-checked, and `keys -json` holds the same list.

Without `LEGION_PLATFORM`, on a developer's machine for one, the keys are local: `keys`, `explain` and `check` work and say so, and `ci` compares no key and writes no pass. A local key is never equal to a CI key, since the platform is part of every key.

## Tests that share state

Top-level tests of one binary run one after another in one process, so a test can leave state that changes another test's result: a package-level variable, a file, a row, a server.
A key covers what its test reaches, not what other tests leave behind.
When an edit makes test A leave other state, A's key changes; the key of test B, which reads that state, does not, unless B reaches the edited code as well.

Known limit: the full run of main after a merge runs all tests together, so a changed test that breaks an unchanged one through leftover state shows there, not on the pull request.
The comparison that `ci` makes while nothing is skipped shows it as well: a test that fails although a stored pass covers its key is listed in the table by name.

`ci` reports, for each target and with no effect on any key, the top-level tests that share state: two tests share state when both reach a package-level variable of the repository's own modules that the code of some top-level test writes.
A use writes a variable when it, or a field, element or pointee reached from it, is assigned or incremented, has its address taken, receives or sends on a channel, or is the first argument of `delete`, `clear`, `close`, `copy` or `append`.
A method call writes the variable it is called on when the method writes through its own receiver, or calls another method on it that does; a method of code the report cannot read writes it unless the method only locks a `sync.Mutex` or `sync.RWMutex` or reads a `sync/atomic` value with `Load`.
The code a test runs is what the walk reaches from the test's own function, without what only a variable's initializer runs.
The table gives the number of such groups, the tests in them and the largest, and lists the variables that join the most tests.
The report leaves subtests out: a subtest leaves its state to the tests after it as its parent does.

## Captured Bazel output

The tests of `ci` read what Bazel wrote for nine targets of this repository, and the names of all repositories (`repos.json`), in `testdata/bazel`, and a test that needs another build edits a copy.
`testdata/bazel/capture.sh` made the files and refreshes them; it says when to run it again, and it needs Bazel, so an agent runs it in a build Job.
A new option of CI's `bazel test`, in `.bazelrc`, `setup-bazel` or the two workflows that run it, needs no capture: a test reads those files and fails until `ci.go` lists the option.

## Records

The store holds the summaries, the keys of each binary and the candidate passes, each under a key that starts with its kind and format.
A candidate pass names its target, test, key, binary, commit, run, shard, attempt, the run's own `GITHUB_EVENT_NAME` and `GITHUB_REF` as the runner gives them, and the tree of the commit the job tested (`git rev-parse HEAD^{tree}`); it is written only when the whole shard attempt passed.
The tree is there because the merge bot squashes a staging group again when it lands it, so no commit on `main` is a commit a job tested, while the tree can be the same tree.
A record that is not written again keeps the commit, the run and the tree of the run that first wrote it, so its tree is not that of the latest run that passed.
A pass the store already holds under the same key is written again unless the run that wrote it is of this run's kind: the same event, on the same kind of ref, where every `refs/pull/<number>/merge` is one kind and every `refs/heads/automation/merge-bot/<group>` is one.
So a second run of a pull request, and another pull request whose test has the same key, write nothing, while a merge bot's staging push writes over a pull request's record and a pull request's job writes over the staging push's.
A record stored before the event and the ref were written names no run; it counts as unknown, no rule may trust it, and the next run of any kind writes over it, once.
A record under a pass's key is read as a pass only where it names this format, this target, this test, this key and the `candidate` state; one that names another target, or no state, is a read that went wrong rather than a pass, so it covers nothing and the next run writes its own over it.
The table counts both, as "Candidate passes written" and "Already stored, not written again"; their sum is every pass the run stored or found already stored, and a write that failed is in neither, since it counts under "Store calls that failed".
`ci` reads and writes the passes twelve at a time, since each call can wait on the network.
The event, the ref and the tree are what the writing job said: the store checks none of them.
The tree is read from the checkout that the run keyed, whatever repository `GIT_DIR` or `GIT_WORK_TREE` names. Where it cannot be read, the passes are stored with no tree, and the table's row "Tree of the checkout the job tested" says `unknown` and why.
Any job that writes the store can write a pass, so none counts as a skip until a pull request cannot have written it.
Each record of the analysis also holds its whole key and its format, and a run that finds another key or another format in one makes it again.
A record with the right key and false content is believed, so what protects against a forged record is who may write the store, not the record.
