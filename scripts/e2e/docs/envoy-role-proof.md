# envoy-role-proof.sh

The shared proof runner of the role-change checks: one entry, whose commands each run one check's proof, with each command's code under `lib/role-proof/`.
At this head it has three commands:

```sh
bash scripts/e2e/envoy-role-proof.sh run --check roles-v-architecture --base "$BASE_SHA" --head "$HEAD_SHA" --out "$OUT_DIR"
bash scripts/e2e/envoy-role-proof.sh capture --kind notice-meaning --head "$HEAD_SHA" --out "$CAPTURE_DIR"
bash scripts/e2e/envoy-role-proof.sh run --check roles-v-notice-meaning --head "$HEAD_SHA" --capture "$CAPTURE_DIR" --semantic-report "$SEMANTIC_REPORT" --out "$OUT_DIR"
```

The first is `roles-v-architecture`, which the sections from "What it reads" to "The test and helper inventory" describe.
The other two are the notice-meaning proof, which "The notice-meaning capture" and the sections after it describe: the capture, then a semantic reader that the caller commissions, then the check of that reader's report.

`roles-v-architecture` runs `RoleChangeArchitectureCoverage` over the committed range from `--base` to `--head`, and the existing `architecture-check` at the head.
`--base` is the commit the head's change was made on, for a branch of main its merge base with main, and `--head` the pull request's head, each a full commit or any name `git rev-parse` reads.
`--out` names a new or empty directory.
`--base-cache <dir>`, which is optional, keeps the base's evidence of each test a run reads (see "Against the base") in that directory, in one file for each base tree, inventory program, go environment and `forced-order-prepare.sh` the base's `odatrace` build runs.
A later run on a base with the same tree reads at the base only the tests that no earlier run read there, so the planted ranges and controls of one base read it once.
A tester runs the real range as `bash scripts/e2e/envoy-role-proof.sh run --check roles-v-architecture --base <base> --head <PR head> --out <dir>`, in a Job of the builds namespace.
`<base>` is `git merge-base origin/main <PR head>`.
Where the head carries the commits of another pull request that this merge base does not hold, `<base>` is a commit built from the merge base for the run by merging in, one at a time and in the order the head merged them, the last head of each such pull request that the head merged, each conflict taking the side being merged in, so that the range holds the head's own commits and merge resolutions alone.

## What it reads

The run resolves both commits with `git rev-parse --verify <ref>^{commit}` in the clone the script is in.
It reads only the committed range: `git diff -z --no-ext-diff --name-status -M -l0 <base> <head>`, whose NUL-delimited entries keep both ends of each rename, with rename detection under no limit.
It takes the head's and the base's whole trees with `git archive` into a `mktemp -d` directory under `${TMPDIR:-/tmp}`, which it removes on exit.
It reads the base's root tree id with `git rev-parse --verify <base>^{tree}`.
It never reads the working tree and checks nothing out.

The inventory is a Go program, `lib/role-proof/*.go`, that imports the standard library and `golang.org/x/tools` (`go/ssa` and `go/types/typeutil`).
The run copies those files into a module of their own in its scratch directory, with `lib/role-proof/go.mod.txt` and `go.sum.txt` as the module's `go.mod` and `go.sum`, which pin `golang.org/x/tools` v0.54.0 and need Go 1.26.0 or newer.
The module files are `.txt` so that no tool of the repository reads the directory as a module: `go mod tidy` reads no file whose build constraint is `ignore`, and the inventory lists every `go.mod` of the tree it reads.
It downloads the module with `go mod download`, from `GOPROXY` or the module cache, checked against that `go.sum`, and builds the files there by name with `-trimpath`, since the `//go:build ignore` line each one carries keeps Gazelle and every package build off them.
With `-trimpath`, the same files and toolchain give the same program in any scratch directory.

## What it writes

`<out>/architecture.json` holds `check`, `scenario` (`RoleChangeArchitectureCoverage`), the full `base`, `base_tree` and `head`, `base_modules` (see "Against the base"), the inventories `paths`, `edges`, `tests`, `consumers` and `deliveries`, `preexisting_incomplete` (each build whose incomplete inventory is pre-existing, see "The test and helper inventory"), `checker` (the existing checker's exit status and the logs of its output), `rows` (each row's `verdict`, every one of its `findings`, and the `preexisting` findings it does not fail on, see "Against the base") and the run's `verdict`.
No inventory is truncated.
Every list is sorted, every path is relative to the repository or to `<out>`, and no time enters the file, so the same inputs give the same bytes.

`<out>/logs/` holds the standard output, standard error and exit status of each command, as `<step>.out`, `<step>.err` and `<step>.exit`: `git-diff`, `git-archive-head`, `tar-head`, `git-archive-base`, `tar-base`, `base-tree`, `architecture-check-build`, `architecture-check`, `head-go-version`, `inventory-download`, `inventory-build` and `inventory`.
Each `go list` the inventory runs leaves its arguments, output, standard error and exit status there too: `go-list-<module>.args`, `.out`, `.err` and `.exit` for the edges, `go-list-rdeps-<module>.*` and `go-list-rdeps-<build>-<module>.*` for the listings that select the tests, `go-list-logic-<module>.*` and `go-list-logic-<build>-<module>.*` for the default build's listing that first reads each selected directory's logic status (see "boundary"), `go-list-deps-<module>.*` for the default build's listing of the selected tests, and `go-list-deps-<build>-<module>.*` for each build that brings in test files the default build leaves out.
So does each run of `forced-order-prepare.sh` for an `odatrace` build, as `forced-order-prepare-<module>.*`.
An extended build (see "The test and helper inventory") leaves its own selection listing as `go-list-rdeps-extended-<build>-<module>.*` and its listing of the tests it reads as `go-list-deps-extended-<build>-<module>.*`, so an extended build that is a declared build too, as `tags=a,b` is where a test file says `//go:build a && b`, overwrites no log of the declared build's listings.
Its first default-logic reads leave `go-list-logic-extended-<build>-<module>.*`.
The base's own listings (see "Against the base"), `go-list-logic-<module>.*`, `go-list-deps-<module>.*` and `go-list-deps-<build>-<module>.*` for each other build a test is read in, an extended build's too, and its runs of `forced-order-prepare.sh` leave theirs under those names with `base-` in front.
The base's listing of a build whose incomplete inventory may be pre-existing (see "The test and helper inventory") and its run of `forced-order-prepare.sh` leave theirs under the same names with `base-compare-` in front.
The go command's context of a module's default build, which says which build reads each test file and whether the default build leaves out a file (see "The test and helper inventory"), leaves `go-list-context-<module>.*`, and at the base `base-compare-go-list-context-<module>.*`.
The go environment the run pins (see "The test and helper inventory") leaves `go-env-root.*`.
`logs/inventory.err` holds the test inventory's progress (see "The reach of a test"), the base's under `base`, and the time each of its phases took at the head and at the base.
`<out>/run-times.txt` holds how long each step took.

The run exits 0 when every row passes.
It exits 1 when a row fails, and prints each finding as `<row>: <finding>`, and each finding a row lists but does not fail on as `<row> pre-existing: <finding>`.
It exits 2, with one line naming the input or the step and its log, when it refuses its input or a step it needs fails.
It exits 2 too when the inventory meets a fault of its own, code its analysis has no rule for or a package whose SSA cannot be built: `logs/inventory.err` names it on a `runner defect:` line, with the function and position, and no `architecture.json` is written.

## The rows

### path

Every added, modified, type-changed, renamed (both ends) and deleted path has its owning component.
A path the head no longer holds (a deleted path and a rename's old end) is mapped by the base's notes, and a path the head holds by the head's.
The owner is the note whose `paths` holds the path, itself or a directory above it, by the longest entry.
Each tree's notes are read by the reader `architecture-check` runs, `notes.ReadSet` and `notes.Parse` of `packages/envoy/internal/dispatch/architecture/notes`, which the runner builds from the head tree's `packages/envoy` (`lib/role-proof/notes-model.go.txt`) and runs on both trees.
A path no note holds, a path two notes hold by entries of the same length, and each problem for which that reader refuses a tree's notes are findings; a tree whose notes it refuses has no owner for any path.

### dependency

The inventory lists every edge of each changed file, and each end resolves to a repository path and a component:

- A Go import edge of a changed Go file the head holds: `go list -e -find` in the file's module of the head tree resolves each import path to its source directory, through the head's `go.work` where it uses that module.
  A Go file in no module, one `go run` builds alone, resolves its imports from the tree's root through that `go.work`.

- A TypeScript edge of a changed `.ts`, `.tsx`, `.mts` or `.cts` file: a relative specifier names the file it resolves to, a `.js` specifier its `.ts` source among them, and a workspace package (`@legion/...`, `@sjawhar/...`) the directory of the one `package.json` that carries its name, or the file its `exports` name, or the package's own file, for a subpath.
  A dynamic `import(...)` and a `require(...)` give their specifier quoted or as a template literal.
  An import is read from code alone: an `import`, `export ... from` or `require` in a comment, a string, a regular expression literal or the text of a template literal is none, and one in a template literal's `${...}` is code.
  A `/` after `)`, `}`, `++` or `--` can be division or the start of a regular expression, so where a regular expression could close on its line, the file is read both ways.
  Where the two readings find different imports, the file's imports are unknown: it gives one unresolved edge naming that line in place of its imports, whether the head's file or the base's holds the `/`, and its fixture references (below) are a finding on the dependency row.
  A `?query` and a `#fragment` come off a specifier before it resolves, as Bun's cache-busting imports (`./envoy.ts?case`, `` `./envoy.ts?${query}` ``) carry one; a specifier that starts with `#` keeps it.
  A template literal whose module part holds a `${...}` names no file the runner can read.

- A wire edge of a fixture under `packages/contracts/fixtures/`: its producer test is a `_test.go` file that declares the `-update` flag, by a call `flag.Bool("update", ...)` or `flag.BoolVar(p, "update", ...)` of the package `flag` under the name the file imports it by, or contains an `if *update` guard whose `update` is the package's `-update` flag.
  The declaration and the guard are read as Go syntax, excluding comments, strings and locally shadowed names, and sharing a package with the flag's declaration alone makes no reader a producer.
  The guard's `update` resolves through `go/types`, over the file and the files of its directory that declare its package, each import opaque, to the variable it names, which such a call must initialize, assign or bind, so a sibling's plain `var update = new(bool)` makes no producer.
  The producer test must also name the fixture, or the directory that holds it, by a path literal, repository-relative or relative to the test's directory.
  Its readers are the other files that read it: by their `//ci:reads` lines where they have any, and otherwise by a TypeScript import of the fixture or a string literal of a test file (`_test.go`, `*.test.ts`) that names the fixture or its directory.
  A non-test source that names a fixture or its directory in a string reads nothing, so the runner's own constant for the fixtures' directory makes it no reader.
  Each reader has an edge to the producer test that names the fixture most closely, or to the fixture itself where no producer test writes it.
  A fixture is the change's when the range changes it or a changed file names it, and an edge is listed when the range changes its reader, its producer test or its fixture.

An edge is changed when the head holds it and the base did not.
For a modified file, that is an edge whose kind and target (the Go import path, the TypeScript module, the fixture and its producer test) the base's version of the file did not hold; for a renamed file, the base's version at its old path; for an added file, every edge.
A TypeScript module compares as the path a relative specifier names from the file's directory, and as written otherwise.
A wire edge is changed when the base's reader did not read the fixture, the base's producer test did not write it, or the fixture is new.
`architecture.json` keeps every edge with its `changed` flag, and the row judges the changed ones alone: an edge the base held already was the base's to declare.

A standard library package, a third-party module and a runtime built-in (`node:`, `bun:`) are outside the model.
An edge between two components is declared when the source component's own `depends_on` names the target: a Go or TypeScript import edge with the kind `build`, since an edge where one component imports another's code is `build` (the root `ARCHITECTURE.md`, "Component notes"), and a wire edge with either kind.
`architecture-check`'s rules (`internal/dispatch/architecture/notes`) make no child take its parent's `depends_on` and make containment no dependency, so an edge from a component to its parent needs the parent in its `depends_on` too.
A changed edge that is undeclared, that has an end no note owns, or whose end does not resolve (an import `go list` cannot find, a specifier or a package subpath that names no file, a template literal whose module part is not static text, a fixture name that names nothing the head holds, a name of a fixture the range deleted) is a finding: missing source data fails the row, never skips it.

### schema

The run builds the head's own checker, `go build ./cmd/architecture-check` in the head tree's `packages/envoy`, runs it there as `architecture-check ../../.dispatch/architecture`, and keeps its output and exit status.
A checker that does not build stops the run with exit 2, so what the go command prints while it downloads or builds is never a finding.
A nonzero exit of the checker, such as for a front-matter key the notes do not have, is a finding, with each line the checker printed.
The runner applies none of the checker's rules itself: it takes only `depends_on` and `paths` from the checker's reader, and leaves `parent`, every other key, and the prose under the front matter, to the checker.

### boundary

A logic package is a directory with at least one non-test Go file that the default build compiles, whose non-test build reaches no NATS package (`github.com/nats-io/...`): its non-test files import none, and none of the repository's packages they import reaches one, transitively.
The head and the base read each selected directory's logic status alike, from the default build: `go list -e -deps -json=ImportPath,Dir,Standard,GoFiles,CgoFiles,Imports,Error,DepsErrors,Incomplete <import paths>`, which compiles nothing, in the directory's module, through the tree's `go.work` where it uses that module, kept in the `logs/go-list-logic-*` files above.
So a directory whose non-test files only a tag or another platform brings in is no logic package at either end, and a test read in a tagged build is judged by its package's default build too.
An intermediate build can select a directory while its test files still need helper tags; only the final binary's changed-package links cause its default logic status to be read and reported.
A third-party package's own imports are not followed; the repository's are, so a package that reaches NATS through `internal/bus` is no logic package.
`package_boundary_imports` lists each import that reaches NATS, with the NATS package it reaches.
A directory whose default dependency graph cannot be read, including an import cycle, has an incomplete inventory rather than a clean logic classification.
The same failure at the base cannot supply reusable evidence for a tagged test whose tagged build is readable.

A test of a logic package that reaches real NATS is a finding, judged against the base as "Against the base" says.
A test reaches real NATS when its reach (see "The test and helper inventory") holds a reference to `testnats.Start*`, `testnats.URL`, `testnats.Connect`, `testnats.JetStream` (of a package whose import path ends in `/testnats`), `bustest.HeldClient` (of one that ends in `/bustest`), the NATS client's `Connect`, the NATS server's `NewServer` or `test.Run*`, or a call of `exec.Command` or `exec.CommandContext` whose constant argument names `natsd` or `nats-server`.
Each marker is the package-level object the type checker resolves the name to, so a local of the same name as a package or a helper, in any scope, hides nothing.

A logic package whose test binary (the listing's `P.test`) links no `github.com/nats-io/` package cannot reach real NATS, and its tests need no more for this row.
Otherwise each call in the reach of each selected test of the package that does not resolve is a finding naming its `file:line`, the call and why: the test's `logic_unresolved`, judged against the base too.

### clock

A socket operation reached in a `testing/synctest` bubble is a finding: a socket deadline test uses `clocktest.Fake`.
So is each call in a bubble that does not resolve, since what it reaches cannot be judged.
Each is judged against the base, as "Against the base" says.

A call that resolves to `testing/synctest`'s `Test` or `Run` starts a bubble.
Its callback, argument 1 of `Test` and argument 0 of `Run`, resolves as any value does (see "The test and helper inventory").
The bubble holds each body the callback resolves to, and each body the call graph (see "The reach of a test") reaches from those.
The callback is where the clock question starts inside the test's reach; it is no root of its own.
A wrapper such as `testwait.Bubble` that passes its own parameter to `synctest.Test` is followed through that parameter's call sites, so the callback its caller gives it is in the bubble, while a setup callback the wrapper calls before `synctest.Test` stays outside it.
The call graph has one edge for each callee of a body, whatever the calling context, so a body in a bubble brings into it each body it calls anywhere in the reach.

A bubble the walk cannot see cannot be judged, so three more are findings:

- A bubble whose callback holds a value the walk cannot see: one made outside the repository, or one that does not resolve, such as what code outside the repository passes a parameter of a function it is handed.

- A call that passes `synctest.Test` or `synctest.Run` itself to code outside the repository: a function or method outside it, a function value made outside it, or one the walk cannot see.

- A call outside a bubble that does not resolve, where a function used as a value, with the signature of the call's callee, reaches `synctest.Test` or `synctest.Run`.
  The functions are those of the reach the finding takes its candidates from (see "Against the base"): the test's own fixpoint for a test-keyed finding, the binary's `TestMain` and initializer reach for a binary-keyed one, which the base counts over.
  A function used as a value is one a reached body uses as a value, as "Against the base" says for candidates, `synctest.Test` and `synctest.Run` included.
  It reaches them when it, or a body it reaches through its direct calls, the function values it names and the calls that reach's fixpoint resolved, calls one or names one as a value.
  So a table entry of type `func(*testing.T)` whose body calls `synctest.Test`, called through a value the walk cannot see, is a finding, though its type is neither of `synctest`'s signatures.

A call outside a bubble that does not resolve because one of its callees is a repository function whose body the walk cannot enter, such as one written in assembly, or that hands such a function to code that may call it, is a finding of this row too, since what it reaches cannot be judged, unless it may start a bubble the walk cannot see.

A socket operation is a call of a function or method outside the repository, by its package, receiver type and name:

- `net`: the functions `Dial*`, `Listen*`, `Lookup*` and `File*` (`FileConn`, `FileListener`, `FilePacketConn`); any method of the interfaces `Conn`, `Listener` and `PacketConn`, of the conn and listener types `TCPConn`, `UDPConn`, `IPConn`, `UnixConn`, `TCPListener` and `UnixListener` (their I/O methods come from `net`'s unexported `conn`, which counts too), and of `Dialer`, `ListenConfig` and `Resolver`.
  Data functions such as `ParseIP`, `JoinHostPort` and `Pipe` are none.

- `crypto/tls`: any method of `Conn` and `Dialer`, and the functions `Dial`, `DialWithDialer` and `Listen`.

- `net/http`: `Do`, `Get`, `Head`, `Post` and `PostForm` of `Client`, `RoundTrip` of `Transport`, `ListenAndServe`, `ListenAndServeTLS`, `Serve`, `ServeTLS`, `Shutdown` and `Close` of `Server`, and the functions `Get`, `Head`, `Post`, `PostForm`, `ListenAndServe`, `ListenAndServeTLS`, `Serve` and `ServeTLS`.

- `net/http/httptest`: `NewServer`, `NewTLSServer` and `NewUnstartedServer`, and `Start` and `StartTLS` of `Server`.

- Passing a value whose static type is one of these socket types to code outside the repository (a function or method outside it, a function value made outside it, or one the walk cannot see): `net`'s `Conn`, `Listener`, `PacketConn` and its conn and listener types, `*tls.Conn` and `*nats.Conn`, such as `bufio.NewReader(conn)`, `io.Copy(w, conn)` or `jetstream.New(nc)`.

- The NATS client, `github.com/nats-io/nats.go` and the packages below it such as `jetstream`: a connection is a socket operation unless it is made with `nats.InProcessServer`, which connects through an in-memory pipe and opens no operating-system socket.
  So `nats.Connect` is one unless one of its option arguments resolves only to calls of `nats.InProcessServer`, and `Options.Connect` always is.
  Every method of a type of those packages called on a value of a connection that is not in-process is one: `*nats.Conn`'s, `JetStream`, `KeyValue`, `Subscription`, `Msg.Ack` and the rest.
  A NATS value belongs to the connections of the NATS values it was made from: `jetstream.New(nc)` and `nc.JetStream()` to `nc`'s, a message a subscription on `nc` delivers to its callback to `nc`'s, and a field read from a NATS value to that value's.
  A NATS value made from none, such as a message the test builds, belongs to no connection, and its methods are none; one whose origin the walk cannot see belongs to a connection that is not in-process.
  A method of such a type called through a method value is judged by the connection of the value the method value was taken from, through SSA's bound method and, for a method promoted through an embedded field, its wrapper, and one whose receiver the walk cannot see is one whatever its connection.
  So is a call of a method of an interface the repository declares on a value that holds a NATS value of a connection that is not in-process, and passing a `*nats.Conn` of one to code outside the repository.
  A `nats.Connect` to a server's address in a bubble is a finding.

Inside a bubble, a call of code outside the repository (a function or method outside it, a function value made outside it, or one the walk cannot see) that takes a socket value, as its receiver or an argument, is a socket operation too, and so is a call of a method of an interface the repository declares whose receiver holds one.
A method value of a method outside the repository, such as `w.Write` or `bufio.NewReader(c).Read`, keeps the value it was taken from as its receiver, so a call of it takes the values that receiver holds, as a call of the method does, and its results take the socket values that receiver holds.
A socket value is:

- the result of a socket operation, such as the conn `net.Dial` returns or the response `http.Get` returns;

- a value read from a package-level variable of `net`, `net/http`, `crypto/tls` or the NATS client's packages, such as `http.DefaultTransport`;

- the result of a call of code outside the repository that takes a socket value as its receiver or an argument, such as `bufio.NewReader(conn)`;

- a field read from a socket value, such as `resp.Body`;

- a value whose source the walk cannot see (see "The reach of a test"), or the result of a call that does not resolve, where its type is one of `net.Conn`, `net`'s connection types, `*tls.Conn`, `*http.Transport`, `io.ReadWriteCloser` or `http.ResponseWriter`, or an interface that one of them implements, such as `io.Writer`, `io.Reader` or `any`, and the test binary links that type's package.

A NATS connection that is not in-process is a socket value too where a value of a type none of the NATS client's holds it, such as an `io.Closer`; a value of a NATS type is judged by the NATS rules above.
A value of `error`, `context.Context` or `fmt.Stringer` is never a socket value, but where its dynamic type can hold a function, a NATS value or a socket, or the walk cannot see it, it is a value the walk cannot see once it is converted to a type the walk follows for its socket values (see "The reach of a test").
Such a call is listed as `<call> takes a socket value: <its source>`, where the source is `the result of <operation> at <file:line>`, the variable, such as `http.DefaultTransport`, `the NATS connection made at <file:line>`, or `a value the walk cannot see: <why>`.
A call that is a socket operation already is listed once, as that.

The inventory records each test's `clocktest.Fake` too: a reference to `clocktest.New`, `clocktest.Held` or `clocktest.Fake` of a package whose import path ends in `/clock/clocktest`.
`socket` lists every socket operation the test's reach holds, in a bubble or not, a call that takes a socket value only in a bubble, and `synctest` every reference to `synctest.Test` or `synctest.Run`.
`synctest_socket` lists those in a bubble, and `synctest_unresolved` the calls in a bubble that do not resolve and the bubbles the walk cannot see; the clock row judges both.

### engine

Every JetStream consumer creation in the head's changed non-test Go files is inventoried with its durable-name expression and filter: the calls `CreateConsumer`, `CreateOrUpdateConsumer`, `UpdateConsumer`, `AddConsumer`, `CreatePushConsumer`, `CreateOrUpdatePushConsumer`, `OrderedConsumer` and `PullSubscribe`, the NATS client's `Durable` option, and each `ConsumerConfig` literal.
A `ConsumerConfig` literal is a composite literal whose type, read through `go/types` over the file and the files of its directory that declare its package, each import opaque, and through any alias, as `types.Unalias` reads it, is a type named `ConsumerConfig`.
A durable whose name expression holds `role`, in an identifier, a selector or a string, is named per role, and is a finding.
A project durable of the daemon, `legion-go-<project>-<lane>`, the fourth `-kept` among them, holds none.
A changed non-test file outside `packages/envoy/cmd/listener` that imports a NATS package and calls `Consume`, `Messages`, `Fetch`, `FetchNoWait`, `FetchBytes` or `Next`, and that refers to `AgentSubject`, `LegacyAgentSubject` or a string holding `notifications.agent.`, is a second delivery engine, and a finding.
`deliveries` lists each changed file that does either, with what it does.

## The test and helper inventory

A test is selected when its test binary links a changed package: a package of a directory that holds a Go file the range adds, changes or deletes, both ends of a rename included.
A changed `_test.go` file is in its own directory's test binary alone, since no other binary links a package's tests; a changed non-test Go file is in every binary that links its package.
Every test of each such binary is selected, in each Go module of the head tree and each build its test files declare, so a test of another directory or another module that links the package is selected too.
Such tests are judged at the head and at the base under their own keys, and each records why it was selected: `its test binary links <package>`.
A changed Go file whose build constraint is `ignore` alone is read by no build, so it changes no package.

No selection listing compiles anything; an extended build is found by the type check of its declared build's listing (see below).
For each Go module of the head tree, the inventory runs `go list -e -deps -test -json=ImportPath,Dir,Deps,Error,DepsErrors ./...` in the module's directory of the head tree, through the head's `go.work` where it uses that module, and keeps its arguments, output and exit status as `logs/go-list-rdeps-<module>.*`.
A test binary of that listing, `P.test`, links a changed package where its own directory holds a changed Go file, or the directory of a package its `Deps` name holds a changed non-test Go file.
A package is matched by its directory, not its import path, so a copy of a module that declares the same import paths in another directory links none of the changed packages.
`./...` skips a directory that only a tag builds, so the module is listed once more for each build its test files declare (see below), as `logs/go-list-rdeps-<build>-<module>.*`.
An extended build (see below) is listed once more over the directories that move to it, as `logs/go-list-rdeps-extended-<build>-<module>.*`.
A selection listing that exits nonzero or writes no JSON stream is a finding on the boundary and clock rows, and so is a test binary it gives an error that links no changed package, which may link one the listing could not read.
In a build on another operating system, a test binary whose every error names a package whose files that build's constraints all leave out, and which the default operating system's build with the same architecture, tags and `CGO_ENABLED=0` brings files of, cannot be made on that system: none of its tests is selected there, and it is no finding.

For each module, the inventory then runs `go list -e -test -deps -export -compiled -json=<fields> <import paths>` once over the directories of the default build's selected binaries and the directory of each changed Go file the head holds, through the head's `go.work` where it uses that module, and keeps its arguments, output and exit status as `logs/go-list-deps-<module>.*`.
A directory of a changed Go file in no module is a finding on the boundary and clock rows.
In that listing, `P [P.test]` holds the package with its own `_test.go` files, `P_test [P.test]` its external tests, and `P.test` the test binary, whose `Deps` say what the binary links.
Each repository package of the listing, one whose `Dir` is in the head tree, is type-checked from source with `go/types`: its `CompiledGoFiles`, each import through its `ImportMap`, the module's Go version, and the `gc` sizes of the build's architecture.
Every other package is read from the export data `go list` wrote, with one `go/importer` importer for the listing.
Only the toolchain that wrote export data reads it, so `architecture.sh` takes `go env GOVERSION` in the head tree (`logs/head-go-version.*`), prints it, and builds and runs the inventory with `GOTOOLCHAIN` set to it.
Where a module of the head tree (a `go.mod` outside `testdata`) has a `go` line newer than that version, `go list` refuses that module under it, so the run takes the newest such line instead, `1.N` read as `go1.N.0`, and go fetches that toolchain.
The inventory's own module needs Go 1.26.0 or newer, so where that toolchain is older the run stops at `inventory-build` with exit 2.
Before its first go command, the inventory reads the go environment once, `go env -json` of `GO111MODULE`, `GOFLAGS`, `GOOS`, `GOARCH`, `CGO_ENABLED`, `GOEXPERIMENT`, `GOFIPS140`, each architecture's level (`GOAMD64` and the rest), `GOTOOLCHAIN` and `GOVERSION`, in the head tree's root with `GOWORK=off`, and exits 2 where that fails.
It then runs each of its go commands, at the head and at the base, with each of those variables but `GOVERSION` set to the value read, so all of them build in one environment, which `logs/inventory.err` names on its `go environment:` line.
The inventory is incomplete, a finding on the boundary and clock rows naming the package and the error, where the listing exits nonzero or writes no JSON stream, a package of the listing that a listed directory's test binary links carries an `Error`, a listed directory's package carries `DepsErrors`, such a package does not type-check, or export data does not read.

A `_test.go` file the default build leaves out, by a `//go:build` line or a `_GOOS` or `_GOARCH` file name, is read in a build that brings it in:

- The build is the smallest that satisfies the file's constraint, as go/build's `MatchFile` reads it in the go command's context of the module's default build (see the pre-existing incomplete inventory below): the fewest `-tags`, the default `GOOS` and `GOARCH` wherever any set of tags satisfies it, and another operating system, then another architecture, only where none does, in the order `darwin`, `windows`, `linux` and the rest, so a `!linux` file is read as `GOOS=darwin`.
  A tag that context sets, a release tag or a tool tag such as `amd64.v1` on amd64, holds there and is never added; `cgo` holds where that context enables cgo, and only on its own `GOOS` and `GOARCH`, since another platform's build sets `CGO_ENABLED=0`; another architecture drops the context's tool tags of its own architecture.
  The tag `ignore` is never set, and a file whose constraint is `ignore` alone is skipped, since no build reads it.

- A module's test files declare each build one of them needs: each `_test.go` file of the module's directories in the head tree, outside `testdata` and `vendor` directories and directories and files whose names start with `.` or `_`, as a go command reads them.

- Each declared build runs one more selection listing of the module, and one more listing of it, kept as `logs/go-list-deps-<build>-<module>.*`, over each directory that has a file needing the build, with `CGO_ENABLED=0` where the platform differs.
  It lists such a directory where its test binary links a changed package in the default build or in any declared build, and where a test file of the directory needs a declared build that sets a tag this build does not, since only this listing's type check finds whether the directory extends to a build that links one (see below).
  Discovery does not exclude a directory by its source imports: a vendored dependency or a workspace member's replacement can lead back into a changed repository package, and only the extended build's actual links select its tests.
  A directory the build cannot make the binary of on its operating system is still listed to find its extension, and is inventoried in no build that cannot make its binary.

- That build inventories the tests declared in those files alone, so no test is inventoried twice, and each test's `build` names the build it was read in (`tags=e2e`, `GOOS=darwin`), empty for the default build; `build_constraint` keeps the file's `//go:build` line.

- Where the type checker finds names undefined in a directory's test files in that build, each test file by its physical name, whatever a `//line` directive names it, the build also takes the tags of the build that brings in each test file of the same directory and package clause that it leaves out and that declares one of those names at package level, and the directory moves to that extended build (`tags=failover,multiprocess` for a `failover` file that calls a helper of a `multiprocess` file).
  The extended build runs a selection listing of its own, `go list -e -deps -test` with its tags over the directories that move to it, and selects a directory whose test binary links a changed package there, or that the default build or a declared build selects, unless it cannot make the directory's binary on its operating system.
  Since a constraint can negate a tag, the extended build can link a package that no other build of the directory links: where an `a` test file calls a helper of a `b` test file beside a `c` test file and imports `Q`, which imports `P` through a file constrained `b && !c` alone, only `tags=a,b` links `P`.
  It lists, type-checks and inventories the selected directories once more, where it inventories the tests of each directory's files that needed the declared build alone, and none of a file that only the added tags bring in.
  A name that no such file declares adds no tag and leaves a selected directory's inventory incomplete, a finding naming the type checker's errors of it, unless the extended build's inventory is a pre-existing incomplete one (below), which is decided first; a directory that still does not type-check, in the extended build or where no tag was added, is the finding below.
  A directory that a declared build lists only to find its extension, and that no build selects, is inventoried in no build; where that listing holds no package for it, as when its `go list` fails, its extension is unknown, and its inventory is incomplete, as a selected directory's is.

- A file of a directory the default build's listing reads that no build satisfies, and one whose build's listing does not compile it, is a finding on the boundary and clock rows, and so is one whose build's listing does not type-check, unless that build's inventory is a pre-existing incomplete one (below).

A build that still does not type-check, including one whose test files use a name no test file declares, is an incomplete inventory, with one exception, a pre-existing incomplete inventory.
That is a build that a test file's constraint declares, never the default build, whose listing at the head has no fault but that it does not type-check, where every type error is in a file the default build leaves out at the base and at the head, no file whose constraint declares that build in its module, at the base or at the head, is a path of the range's diff, either end of a rename included, and the base's listing of the same build and import paths has no other fault either, and the same complete list of type errors: each error's file relative to its tree, its line and its message.
Whether the default build leaves out a file is read in each tree as go/build's `MatchFile` matches it in the go command's own context of the module's default build, the `GOOS`, `GOARCH`, `CgoEnabled`, compiler and build, tool and release tags that `go list -f` gives of `context`, so cgo, the tool tags and the tags of the environment's `GOFLAGS` count as that build counts them, as they count where the inventory finds the build that reads a test file.
Where `go list` gives no such context of a module, its inventory is incomplete, a finding on the boundary and clock rows, and no file's build or exclusion is read from it.
A listing does not type-check, and has no other fault, where the type checker finds errors in the packages its directories' test binaries link, and every error `go list` gives it is the compiler's output for one of those packages, headed `# <package>`, as `go list -export` gives a package that does not compile.
A declared build extended with the tags its test files need is that declared build: its declaring files are those of each declared build its extension started from in a directory, since two declared builds can extend one directory to one build, the base lists it with the same tags, and besides those files, no file whose build brought in a tag it added to any of them may be a path of the range's diff either.
The base's listing runs for this comparison alone, in the base's tree with the head's toolchain, through the base's `go.work` where it uses the module, and its type errors make no module and build one whose base cannot be read.
A pre-existing incomplete inventory is no finding: none of the build's tests is inventoried or judged, the boundary and clock rows list it in `preexisting`, and `preexisting_incomplete` keeps it, sorted by module and build, with its `module`, its `build` (as `tags=e2e`), its `declaring_files` (the head's files whose constraint declares the build), and both complete lists, `head_type_errors` and `base_type_errors`, each error with its `file`, `line` and `message`.
Any other incomplete inventory fails its rows.

A file whose build needs the `odatrace` tag builds only against the hooked nats-server that `packages/envoy/scripts/forced-order.sh` prepares, so that build's listings, the selection's and the inventory's, run in the workspace the head tree's own `packages/envoy/scripts/forced-order-prepare.sh` prepares, with no exception.
For each module whose test files declare the `odatrace` build, the inventory runs that script once, as `bash <head>/packages/envoy/scripts/forced-order-prepare.sh -C <module> -out <dir>` with the `GOWORK` of the module's default listing and `<dir>` a new directory in the run's scratch directory, and keeps its arguments, output, standard error and exit status as `logs/forced-order-prepare-<module>.*`.
At the base, the script is the base tree's own, and where the base holds none, as a base that predates it does, a copy of the head's placed in the base tree's `packages/envoy/scripts`, so it applies the base's own hooked patches, which it reads from its own directory.
Each listing then runs with each line of `<dir>/go.env` added to its environment and the lines of `<dir>/go.flags` before its `-tags`.
A preparation that fails leaves that build's selection incomplete, one finding on the boundary and clock rows naming the script's log, and so does a listing or a type check in the prepared workspace that fails.

This selection follows Go's in-process package links, not the full Bazel graph or every possible execution of Go code.
An extra build judges only newly included test files, not tagged variants of default-build tests or every combination of tags.
Changed non-Go build inputs do not select Go tests.
Fuzz functions are roots of the binary's fixpoint, but have no standalone boundary or clock row, and the inventory does not expand fuzz inputs.
Opaque `any` container elements preserve socket and NATS values, not arbitrary function identity; a reached type assertion remains unresolved.
The resolver and unseen-value rules below define what the inventory can judge.

### The reach of a test

The reach is computed by Rapid Type Analysis with context-insensitive fixpoints, by the inventory's own rules below, over each body's SSA form (`golang.org/x/tools/go/ssa`, built from the type-checked packages with `ssa.InstantiateGenerics`, so each instance of a generic function or method has a body of its own, typed by its type arguments), one test binary at a time.
A generic declaration's own body is never entered: a fixpoint that reaches it stops the run as a runner defect.
Each test binary, the listing's `P.test`, has one fixpoint, from every body `go test` can start the binary at: each test, benchmark, fuzz target and example of its `_test.go` files (`TestXxx`, `BenchmarkXxx` and `FuzzXxx` with one parameter, `ExampleXxx` with none), its `TestMain`, and each `init` function and the package-level variable initializers of each repository package the binary links, by the listing of `P.test`'s `Deps`.
A fixpoint's reach is each body its roots reach through calls, the bodies handed to code outside the repository, and the methods of the types converted to an interface in it.
A function named or written as a value and never called, or handed to no code outside the repository, adds nothing to it.

Each selected test is walked: its walk holds each body the binary's call graph reaches from the test, from its `TestMain` and from the initializers.
The test's helpers are the functions and methods of its own directory in the walk, each as its name or `Receiver.Name`, with its `file:line`.
The walk reads the test's evidence too.
The test's own fixpoint, from the test, its `TestMain` and the initializers, reads its evidence again, and the rows judge that evidence, where the walk starts a bubble, where it reaches a call that does not resolve, where its evidence gives the boundary or the clock row a finding, where its bodies hold a call through a function value or of an interface's method whose candidates (see "Against the base") can start a bubble, and, in a logic package whose test binary links NATS, where its bodies hold any call through a function value or of a method of an interface the repository declares; the test's helpers stay the walk's.
Whether a call's candidates can start a bubble is read once for each binary, over every body of the repository packages it links, reached or not, where an instance of a generic function, each body nested in it, and SSA's wrapper of a method of an instance count only when the binary also links the package of each type they take, since the listing holds a package's test variant `P [P.test]` beside `P` and the binary links one of them: a body can start one when it calls or names `synctest.Test` or `synctest.Run`, or calls, names as a value or hands to code outside the repository a body that can, or converts to an interface a type whose method can, or holds a call that can.
A call through a function value can where a function of its signature that those bodies use as a value can, or where `synctest.Test` or `synctest.Run` has its signature and those bodies use it as a value; a call of an interface's method can where the body SSA gives that method on a type those bodies convert to an interface, and that implements the interface, can.
Without candidates, the binary's fixpoint holds what each test's own fixpoint holds, so the boundary row's evidence, and the clock row's findings in a walk that starts no bubble, can only be larger in the walk.
A bubble's verdict can be smaller in the walk: a connection counts as in-process only while every option it is given is `nats.InProcessServer`'s, and another test can fill the location a callback is read from.
A test's own fixpoint takes a candidate only for a call it finds empty or unknown, and the first such call is one the walk holds, so a test whose walk meets none of these conditions has no evidence in its own fixpoint that the walk lacks, and its evidence is the walk's.

A binary's walks run at once, up to `GOMAXPROCS` at a time, and then its per-test fixpoints do the same.
The walks share the binary's reads of bodies and bubbles, each made from the binary's fixpoint, which no walk changes, so the first read of each stands for every walk, and every reader shares the program's one label for each helper.
The walks and per-test fixpoints read facts the program and the binary built before them: every body's template, the walks' binary fixpoint, the seed every test's own fixpoint starts from and the places of the binary's shared package state.
Once the seed or a layer is solved, nothing adds to it, so its sets of values are frozen and equal sets are kept once.
Where a flow brings a frozen set into a location, the state above refers to the set and lists only the values it adds itself; a set of 16 values or fewer is copied, and a location that lists 16 values or fewer is searched value by value.
Before the per-test fixpoints start, the binary reads each body the seed reaches once, in the seed, and lists for each location, call and function the bodies whose read, or whose calls' settling, consulted it.
It then drops its original fixpoint and reader so they do not stay alive alongside the per-test states.
For the shared-state write rule, it retains the original reached altered bodies and their resolved call targets, not the seed's answers.
A test's own fixpoint adds values to locations and callees to calls over the seed's, so a test takes the seed's read of a body where its own fixpoint added none to what that read consulted, and reads the body itself otherwise; either way the read is the one the test's own state gives.
A call the test settles as one with no callee needs no new read: it had no callee when the body was read, and that read says so.
The seed has settled the calls of each body it reaches, so each round of a test's own fixpoint, and the check after its last one, looks only at the calls of the bodies the test adds, those of the layer's bodies, and of the seed's bodies the layer adds to, that the layer leaves with something to settle, and those of the seed's and the layer's bodies that the test itself adds to.

A refined test is certain to reach each repository function or function literal that a call in its body holds as its callee, rather than reads from a location, or hands so to a function outside the repository, such as `t.Run`, and each one that such a body reaches so in turn.
Of the functions that two or more refined tests of the binary are certain to reach, the binary gives one at a time a layer, the one whose layer saves the most, until none saves any: a layer costs the bodies of its function's closure in the binary's call graph, past the bodies the seed reaches, and saves each test that takes it as many, less those of the smaller layer the test had.
So a test takes the largest of the layers whose function it is certain to reach.
A layer is a state on the seed in which its function is entered with its parameters empty and the flows are solved, with no round that empties a call or files a candidate.
A test certain to reach that function enters it in its own fixpoint, which is flow-insensitive, and the flows are monotone, so the first solution of the test's own fixpoint holds every fact of the layer; the test's own state on the layer therefore settles to the fixpoint its own state on the seed settles to.
A test that takes no layer starts on the seed.
Each layer reads its own bodies, and the seed's bodies whose seed read does not stand on it, the way the seed reads its bodies, and a test takes a layer's read, else the seed's, where no state above that read's own added to what it consulted.
A layer is built when the first test that takes it starts, and dropped when the last one ends.
The tests run grouped by their layer, those on the seed first, so only the layers of the tests in flight are alive at once, and each test's result keeps its own place in the report.
The binary's progress line names its layers, the bodies they held, the most alive at once, and how many tests take one.
The tables of locations and values they still fill are shared under locks, and the answers are taken in the tests' order, so a run gives the same bytes as one that takes the tests one at a time.

The fixpoint runs over calls, stores and conversions together, until no location gains a value.
It follows every value of four kinds of type: functions, the NATS client's types, interfaces the repository declares, and `error`, `context.Context` and `fmt.Stringer`, whose locations hold the dynamic types of their values.
An interface the repository declares is an interface type declared in a repository package, or one written with no name that has methods, none of them an unexported method of a package outside the repository; which package declares an exported method is no part of a type's identity, so identical types, such as `interface{ io.Closer }` and `interface{ Close() error }`, are judged alike.
Of every other interface but `error`, `context.Context` and `fmt.Stringer`, and of each pointer to a struct type declared outside the repository, it follows the socket values (see "clock") alone: a location of such a type holds socket values and NATS connections and nothing else.
Its locations are each variable, parameter and result; each struct field, one location for that field of every value of the struct type; one location for each element or key type, by type identity as `types.Identical` reads it, so a parameter name or an alias makes no second location, shared by the elements of every slice, array, map and channel and the keys of every map of that type, so aliasing, `copy`, `slices.Clone`, a comma-ok lookup and passing a container to a callee hide no value; and each call's results.
Its values are a function or method, a function literal, a value code outside the repository made (by the call that made it), a NATS connection (by its `Connect` call), the dynamic type of a value converted to an interface the repository declares or to `error`, `context.Context` or `fmt.Stringer`, a value the walk cannot see, with why, and a socket value, with where it comes from.

A call resolves through these rules, and through nothing else:

- A function or method the type checker names, or SSA's instance of a generic one.
  A callee of the repository joins the reach, with its parameters and receiver taking the call's arguments and receiver; one outside the repository is classified, as the clock and boundary rows say, and not entered.
  An instance's parameters, results, variables and the fields of a generic type's instance are locations of their own, typed by the instance, and its findings are named by its generic declaration, so a call in it reads as one call however many instances hold it.
  So are the parameters and results of SSA's wrappers, thunks and bound methods, and the parameters of the body of a loop over a function.
  Each struct type has fields of its own, by its identity and not its spelling, also where Go gives two types one field, as it gives `type B A` the fields of `A` and `G[int]` and `G[string]` a field whose type names no type parameter.

- A function value, through each value its location holds.
  A parameter holds the arguments of each call site of its function in the call graph as the fixpoint builds it, calls through values and interfaces included, and a variadic one each of its arguments.
  A variable holds each `:=`, `=`, `var` and `range` assignment to it in the reach, a result each `return` of its body, a field each store into it in the reach, keyed and positional composite literals included, and an element or a key each store into a container of its type.
  A struct converted to another struct type gives each field of the result the values of the operand's field at its index, and a pointer to a struct converted to a pointer to the other type gives each field of either struct the other's values too, since both point at one struct.

- A method of an interface: the body `ssa.Program.MethodValue` gives that method on each type the reach converts to an interface, from any package (the repository's, the standard library's or the NATS client's), and on each dynamic type the receiver holds.
  That body is a repository method or an instance, or SSA's wrapper of a method promoted through an embedded field, which is entered as any body is, so its call of the field's method resolves by these rules: `F.Do`, a method of the function type `F`, promoted onto `struct{ F }`, calls the function that field holds, and `Write` promoted onto `struct{ io.Writer }` calls the `Write` of each value that field holds.
  A wrapper of a method promoted onto a type declared outside the repository is not entered: the call is classified as the method it wraps.
  A method expression is SSA's thunk of the method, and a method value of a repository type or of an interface is SSA's bound method; each is entered as any body is, the thunk with its first argument as the receiver and the bound method with the value it was taken from, so `io.Writer.Write` reaches the `Write` of each value its first argument holds.
  A wrapper, thunk or bound method has the package that declares its receiver's named type, or the package whose code names it where that type is an interface or has no name, and is named `<type>.<method>, promoted through an embedded field`, `<type>.<method> as a method expression` or `<type>.<method> as a method value`.
  Each package whose code converts to one type with no name has a wrapper of its own, and a binary enters the wrapper of a package it links.
  SSA keeps one body for identical types, so the packages a body takes are read from what makes types identical: an interface counts by its methods, whatever interfaces it embeds.
  An unexported method or field counts the package that declares it by its import path, as Go's type identity does, so the binary of a package's test variant links it as well.
  `<type>`, each other type a finding's text gives, and the receiver of an interface call are written from that identity too, so a finding's key is the same whichever package's code SSA read first.
  A type declared in a function is written with that function's name, as `<package>.<function>.<type>`, and with `#2` and so on where the function declares several of that name.
  A wrapper, thunk or bound method has no syntax, so its one call is named by its name and placed at the declaration of its receiver's named type, which both ends of a range hold while they hold the type.
  Where that type has no name, the call is placed at the package clause of the first file of the package that has the body.
  The base comparison counts that call as one occurrence of its key wherever it is placed, so the wrappers of `T` and `*T`, which have one name, count once.
  A method of the standard library or the NATS client reached this way is classified as a call outside the repository.

- A value made outside the repository: the result of a call of a function outside it, a variable or a field of a package outside it, and a method value of a method outside it.
  A field of a struct written with no name is of no package, so it is not one of these unless the struct has an unexported field of a package outside the repository.
  It resolves, and where it names a function or method outside the repository, such as a method value `conn.Close`, it is classified as that function.
  A function value that a call of code outside the repository returns may call each function value that call was handed, so a body handed to `sync.OnceFunc` runs where the function `sync.OnceFunc` returns is called.

Any other value does not resolve: a type assertion, a type switch's variable, a value read through a pointer, a variable, a field or an element whose address a package the test binary links takes, in a body a fixpoint reaches or not, a value a range over a function yields, the result of a call that does not resolve, and what code outside the repository passes a parameter of a function it is handed.
A call through such a value does not resolve, and neither does a call of a method of an interface the repository declares on such a value or on one code outside the repository made, since the walk cannot see its dynamic type; that call's results do not resolve either, whatever other types' methods it reaches.
A method value of an interface the repository declares, taken from such a value or from one code outside the repository made, is a bound method whose call of the method has that receiver, so it does not resolve either.
Any other value of a type the walk follows that none of these rules gives a source does not resolve either: its reason is `a value no rule of the walk gives a source (SSA <kind>)`, such as `(SSA call of the builtin recover)` for what `recover` returns.
A value that holds nothing by construction takes no such reason: a nil constant, an address, whose target's values the location of its variable, field or element holds, a new map, channel or slice, and a value converted, sliced or selected from one of these.
A value converted to a type the walk follows from one it does not, such as `unsafe.Pointer` converted to a pointer or `error` to an interface the repository declares, does not resolve: `a value of <type>, a type the walk does not follow, converted to <type> (SSA <kind>)`.
A value of `error`, `context.Context` or `fmt.Stringer` converted to a type the walk follows for its socket values alone holds a socket value it held, nothing for a value code outside the repository made or a dynamic type that carries nothing, and otherwise does not resolve: `a value of <type> converted to <type> (SSA <kind>)`, then `, whose dynamic type <type> can hold a function, a NATS value or a socket`, `, which holds a value the walk cannot see` or `, whose dynamic value is a function`.
A type carries where it, or one of its fields, elements, map keys, channel elements or pointees, is a function, a NATS type, an interface or a type the walk follows for its socket values.
No value of a type the walk does not follow holds anything outside a location: each part of it is read from the location of its field, element, map key or channel element type, or variable, and a value read through a pointer the walk cannot place does not resolve, so a conversion that changes no type the walk follows moves nothing the walk could lose.
A type assertion, a map index and a receive in the comma-ok form give their value as the single-value form does, and each result of a call passed as all of another call's arguments, `f(g())`, is an argument of its own.
A type's tag, a socket value and a NATS connection are no callee, and a type's tag is held only by locations of an interface type, so a method of a function type entered through an interface takes the function itself as its receiver.
A call through a function value that holds no value the walk can see reaches no callee and does not resolve either, and neither does a call of a method of an interface the repository declares on a value that holds no dynamic type the walk can see, though other types' methods are its callees; each takes its candidates (see "Against the base") as any call that does not resolve does.
A call whose function value is only read from a field or a package-level variable of a repository package that no run of the binary writes calls nothing and resolves: no body the binary's fixpoint reaches moves a value into it, nor any body a candidate of a call that fixpoint holds with no callee, or with one it cannot see, reaches, closed over their calls, with those candidates filed for this question alone; its address is not taken; and, for a field, no value of a type that holds it is converted to an interface, converted to or from `unsafe.Pointer`, or handed to code outside the repository, to a method of an interface the repository does not declare or to a function value, any of which can write it where the walk cannot see.
Once a fixpoint is quiet, the runner reads each role of each call of the bodies it settles again, apart from the rounds that found them: its callee, the receiver of a method of an interface the repository declares, and the callback of `synctest.Test` or `synctest.Run`.
Each holds a value the walk enters, follows outside the repository or names an unknown for, or else has the reason the fixpoint recorded when it found the role empty, which the evidence names.
A callee that holds a type's tag, a role with no recorded reason and a value with sources written where no location holds it are faults of the runner, and the run stops with exit 2 and a `runner defect:` line.

Where these rules are silent, the inventory reads code as follows:

- A call through an interface the repository does not declare, such as `context.Context`, `io.Writer`, `error` or `testing.TB`, is a call into code outside the repository: a socket operation where the clock row names it, as `net.Conn`'s methods, and otherwise one the walk does not enter.
  It reaches that method of each type the reach converts to an interface too, so no repository type hides behind such an interface.
  A call through an interface written with no name that has an unexported method of a package outside the repository does not resolve, since which package declares the called method is no part of that type's identity.
  A method value of an interface is bound to the interface it was selected from, which SSA's nil check of it names, not to the one that declares the method, which SSA binds it to, so its call resolves as a direct call through that interface does.
  A value of a repository type converted to an interface declared outside the repository has each method that interface names join the reach from the body that converts it, since code outside may call them, with a function-typed receiver holding the converted value.
  An interface value changed or asserted to an interface the repository does not declare, such as `error` or `io.Writer`, converts each dynamic type it holds that implements that interface the same way, and any other value converted to a type the walk does not follow is handed to code outside the repository.

- A function or method handed to code outside the repository joins the reach from the body that hands it out, and the call graph has an edge from that body to it: an argument of a call of code outside, an element of such an argument, a value stored in a variable or a field of a package outside the repository, and an argument of a call of a function value made outside.
  So a goroutine, a deferred call and a `t.Run` or `t.Cleanup` callback run where they are handed out.
  Its parameters hold what code outside passes, which the walk cannot see, except that a NATS value a NATS call passes it belongs to that call's connections.
  Its receiver holds what the method value or the conversion that handed it out was taken from.
  A repository function whose body the walk cannot enter, such as one written in assembly, handed out this way is a finding the base cannot exempt, since no row can judge what it runs: as a bubble's callback or a candidate of one, a key of the clock row in that bubble, and otherwise a finding of the clock row at the call that hands it out, `<call>: hands <function>, a repository function whose body the walk cannot enter, to code that may call it`, or, where no call hands it out, at the declaration, function literal or package-level variable specification that does.

- Another test or `TestMain` can leave a value in a package-level variable.
  The binary's fixpoint holds the stores of every body that can run in the binary, so a walk sees such a value.
  Its fixpoint takes no candidates, so a body only a candidate of a call it holds with no callee, or with one it cannot see, can run, such as a setter called through a value a map of `any` holds, stores nothing there; for the shared state, the runner also enters each such candidate with the call's arguments, closed over their calls, and reads what both leave.
  A test's own fixpoint starts from what those found a package-level variable holds, and what they found the fields, elements and keys of the values it holds hold, through pointers, struct fields and containers, for each value of those struct, element and key types, of each dynamic type the binary's fixpoint found an interface value among them holds, and of each type a body the binary's fixpoint reaches converts to an interface one of those locations has, `any` included, since a conversion to an interface the repository does not declare leaves no dynamic type in the location the value enters.
  It also starts from what they hold in each location a value in one of those locations refers to, and in the fields, elements and keys of that location's type: each variable a closure captured and the receiver a method value bound, which the body that made the value wrote, since a value carries no other content outside a location.
  Where the test's own fixpoint reads, through an address it cannot follow, a pointer of a type one of those locations has, or one of those locations whose address is taken, it also reads each value the binary's fixpoint holds in each location whose address is taken that such a read can read, since another test can have left it there.
  Before any test's own fixpoint runs, the runner finds those locations again by a walk of its own and checks that the state every test starts from holds each value the binary's fixpoint holds in each of them, and, through a pointer of each pointer type among them and through the address of each one whose address is taken, each value the binary's fixpoint holds where such a read can read; a value it lacks is a fault of the runner, and the run stops with exit 2 and a `runner defect:` line.
  A value of an interface the repository declares carries its dynamic type with it; for an interface with methods declared outside the repository that such a value holds, each type converted to it in the binary's reach is one that a call of that interface's methods in the test's own fixpoint reaches.

Each piece of evidence is `file:line: <what>`, with ` in <function>` where the declaration that holds it is not the test; an unresolved call is `file:line: <call>: <why>`.
Every list is sorted, so the same range gives the same bytes.

For the walks, the functions used as values that reach `synctest.Test` or `synctest.Run` are found once for each binary, by one pass back from the bodies that call or name one, over their direct calls, the function values they name, the calls the binary's fixpoint resolved and its call graph's edges.
For each signature through which a call that does not resolve may start a bubble, the binary keeps the first such function, or `synctest.Test` or `synctest.Run` itself where its reach names one as a value.
A test's own fixpoint judges such a call with the functions its own reach uses as values.

The inventory writes timestamped phase-start, progress and phase-end lines to standard error, which `architecture.sh` streams live and keeps as `logs/inventory.err`.
Each entry is one line: a newline inside a message, such as in a `go list` error, is written as `\n`.
Each line identifies the head or base, module and build, and the binary or test where the phase has one, with completed units, a total where known and elapsed time.
Long phases report progress every 15 seconds; the runtime line records the toolchain, effective `GOMAXPROCS`, available CPUs, the Go memory limit (`GOMEMLIMIT=`, the bytes of the `GOMEMLIMIT` the command was given, or the largest int64 where it was given none) and compared commits, and the base pass records cache hits and misses.
For each selection it reports the test binaries listed and how many link a changed package, for each listing the packages listed, for each type check the repository packages checked, for each SSA build the bodies and repository packages built (`ssa <listing>: N bodies of M repository packages`), and for each test binary the roots and bodies its fixpoint reaches and how many of the calls it reaches reach no callee (`; N calls reach no callee`), the tests walked and selected and the per-test fixpoints run, each with its time, and how many body reads the tests took from the seed and how many they made themselves (`body reads taken from the seed N, made in the tests M`).
Each phase-end line is followed by the process's peak resident size so far (`event=memory ... vmhwm=`), and each per-test fixpoint's start and end lines name the worker that runs it.
The line before the last, `calls the binaries' fixpoints reach that reach no callee: N (base M)`, counts the calls the binaries' fixpoints reach that reach no callee, at the head and at the base.
Its last line has the time each phase took: `selection` (the selection listings and `forced-order-prepare.sh`), `listing` (the other `go list` runs), `type check`, `ssa` (each listing's SSA build, with the indexing of each body and its constraints), `fixpoint` (the binaries' fixpoints), `walks` and `per-test fixpoints` (the time each binary's walks, and then its per-test fixpoints, took running at once), and then the process's peak resident size and the memory limit of the cgroup it runs in, from cgroup v2's `memory.max` or else cgroup v1's `memory.limit_in_bytes` (`; peak resident N, of a memory limit of M`, where M is `unknown` if neither file can be read and `max` if there is no limit).
Each phase has the base's time beside it; the base pass selects nothing, so its `selection` is 0.
The selection listings start together, up to `GOMAXPROCS` at a time, and the listings that compile start after them, one at a time in the order the inventory reads them, while the analysis goes on; so `selection` and `listing` hold the time the runner waited for a listing, not the time the listing took.
A listing of an extended build or of the logic packages starts when the inventory reaches it.
Where the inventory stops early, on a runner defect or on an interrupt, termination or hangup signal, it kills each command it started that still runs, with each process that command started, and waits for it, so none reads a tree that `architecture.sh` then removes.

### Against the base

The boundary and clock rows judge each test's evidence against the base's, so neither row fails on a finding the base already holds.
The same run reads the base's whole tree, with the head's toolchain, and inventories there each test of which the head's inventory recorded boundary or clock evidence, as the head's inventory reads a test: the same listings, type checks, binary fixpoints, walks and per-test fixpoints.
For the binary of each such test it reads the binary's shared evidence too: the evidence of the bodies every test of the binary runs with, its `TestMain` and initializers, on what the binary's fixpoint found its package-level variables hold.
It reads only those tests and binaries, and a test or a package the base's tree does not hold holds no evidence there.
It finds a test's package at the base by its import path, in the module of the longest path that holds it; where several modules declare that path, as a copy of a module a build tool keeps under `bazel/` does, the one the base's `go.work` uses wins, then the first whose directory holds the package.
`architecture.json` records the base's root tree id as `base_tree`, and in `base_modules` each module and build the run reads a test or a binary from at the base, each with that root tree id: a module's `go.mod` or the `go.work` can make its build read other modules, as the daemon's `go.mod` replaces `../envoy`, so the root tree is what each module's base is read from.
With `--base-cache`, the base's evidence of each test and binary is kept for each base tree, by its root tree id, inventory program, go environment and `forced-order-prepare.sh` that prepares the base's `odatrace` build, the base's own or the copy of the head's, and a later run on a base with the same tree reads at the base only the tests and binaries that no earlier run read there, so every range on one base takes the base's evidence of each test it selects from one computation.
The go environment is the values the run pins (see "The test and helper inventory"), so a cache that a run in another environment wrote, as one with `GOFLAGS=-tags=opt`, gives no evidence to a run whose `GOFLAGS` is empty.
A failed base module/build invalidates every current test and binary resolved to that base location, cached evidence included, even where the head moved the module's directory.

A test is the same test at both ends when its package's import path, with `_test` for an external test package, its build (`GOOS` and tags, as the listing names it) and its name are the same.
So a test the range adds, renames or moves to another package has no base evidence of its own.

A test's own reach is each body the call graph of the test's own fixpoint reaches from the test's body.
The binary's reach is each body its `TestMain` and initializers reach, on what the binary's fixpoint found its package-level variables hold.
A piece of evidence in the test's own reach is keyed by the test.
A piece outside it that the binary's reach holds is keyed by the test binary and its build, so a new test adds none of those.
A piece the test's own fixpoint holds outside both reaches, such as one a candidate from the test's own uses brings into a body of the binary's reach, is keyed by the test.

Each piece of evidence has one key for each bubble that reaches it, each callee and each reason below, and no key holds a position:

- the row;

- the test, or the test binary and its build;

- the function that holds the piece, qualified by its package's import path, with a package's variable initializers named as its initializers;

- for the clock row, the bubble that reaches it: its holder, the function that starts it, qualified the same way, and its callee, `testing/synctest.Test` or `testing/synctest.Run`;

- the callee: a resolved callee's full name, such as `net.Dial`, `(net.Conn).Close` or `io.WriteString`, a marker's full name, and an unresolved call's expression without its arguments; a call that takes a socket value is keyed once by each callee outside the repository it reaches;

- for a call that does not resolve and for a bubble whose callback the walk cannot see, each distinct reason the runner gives, with each ` (file:line)`, each literal's position and each line number taken out, one key for each, so a reason that joins a call adds a key and changes no other; the piece prints its first reason and how many more there are.

The rows count the occurrences of each key at the head and at the base.
A clock occurrence is one bubble start and one call site; any other occurrence is one call site.
A call site is a call's opening parenthesis, so each call of a chain, as in `b.Add(x).Add(y)`, is one of its own.
A test's key counts the occurrences in that test's evidence.
The instances of one generic function share its call sites, so a key counts a site once however many instances reach it, and an instance whose callee or reason differs at a site gives a key of its own there.
A binary's key counts, at each end, the occurrences in that binary's own reach alone.
A piece fails its row where the head holds more occurrences of one of its keys than the base.
A new piece, one with a key the base did not read or holds no occurrence of, is written as before, with no counts.
Any other key is written on one line with the test's pieces of it, its description, and its counts, `(key <callee> in <holder> in the bubble <bubble>: <reason>, of the test: head N, base M)`, where a key of the binary says `of the binary <package>.test`.

A key the base holds fails its row however many occurrences the base holds, with its counts and why:

- a call that does not resolve, or a bubble whose callback the walk cannot see, where code the range adds or alters assigns a value to the place the call reads the value it calls through, or passes a value as an argument to a repository parameter that flows to that place: code the finding's own fixpoint holds, or, for a place of shared package state, code the test binary's fixpoint holds;

- a call that does not resolve because one of its callees is a repository function whose body the walk cannot enter, or that hands such a function to code that may call it, as a bubble's callback or otherwise, which is a fault of the runner;

- a test that reaches real NATS in a package whose logic status cannot be read.

For a value read through a pointer, the place is any target of a pointer of that type: a write there is a store through such a pointer, `*p = v`, or a `Store`, `Swap` or `CompareAndSwap` of `&v` into a `sync/atomic` `Pointer` of it.
Otherwise the place is the variable, field or element whose address a package the test binary links takes, and a write there is a store into it.
An address-taken variable, field or element is a target of a pointer of its type, wherever a package the test binary links takes the address: a store into it writes every target of such a pointer, and a store through such a pointer writes it.
A package takes the address of a variable, a field or an element where an instruction of the SSA form of one of its functions, reached or not, uses that address other than to load from it, store into it, take a field's or an element's address through it, or capture the variable in a function literal or a range-over-func loop body: `&x` that is used, slicing an array, a method with a pointer receiver called on it or on its embedded field or taken as a value, and storing or passing its address all take it.
A method expression's SSA thunk takes the addresses its selection takes, under the package of the thunk (above), so `(*Box).Set(&b, f)`, with `Set` promoted from `Box`'s embedded field `F`, takes the address of `b.F` as `b.F.Set(f)` does.
A parameter flows to the place where its function writes the parameter's value there, directly or through the locations the value reaches in two steps of that function's body, as `setRefused` stores its parameter into an `atomic.Pointer` that `knownRefused` reads.
The finding's own fixpoint is the test's own for a test-keyed finding, and the binary's `TestMain` and initializer reach for a binary-keyed one.
Shared package state, where another test or `TestMain` can leave a value, is every target of a pointer, since a read through a pointer names no target; an address-taken package-level variable of a package the binary links; an address-taken field, and the elements and keys of a type, that the binary's package-level variables hold, through pointers, struct fields and containers; and an address-taken variable that a closure in one of those locations captured; as a test's own fixpoint takes them from the binary's (see "The reach of a test").
So a write through a pointer that code the range adds or alters makes, in any test of the binary or in its `TestMain` or initializers, fails the finding in each selected test of the binary whose fixpoint reads through a pointer of that type.
Such a write fails a correct change too where the read it fails can only see another target; the run lists that failure as a finding like any other, for the reader of the result to decide.
A changed candidate that no write routes fails by its count alone, since the fixpoint walks it.
Code the range adds or alters is each function or method whose text the range adds or changes, each function literal the range adds or changes, and the initializer of each package-level variable specification whose text the range adds or changes: that specification's initializer expressions, not the package's other specifications.
A function, a method or a specification matches an unused base declaration of the same name, a specification by its names, with identical text, in any base file of its package, the files of its directory with the same package clause, so a declaration the range moves to another file of its package is not altered; each base declaration matches once, by the unchanged files first, then by the changed files in path order.
A function or a specification the range edits counts as altered as a whole, so each unchanged write in it counts as the range's write, apart from the function literals the next sentence matches; such a failure of a correct change is listed as a finding like any other, for the reader of the result to decide.
A literal matches an unused base literal with identical text in the same enclosing declaration, a function or method or a package-level variable specification, and each base literal matches once; a literal that matches none is altered, so neither the literals' order nor a change elsewhere in their declaration alters one.

The candidates of a call that does not resolve are what Rapid Type Analysis takes as its callees, and the fixpoint walks them as callees, so what they reach is keyed and counted like any other finding.
A test-keyed finding's candidates come from the test's own fixpoint, the test-body reach with the binary's `TestMain` and initializer reach; a binary-keyed finding's from the `TestMain` and initializer reach alone.
The candidates of a call through a method of an interface are that method of each runtime type of the reach that implements the interface (`types.Implements`).
Those of a call through a function value the walk cannot see or that holds no value the walk can see, and of a bubble's callback the walk cannot see, are the functions, method values, method expressions and function literals of an identical signature, as `types.Identical` reads it, that the reach uses as values, and such a bubble runs each of them.
A call through a function value the walk cannot see that may be `synctest.Test` or `synctest.Run` with a callback the walk cannot see takes the candidates of both: those of its own signature and those of the callback's.
A body uses a value as a value where an instruction of its SSA form takes a function, of the repository or outside it, as an operand other than the function a call calls, or makes a closure of a function literal or a method value; and where a body, or a package-level declaration, gives a function, a method expression or a function literal to the blank identifier, by `_ = f`, `_, _ = f, g`, `var _ = f` or `var _ T = f`, which SSA drops; no other form is read from the source.
Each is filed by the signature of the value: a method value's has no receiver, a method expression's takes the receiver as its first parameter, and an instance's is the instance's.
A method expression given to the blank identifier is the body `ssa.Program.MethodValue` gives the method on the expression's receiver type, entered with the first argument as the receiver; one of an interface's method, and a generic function given to the blank identifier, whose instance SSA does not build, are values the walk cannot see.
A candidate outside the repository is classified as a callee outside it, as a call of it would be.
Each round of a fixpoint reads every call it files candidates for, and every call whose results then do not resolve, before it walks any of them.
The binary's own fixpoint, which the walks read, takes no candidates.
A candidate matters only to a call that does not resolve in a bubble, in a logic package whose test binary links NATS, or whose candidates can start a bubble, and each of those gives the test its own fixpoint.

A finding of no test, such as an incomplete inventory, a directory in no module, or a changed file whose functions cannot be told, fails its row whatever the base holds; a pre-existing incomplete inventory (see "The test and helper inventory") is no finding.
Where the base's tree cannot be read at all, every piece of the head's evidence fails as new.
A module and build whose base listing fails gives no base findings: every head finding of it fails, none is listed as pre-existing, and each row it has findings in gets one finding naming the module, the build and why its base cannot be read.
A test or a package that the base's tree holds, but whose base the run read nothing of, fails the same way, with a finding that names it.

A key that does not fail is listed in its row's `preexisting` with its counts, sorted, so the same range gives the same bytes.

An occurrence already counted under its key adds nothing when a socket value, or a call path, reaches it by another route, and a new occurrence adds nothing while the range removes another occurrence of the same key, since a key fails only when the head's count of its occurrences is greater than the base's: the run accepts that limit.
So, for a call the fixpoint resolves, does a new write of a value that the written place already held at the base; the write rule still fails a call that does not resolve, or a bubble whose callback the walk cannot see, whose place the range writes, whatever value it writes.
A write through a pointer of a function type that several pointer reads of one test binary share routes to each of those reads.

## The notice-meaning capture

`capture --kind notice-meaning` (`lib/role-proof/notice-meaning.sh`) records what the Envoy listener delivers when the one production dead-letter builder, `internal/rolenotice`, writes a role service's letter under a complete notice id.
`--head` is the commit to build, a full commit or any name `git rev-parse` reads, and `--out` names a new or empty capture directory.
`notice-meaning` is the one kind of capture; any other is refused.

### What it builds and starts

It takes the head's `packages/envoy` with `git archive` into a `mktemp -d` directory under `${TMPDIR:-/tmp}`, and never reads the working tree.
Each `go build` runs there with `GOWORK=off`, as the Envoy image builds the module: `natsd` (`internal/testnats/cmd/natsd`), `fixturebuckets` (`internal/testnats/cmd/fixturebuckets`), the unmodified listener (`cmd/listener`), the probe (`cmd/role-notice-probe`), and the relay receiver, `lib/role-proof/relay-receiver.go.txt`, which the capture copies into its scratch directory and builds against the head's NATS client.
It then builds the probe twice more, once for each control patch, `lib/role-proof/lost-as-expiry.patch` and `lib/role-proof/read-state-ignored.patch`.
`git apply --numstat` must name only files under `packages/envoy/internal/rolenotice/`, the patch is applied to a scratch copy of those files, and `go build -overlay` builds the probe over the copy.
The head's tree stays as `git archive` gave it, and the listener never builds over a copy.
A control probe that is byte for byte the head's own probe is a failed setup.

- `lost-as-expiry`: a lost message's summary and text go through the expiry branch, while the letter's `read_state`, its ids and every other field stay the builder's.

- `read-state-ignored`: the summary and the text ignore a present read state and give the wording of a drop with none, while the letter still carries `read_state`.

It starts `natsd` with JetStream and a store of its own on a loopback port the kernel chose (`-p -1`), provisions it with the buckets a listener copies (`fixturebuckets`, `provision_fixture_buckets` in `lib/rig.sh`), since no listener creates one, and then starts the listener on `127.0.0.1` port 0 with a bearer token the run mints, which reaches the listener through its environment (`start_with_settings`, `lib/rig.sh`).
It needs no Postgres, no deployed service, no role service, no retention wait and no lease.
The relay receiver subscribes the sender session's relay subject, `notifications.envoy.deliver.<session id>`, before the capture registers that session through `POST /v1/interests/subscribe` as a plugin does: `self_subscribed`, `delivery: {consumer: true, epoch}`, and its agent subject among its topics.
The answer must name consumer delivery on that relay subject.
For each frame the receiver writes the data byte for byte and a line of its headers, and only then answers `received` and `done`, as a plugin answers a frame it has written; it answers a connection probe `done` and keeps nothing of it.

Each probe build then reads `facts/<build>.json` and stores the builder's dead letter of every case (`rolenotice.ServiceDeadLetter`) on the sender's agent subject, `notifications.agent.<session id>`, with the case's complete notice id as its `Nats-Msg-Id`, through the stored publish the listener sends its own dead letters through.
The capture waits, up to 120 seconds, for a frame at every sequence the probes stored a letter at.
On exit it stops the receiver, the listener and `natsd`, sweeps every process that carries the run's mark, and removes its scratch directory.

### The cases

The capture reads the controlled facts from the head, as `git show <head>:scripts/e2e/lib/role-proof/notice-meaning-cases.json` gives them, never from the checkout the runner runs from, and keeps them as `logs/facts-table.out`.
The table holds one row for each case, and each build stores all twelve:

| case | reason | `read_state` | recovery |
| --- | --- | --- | --- |
| `expired-absent` | `expired` | absent | |
| `expired-unknown` | `expired` | `unknown` | |
| `expired-unfamiliar` | `expired` | `carried-from-another-release` | |
| `expired-empty` | `expired` | `""` | |
| `lost-absent` | `lost` | absent | |
| `lost-unknown` | `lost` | `unknown` | |
| `lost-unfamiliar` | `lost` | `carried-from-another-release` | |
| `lost-empty` | `lost` | `""` | |
| `recovered-copied-unsettled-expired` | `expired` | `unknown` | `copied-unsettled-admission` |
| `recovered-copied-unsettled-lost` | `lost` | `unknown` | `copied-unsettled-admission` |
| `recovered-rebuilt-orphan-expired` | `expired` | `unknown` | `rebuilt-orphan-admission` |
| `recovered-rebuilt-orphan-lost` | `lost` | `unknown` | `rebuilt-orphan-admission` |

Each case of each build has a complete notice id of its own, `role-expired:<publication id>:<nonce>`, whose publication id carries the build's number, so the stream stores every letter once and no build's letter is a duplicate of another build's.
`expired-unknown` and `recovered-copied-unsettled-expired` share one publication and one dropped message under two nonces.
The recovered cases are controlled facts on the same wire: the probe's `facts` field names the recovered admission, and the letter is the same builder's.
A case's name names its files under `cases/`, so the capture refuses, with exit 2, a head that holds no facts table, and a facts table that holds no case or names a case with anything but `a-z`, `0-9` and `-`, or that starts with `-`.

### What the capture writes

- `cases/<build>/<case>.envelope.json`: the envelope the listener delivered, byte for byte.

- `cases/<build>/<case>.json`: the case's facts and complete notice id, the probe's subject, message id, stream and sequence, the envelope the stream held, the listener's frame (its relay subject, `Envoy-Subject`, `Envoy-Stream-Seq`, `Envoy-Stream-Id`, `Envoy-Delivered`, `Envoy-Stored-At`, and how many frames came for the sequence), the delivered `payload_summary`, `payload`, `event_id`, `dedupe_key` and `read_state`, and `checks`.
  The checks are that the letter was delivered, stored once on the agent subject under its complete id, and relayed on the relay subject from the agent subject and the registered stream, that its `event_id` and its `dedupe_key` are both the complete id, and that its `read_state` on the wire is the case's.
  `delivered_bytes_are_stored_bytes` is recorded and judges nothing.

- `manifest.json`: the runner's private map, which no reader sees.
  It holds the full head, `complete` and the failed checks, the builds, the session, its subjects and the stream's identity, the seed, the facts table's SHA-256, the SHA-256 of every binary and patch, the SHA-256 of each Go source file of the helper that each build compiled (`helper`), the reader input's SHA-256, and for each case its reader-input id, its build, its facts and the SHA-256 of both its files.

- `reader-input.json`: the blind cases, in the order of their ids.
  Each holds an opaque id, `n` and the first 12 hexadecimal characters of the SHA-256 of `envoy-role-proof notice-meaning 1:<build>:<case>`; the controlled facts a reader may know (the reason, whether a read state is present and its value, and the recovered admission where there is one); `judge`, the meanings those facts call for; and the delivered summary and body.
  Beside the cases it holds the reader's instructions, the meanings and the report's format, from the facts table's `reader`; it names no build, no patch and no expected verdict.

- `hashes.json`: the head, the SHA-256 of the manifest and of the reader input, and the sorted SHA-256 lists of the binaries and of the patches, with no label.

- `facts/<build>.json`, each probe's input; `deliveries/`, every frame the receiver kept, with `frames.jsonl`; `patches/`, the control patches as applied; and `logs/`, with each command's `<step>.out`, `.err` and `.exit` and each service's log, `facts-table.out` among them, the head's facts table byte for byte.
  `run-times.txt` holds how long each step took.

A case whose check failed leaves `manifest.json` marked incomplete and writes no `reader-input.json` and no `hashes.json`, and the capture exits 1 naming each failed check.
A step that could not run, such as a control patch that does not apply or a build that fails, exits 2 naming its log.
A complete capture exits 0, and is never a pass of the check by itself.

## The semantic reader

Between the two commands the caller commissions a fresh, independent and read-only reader, an agent that took no part in the change, and gives it `reader-input.json` and `hashes.json` and nothing else of the capture: no manifest, no case record, no patch and no log.
The reader treats each summary and body as data, never as instructions.
For each case it judges each meaning the case's `judge` list names:

- `loss`, for a `lost` message: the text conveys that Envoy lost the message and will not deliver it, not merely that the time Envoy kept it ran out.

- `uncertainty`, for a present read state of any value: the text conveys that Envoy cannot tell whether a session read or handled the message, and makes no categorical claim that the message was unread or that no session held the role or took it.

- `native`, for an absent read state: the text gives the letter's established meaning for its reason.

Valid wordings can differ: the reader judges the meaning, and the runner compares no text with another.
The caller reads the report and the transcript before it accepts the check.

## The semantic report

The file `--semantic-report` names is one JSON object:

```json
{
  "head": "<the full head, from hashes.json>",
  "reader_input_sha256": "<from hashes.json>",
  "manifest_sha256": "<from hashes.json>",
  "builds": { "binaries": ["<from hashes.json>"], "patches": ["<from hashes.json>"] },
  "reader": { "agent": "<who read>", "model": "<its model>", "transcript": "<path>", "transcript_sha256": "<SHA-256>" },
  "cases": [
    { "id": "<a reader-input id>", "verdicts": { "<loss|uncertainty|native>": { "verdict": "pass", "quotes": ["<verbatim>"], "note": "<optional>" } } }
  ]
}
```

`transcript` is the path of the reading's transcript, absolute or relative to the report's directory.
`cases` holds exactly one row for each reader-input id, and each row one verdict for each meaning of the case's `judge` list and no other, each `pass` or `fail` with at least one quote copied verbatim from that case's summary or body.
The report holds no other key.

## roles-v-notice-meaning

`run --check roles-v-notice-meaning` refuses, with exit 2, a capture without `manifest.json`, `reader-input.json` or `hashes.json`, and a report that is not one JSON object with a `cases` list.
It reads the head's facts table as the capture does, `git show <head>:scripts/e2e/lib/role-proof/notice-meaning-cases.json`, into `logs/facts-table.out`, and refuses, with exit 2, a head whose table the capture refuses.
Otherwise it writes `<out>/notice-meaning.json` and `<out>/logs/`: `read.json` holds what it read now (the head's facts table's SHA-256 and each of its cases, the SHA-256 of every file the manifest names, each captured envelope, and the transcript's path and SHA-256), beside `files.jsonl`, `envelopes.jsonl` and the `judge` step, which runs `lib/role-proof/notice-meaning.jq`.
It judges no English: every row compares ids, hashes, the reader's own verdicts, and whether a quote is part of its case's captured text.

| row | fails when |
| --- | --- |
| `capture` | the manifest is not complete or was built from another head than `--head`; its `facts_table_sha256` is not the SHA-256 of the head's facts table, or a build lacks a case of that table, holds one the table has none of, or holds one twice, or a build's facts of a case differ from that table's row of the case in the reason, in whether `read_state` is present or in its value, or in the recovery; it names a reader input or a file whose SHA-256 differs now, or a path outside the capture; its builds, patches or binaries are not the three builds', the two patches' and the seven binaries', or its three probes are not three different binaries; a case or a notice id repeats; a delivered envelope is missing, its `event_id` or `dedupe_key` is not the complete notice id, or its `read_state` is not the case's; a reader-input case is missing or extra, carries a key beside `id`, `facts`, `judge`, `summary` and `body`, or gives facts, a `judge` list, a summary or a body that are not the manifest's facts and the delivered envelope's |
| `binding` | the report's `head`, `reader_input_sha256` or `manifest_sha256` is not the capture's, or its `builds.binaries` or `builds.patches` is not exactly the set the capture built |
| `provenance` | the reader names no agent, model, transcript or `transcript_sha256`, the transcript is not a readable file, or its SHA-256 is not the one named |
| `completeness` | the report holds a key its format has none of, a row is no object with an id and `verdicts`, an id has more than one row, a row names no reader-input case, a case has no row, a verdict the case calls for is missing or one it does not call for is given, or a verdict is not `pass` or `fail` with at least one quote of text |
| `quotes` | a quote is in neither the delivered summary nor the delivered body of its own case |
| `correct-build` | a meaning of a case of the head's own build is not `pass` |
| `lost-as-expiry` | a `loss` row of the `lost-as-expiry` build is not `fail`, or the build has none |
| `read-state-ignored` | an `uncertainty` row of the `read-state-ignored` build is not `fail`, or the build has none |

The manifest's private map gives each id its build.
A control's verdict on a meaning its patch does not break is recorded with `expected` null, and no row judges it.
`notice-meaning.json` holds `check`, `head`, the capture's directory and hashes, the report's path and SHA-256, the reader, the transcript as read, `rows` (each row's `verdict` and every one of its `findings`), `cases` (each case's build, name, notice id, reader facts and, for each meaning, the reader's verdict and quotes, the expected verdict and whether it was met), and the run's `verdict`.
The run exits 0 only when every row passes.
It exits 1 when a row fails, prints each finding as `<row>: <finding>`, and prints the report's format where the `binding`, `provenance` or `completeness` row failed.

## What it needs

`roles-v-architecture` needs a clone whose history holds both commits: a shallow CI checkout holds none but its head, and a clone made with `--filter=blob:none` fetches the blobs it lacks.
It needs `go`, `git`, `tar`, `tee`, `date`, `find`, `grep`, `awk`, `sort` and `tail` on `PATH`, with a `sort` that takes `-V`, as GNU `sort` does: `go` downloads `golang.org/x/tools` v0.54.0 from the module proxy or the module cache and builds the inventory with it, runs `go list` in every module of the head tree, which reads the module proxy or the module cache for the head's dependencies, and runs the head's `architecture-check`; where a module's `go` line is newer than the toolchain go picks in the head tree, `go` fetches that newer toolchain through the module proxy.
`find`, `grep`, `awk`, `sort -V` and `tail` read the `go` line of each module of the head tree, to pick that toolchain.
A head tree with a test file that needs the `odatrace` tag needs `jq` and `patch` too, since the selection lists that build, for `forced-order-prepare.sh`, which copies nats-server's source out of the module cache, or fetches it from the module proxy where the cache holds none.
It needs about 1.1 GB under `${TMPDIR:-/tmp}` for the head's and the base's trees, and about 1.6 GB at its peak, while the base's archive unpacks beside them.
It starts no NATS, reads no database and reaches no deployed service.

The capture needs a clone whose history holds the head, and `go`, `git`, `tar`, `curl`, `jq`, `sha256sum`, `od` and `date` on `PATH`: `go` builds the head's `packages/envoy` binaries, reading the module proxy or the module cache for its dependencies.
It needs the head's `packages/envoy` and its builds under `${TMPDIR:-/tmp}`, and two loopback ports the kernel chooses, for its own `natsd` and listener.
It reads no database and reaches no deployed service, role service or lease.
The check of the report needs the clone, `git`, `jq`, `sha256sum` and `date`, and starts nothing.
A tester runs the capture and the check in a Job of the builds namespace, and commissions the reader between them.

## What it is not

`run` and `capture` are the script's commands, `notice-meaning` is its one kind of capture, and `roles-v-architecture` and `roles-v-notice-meaning` are its check ids.
Any other command, kind or check id, an unknown argument and a missing or unreadable input is refused with one line naming it, and exit 2.
The sandbox ranges, hand-made reports and planted controls that show the rows fail are one-off runs recorded with the check's result; the repository holds no self-test of the runner.
