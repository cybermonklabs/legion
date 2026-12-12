# envoy-role-proof.sh

The shared proof runner of the role-change checks: one entry, whose commands each run one check's proof, with each command's code under `lib/role-proof/`.
At this head it has one command:

```sh
bash scripts/e2e/envoy-role-proof.sh run --check roles-v-architecture --base "$BASE_SHA" --head "$HEAD_SHA" --out "$OUT_DIR"
```

It runs `RoleChangeArchitectureCoverage` over the committed range from `--base` to `--head`, and the existing `architecture-check` at the head.
`--base` is the merge base with main and `--head` the pull request's head, each a full commit or any name `git rev-parse` reads.
`--out` names a new or empty directory.
A tester runs the real range as `bash scripts/e2e/envoy-role-proof.sh run --check roles-v-architecture --base "$(git merge-base origin/main <PR head>)" --head <PR head> --out <dir>`, in a Job of the builds namespace.

## What it reads

The run resolves both commits with `git rev-parse --verify <ref>^{commit}` in the clone the script is in.
It reads only the committed range: `git diff -z --no-ext-diff --name-status -M -l0 <base> <head>`, whose NUL-delimited entries keep both ends of each rename, with rename detection under no limit.
It takes the head's whole tree, and the base's `.dispatch/architecture` and its versions of the changed Go and TypeScript files, with `git archive` into a `mktemp -d` directory under `${TMPDIR:-/tmp}`, which it removes on exit.
It never reads the working tree and checks nothing out.

The inventory is a Go program, `lib/role-proof/*.go`, that imports the standard library alone.
The run copies those files into a module of their own in its scratch directory and builds them there by name, since the `//go:build ignore` line each one carries keeps Gazelle and every package build off them.

## What it writes

`<out>/architecture.json` holds `check`, `scenario` (`RoleChangeArchitectureCoverage`), the full `base` and `head`, the inventories `paths`, `edges`, `tests`, `consumers` and `deliveries`, `checker` (the existing checker's exit status and the logs of its output), `rows` (each row's `verdict` and every one of its `findings`) and the run's `verdict`.
No inventory is truncated.
Every list is sorted, every path is relative to the repository or to `<out>`, and no time enters the file, so the same inputs give the same bytes.

`<out>/logs/` holds the standard output, standard error and exit status of each command, as `<step>.out`, `<step>.err` and `<step>.exit`: `git-diff`, `git-archive-head`, `tar-head`, `git-ls-tree-base`, `git-archive-base`, `tar-base`, `architecture-check`, `inventory-build` and `inventory`.
Each `go list` the inventory runs leaves its arguments, output, standard error and exit status there too: `go-list-<module>.args`, `.out`, `.err` and `.exit` for the edges, and `go-list-deps-<module>.*` for the logic packages.
`<out>/run-times.txt` holds how long each step took.

The run exits 0 when every row passes.
It exits 1 when a row fails, and prints each finding as `<row>: <finding>`.
It exits 2, with one line naming the input or the step and its log, when it refuses its input or a step it needs fails.

## The rows

### path

Every added, modified, type-changed, renamed (both ends) and deleted path has its owning component.
A path the head no longer holds (a deleted path and a rename's old end) is mapped by the base's notes, and a path the head holds by the head's.
The owner is the note whose `paths` holds the path, itself or a directory above it, by the longest entry.
A path no note holds, a path two notes hold by entries of the same length, and a front-matter line of a note the runner cannot read are findings.

### dependency

The inventory lists every edge of each changed file, and each end resolves to a repository path and a component:

- A Go import edge of a changed Go file the head holds: `go list -e -find` in the file's module of the head tree resolves each import path to its source directory, through the head's `go.work` where it uses that module.
  A Go file in no module, one `go run` builds alone, resolves its imports from the tree's root through that `go.work`.

- A TypeScript edge of a changed `.ts`, `.tsx`, `.mts` or `.cts` file: a relative specifier names the file it resolves to, a `.js` specifier its `.ts` source among them, and a workspace package (`@legion/...`, `@sjawhar/...`) the directory of the one `package.json` that carries its name, or the file its `exports` name for a subpath.
  A `?query` and a `#fragment` come off a specifier before it resolves, as Bun's cache-busting imports (`./envoy.ts?case`) carry one; a specifier that starts with `#` keeps it.

- A wire edge of a fixture under `packages/contracts/fixtures/`: its producer test is a `_test.go` file that declares the `-update` flag (`flag.Bool("update", ...)`) and names the fixture, or the directory that holds it, by a path literal, repository-relative or relative to the test's directory.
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
An edge between two components is declared when the source component's own `depends_on` names the target.
`architecture-check`'s rules (`internal/dispatch/architecture/notes`) make no child take its parent's `depends_on` and make containment no dependency, so an edge from a component to its parent needs the parent in its `depends_on` too.
A changed edge that is undeclared, that has an end no note owns, or whose end does not resolve (an import `go list` cannot find, a specifier that names no file, a fixture name that names nothing the head holds, a name of a fixture the range deleted) is a finding: missing source data fails the row, never skips it.

### schema

The run runs the head's own checker, `go run ./cmd/architecture-check ../../.dispatch/architecture` in the head tree's `packages/envoy`, and keeps its output and exit status.
A nonzero exit, such as for a front-matter key the notes do not have, is a finding, with each line the checker printed.
The runner applies none of the checker's rules itself: it reads only `parent`, `depends_on` and `paths`, and leaves every other key, and the prose under the front matter, to the checker.

### boundary

A logic package is a directory of Go files with at least one non-test Go file, whose non-test build reaches no NATS package (`github.com/nats-io/...`): its non-test files import none, and none of the repository's packages they import reaches one, transitively.
`go list -e -deps` in the directory's module, through the head's `go.work`, reads that build: the default build of the non-test files, with every package it imports.
A third-party package's own imports are not followed; the repository's are, so a package that reaches NATS through `internal/bus` is no logic package.
`package_boundary_imports` lists each import that reaches NATS, with the NATS package it reaches.
A directory whose build `go list` cannot read gives no answer, and a test there that reaches real NATS is a finding that says so.
A test of a logic package that reaches real NATS is a finding.
A test reaches real NATS when it, or a helper it reaches, refers to `testnats.Start*`, `testnats.URL`, `testnats.Connect`, `testnats.JetStream`, `bustest.HeldClient`, the NATS client's `Connect`, the NATS server's `NewServer` or `test.Run*`, or starts a `natsd` or `nats-server` process with `exec.Command`.

### clock

A test that runs under `testing/synctest` and reaches a socket is a finding: a socket deadline test uses `clocktest.Fake`.
A test runs under `testing/synctest` when it, or a helper it reaches, calls `synctest.Test` or `synctest.Run`, or a function of another package whose own body does, such as `testwait.Bubble`.
It reaches a socket through `net.Dial*` and `net.Listen*`, `httptest.NewServer`, `NewTLSServer` and `NewUnstartedServer`, `http.Get`, `Post`, `Head`, `PostForm` and `ListenAndServe`, `http.DefaultClient`'s requests, and the requests and dials of an `http.Client`, `net.Dialer`, `net.ListenConfig`, `http.Server` or `http.Transport` that the same function builds.
The inventory records each test's `clocktest.Fake` too: a reference to `clocktest.New`, `clocktest.Held` or `clocktest.Fake`.

### engine

Every JetStream consumer creation in the head's changed non-test Go files is inventoried with its durable-name expression and filter: the calls `CreateConsumer`, `CreateOrUpdateConsumer`, `UpdateConsumer`, `AddConsumer`, `CreatePushConsumer`, `CreateOrUpdatePushConsumer`, `OrderedConsumer` and `PullSubscribe`, the NATS client's `Durable` option, and each `ConsumerConfig` literal.
A durable whose name expression holds `role`, in an identifier, a selector or a string, is named per role, and is a finding.
A project durable of the daemon, `legion-go-<project>-<lane>`, the fourth `-kept` among them, holds none.
A changed non-test file outside `packages/envoy/cmd/listener` that imports a NATS package and calls `Consume`, `Messages`, `Fetch`, `FetchNoWait`, `FetchBytes` or `Next`, and that refers to `AgentSubject`, `LegacyAgentSubject` or a string holding `notifications.agent.`, is a second delivery engine, and a finding.
`deliveries` lists each changed file that does either, with what it does.

## The test and helper inventory

The affected tests are each top-level test (`TestXxx`, one parameter) of a changed `_test.go` file the head holds, and each test of a directory with a changed non-test Go file that reaches a function or method whose declaration that file added or whose text it changed against the base.
Each test records why it was selected.

From each test, the walk follows the functions and methods of its own directory, transitively, and lists them as its helpers:

- a function by its name in its package, and a function of the package under test through that package's import;

- a method through the type of its receiver, where the walk can read it from a receiver, a parameter, a variable a composite literal, `new` or a function or method of the directory builds, a field of such a type, or an embedded type's method;

- a method whose receiver it cannot read only where one method of the directory alone carries its name.

A call into another package of the repository counts by what that function's own body calls, one package deep.
The walk reads syntax, not types: a helper reached through an interface, a function value it cannot name, or a fixture path built from parts (`filepath.Join("..", "fixtures")`) is not seen.

## What it needs

A clone whose history holds both commits: a shallow CI checkout holds none but its head, and a clone made with `--filter=blob:none` fetches the blobs it lacks.
`go`, `git`, `tar` and `date` on `PATH`: `go` builds the inventory, runs `go list` in the head's modules, which reads the module proxy or the module cache for the head's dependencies, and runs the head's `architecture-check`.
About half a gigabyte under `${TMPDIR:-/tmp}` for the head's tree.
It starts no NATS, reads no database and reaches no deployed service.

## What it is not

At this head `roles-v-retention` and `roles-v-reserve` are unknown check ids, and `first-lease-gate`, `prepare` and `capture` are no commands of this script.
Each of them, any other command or check id, an unknown argument and a missing or unreadable input is refused with one line naming it, and exit 2.
The sandbox ranges and planted controls that show the rows fail are one-off runs recorded with the check's result; the repository holds no self-test of the runner.
