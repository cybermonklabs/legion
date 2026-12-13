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

- A TypeScript edge of a changed `.ts`, `.tsx`, `.mts` or `.cts` file: a relative specifier names the file it resolves to, a `.js` specifier its `.ts` source among them, and a workspace package (`@legion/...`, `@sjawhar/...`) the directory of the one `package.json` that carries its name, or the file its `exports` name, or the package's own file, for a subpath.
  A dynamic `import(...)` and a `require(...)` give their specifier quoted or as a template literal.
  A `?query` and a `#fragment` come off a specifier before it resolves, as Bun's cache-busting imports (`./envoy.ts?case`, `` `./envoy.ts?${query}` ``) carry one; a specifier that starts with `#` keeps it.
  A template literal whose module part holds a `${...}` names no file the runner can read.

- A wire edge of a fixture under `packages/contracts/fixtures/`: its producer test is a `_test.go` file that declares the `-update` flag (`flag.Bool("update", ...)`) or contains an `if *update` guard using the package's shared `update` flag.
  The guard is read as Go syntax, excluding comments, strings and locally shadowed names; sharing a package with the flag's declaration alone makes no reader a producer.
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
An edge between two components is declared when the source component's own `depends_on` names the target.
`architecture-check`'s rules (`internal/dispatch/architecture/notes`) make no child take its parent's `depends_on` and make containment no dependency, so an edge from a component to its parent needs the parent in its `depends_on` too.
A changed edge that is undeclared, that has an end no note owns, or whose end does not resolve (an import `go list` cannot find, a specifier or a package subpath that names no file, a template literal whose module part is not static text, a fixture name that names nothing the head holds, a name of a fixture the range deleted) is a finding: missing source data fails the row, never skips it.

### schema

The run runs the head's own checker, `go run ./cmd/architecture-check ../../.dispatch/architecture` in the head tree's `packages/envoy`, and keeps its output and exit status.
A nonzero exit, such as for a front-matter key the notes do not have, is a finding, with each line the checker printed.
The runner applies none of the checker's rules itself: it reads only `depends_on` and `paths`, and leaves `parent`, every other key, and the prose under the front matter, to the checker.

### boundary

A logic package is a directory of Go files with at least one non-test Go file, whose non-test build reaches no NATS package (`github.com/nats-io/...`): its non-test files import none, and none of the repository's packages they import reaches one, transitively.
`go list -e -deps` in the directory's module, through the head's `go.work`, reads that build: the default build of the non-test files, with every package it imports.
A third-party package's own imports are not followed; the repository's are, so a package that reaches NATS through `internal/bus` is no logic package.
`package_boundary_imports` lists each import that reaches NATS, with the NATS package it reaches.
A directory whose build `go list` cannot read gives no answer, and a test there that reaches real NATS is a finding that says so.
A test of a logic package that reaches real NATS is a finding.
A test reaches real NATS when it, or a helper it reaches, refers to `testnats.Start*`, `testnats.URL`, `testnats.Connect`, `testnats.JetStream`, `bustest.HeldClient`, the NATS client's `Connect`, the NATS server's `NewServer` or `test.Run*`, or starts a `natsd` or `nats-server` process with `exec.Command`.

### clock

A socket reached from a `testing/synctest` bubble's callback is a finding: a socket deadline test uses `clocktest.Fake`.
The walk starts at the callback of `synctest.Test` or `synctest.Run` and follows its helpers, rather than combining a test's socket setup outside the bubble with its use of synctest.
It also follows function parameters forwarded into a bubble by a helper, including `testwait.Bubble`; a wrapper's separate setup callback stays outside the bubble.
It reaches a socket through `net.Dial*` and `net.Listen*`, `httptest.NewServer`, `NewTLSServer` and `NewUnstartedServer`, `http.Get`, `Post`, `Head`, `PostForm` and `ListenAndServe`, `http.DefaultClient`'s requests, and the requests and dials of an `http.Client`, `net.Dialer`, `net.ListenConfig`, `http.Server` or `http.Transport` that the same function builds.
The inventory records each test's `clocktest.Fake` too: a reference to `clocktest.New`, `clocktest.Held` or `clocktest.Fake`.
Each test keeps its whole-test `socket` and `synctest` evidence, and `synctest_socket` names the socket evidence reached from bubble callbacks that the clock row judges.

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

`lib/role-proof/notice-meaning-cases.json` holds the controlled facts, one row for each case, and each build stores all twelve:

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

- `facts/<build>.json`, each probe's input; `deliveries/`, every frame the receiver kept, with `frames.jsonl`; `patches/`, the control patches as applied; and `logs/`, with each command's `<step>.out`, `.err` and `.exit` and each service's log.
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
Otherwise it writes `<out>/notice-meaning.json` and `<out>/logs/`: `read.json` holds what it read now (the SHA-256 of every file the manifest names, each captured envelope, and the transcript's path and SHA-256), beside `files.jsonl`, `envelopes.jsonl` and the `judge` step, which runs `lib/role-proof/notice-meaning.jq`.
It judges no English: every row compares ids, hashes, the reader's own verdicts, and whether a quote is part of its case's captured text.

| row | fails when |
| --- | --- |
| `capture` | the manifest is not complete or was built from another head than `--head`; it names a reader input or a file whose SHA-256 differs now, or a path outside the capture; its builds, patches or binaries are not the three builds', the two patches' and the six binaries', or its three probes are not three different binaries; a case or a notice id repeats, or the builds hold different cases; a delivered envelope is missing, its `event_id` or `dedupe_key` is not the complete notice id, or its `read_state` is not the case's; a reader-input case is missing or extra, carries a key beside `id`, `facts`, `judge`, `summary` and `body`, or gives facts, a `judge` list, a summary or a body that are not the manifest's facts and the delivered envelope's |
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
It needs `go`, `git`, `tar` and `date` on `PATH`: `go` builds the inventory, runs `go list` in the head's modules, which reads the module proxy or the module cache for the head's dependencies, and runs the head's `architecture-check`.
It needs about half a gigabyte under `${TMPDIR:-/tmp}` for the head's tree.
It starts no NATS, reads no database and reaches no deployed service.

The capture needs a clone whose history holds the head, and `go`, `git`, `tar`, `curl`, `jq`, `sha256sum`, `od` and `date` on `PATH`: `go` builds the head's `packages/envoy` binaries, reading the module proxy or the module cache for its dependencies.
It needs the head's `packages/envoy` and its builds under `${TMPDIR:-/tmp}`, and two loopback ports the kernel chooses, for its own `natsd` and listener.
It reads no database and reaches no deployed service, role service or lease.
The check of the report needs the clone, `git`, `jq`, `sha256sum` and `date`, and starts nothing.
A tester runs the capture and the check in a Job of the builds namespace, and commissions the reader between them.

## What it is not

At this head `roles-v-retention` and `roles-v-reserve` are unknown check ids, `first-lease-gate` and `prepare` are no commands of this script, and `notice-meaning` is the one kind of capture.
Each of them, any other command, kind or check id, an unknown argument and a missing or unreadable input is refused with one line naming it, and exit 2.
The sandbox ranges, hand-made reports and planted controls that show the rows fail are one-off runs recorded with the check's result; the repository holds no self-test of the runner.
