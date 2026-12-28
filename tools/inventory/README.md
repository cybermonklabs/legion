# The inventory

The inventory gives the expected tests of each public Bazel test target, and compares a run's observations with that list.

It makes the expected list without the test selector, without a changed runner and without a job's target selection, so a check of what ran is judged against a list that the thing under test did not write.
The expected tests of a Go target are the names that `-test.list` gives for its unchanged test binary and the subtests that an unchanged, uncached run reports, mapped to the arguments, tags and shards of the public target.
A formal model's target gives its test binary no argument of its own, since the model manifest selects the tests: the inventory expects the ones that the target's `MODELS_GO_TEST_BINARY` names as `run`, and every test of the binary where it names none, so a run that differs from that is incomplete.
The expected tests of a Bun test file are those that an unchanged, uncached `bun test` reports, and each literal test name in the file.
The mapping from a public target to its test binary and its variant is `bazel/casecap`, which the inventory reuses rather than writing a second one.

A check that reads the inventory has one of three results: pass, fail or incomplete.
Only pass satisfies a check.

A plan of the whole repository holds 4,314 public test targets: 2,618 whose runner enumerates no case of its own, 1,497 Go and 199 Bun, with 5 excluded (`bazel query //...` 16 s, the executables 842 s, `plan` 224 s; run `20261227T000737Z-b6aa358635ce-f7cb`).

## What ends a test

A test of a target is ended only by a pass or a failure that the test itself reported.
`outcomes.py` alone decides it, for the run under test, for each reference and for the run the inventory is made from.
Everything else leaves the test not ended, and the verdict names it:

| what the run holds | why it ends nothing |
| --- | --- |
| nothing of the test | it did not run, or nothing says that it did |
| a skip | the test did not run |
| `<error>` in the report | the binary ended inside the test: a panic in another goroutine, a timeout, or `os.Exit`. Bazel reports the target as passed where the code is 0 and the binary is not given `-test.paniconexit0`, which the wrapper gives 1,500 of the 1,508 public Go targets |
| a failure with a panic after its `--- FAIL:` line | the test panicked, so what it had still to run never ran |
| a report Bazel wrote | the test wrote none, so nothing says which tests ran; the pass of a target of one case is the exception, since the rule graph names that case |

The last attempt of each shard stands, whatever the attempts before it reported.
Each run number of `--runs_per_test` must end every expected test on its own.
Where Bazel splits one test over shards, each shard reports that test, and each must end it.

**A skip is no finding in one case only:** the line of `EXPECTED_SKIPS` that declares it names, in its reason, the label of another target, and that target ended the same test in the same run.
The verdict then lists the skip with that target under `skips`.
A declaration that names no target says where the test would run and does not make the run complete.
A target whose result a cache served is no answer for a skip.

**A run is evidence for the names it computes only where it finished computing them.**
The run the inventory is made from and each reference are held to it, so each of their test actions must have passed, and the target is UNKNOWN, by name and reason, where one did not.
A Go test names its subtests as it runs, and one that failed or was stopped can have named only some.
A Bun file names its cases while it loads. Bun 1.4.4 writes nothing of a file that throws at its top or cannot import, and the cases a file named before a `describe` threw, and exits 1, which another test's failure explains as well.
So a Bun file whose scan says that it computes a name, or names no case at all, and of which the report holds nothing, is UNKNOWN too, whatever else the run says.
A scan of the sources cannot stand in for the run here: a test can name its subtests in a helper of another package.
Two references that failed at one place name the same short list, so neither proves it.
A Bun file that the report holds and the plan does not is UNKNOWN as well.
The run under test is held to the list instead, and a failed test of it ran.

`losses.py` makes every single loss of a complete run, one at a time, in each of the three runs of a comparison. `losses_under_test.py`, `losses_reference_test.py` and `losses_evidence_test.py` each take one of the runs, and fail if one loss passes or is not named.
A failed test is such a loss of the run of the inventory and of a reference, and none of the run under test.

## The commands

`cli.py` has four commands.
Each exits 0 for pass, 1 for fail and 2 for incomplete or UNKNOWN, and names on stdout every item a non-pass result is about.

### `plan`

The rule graph gives one plan entry for each public test target: its runner, its inner Go test binary and the variant of that binary, or the Bun files it runs.

```
python3 tools/inventory/cli.py plan --rules out/rules.jsonl --out out/plan.json --target //packages/envoy/internal/dispatch/api:api_test
```

It needs the rule graph, which it loads from the file `--rules` names, or asks Bazel for once and saves there (`bazel query //... --output=streamed_jsonproto`), with the commit of the tree at `--root` in `<file>.commit`.
The plan records that commit, and refuses a saved graph of another commit, or of none: a target added since is in no rule of it, and the plan would name nothing left out.
A tree that holds a change is no commit, also where the change is a file git does not track and does not ignore, since the `glob` of a BUILD file takes it. Its plan is UNKNOWN, and the graph it saves stays without a commit.
`build` refuses a plan of another commit than its `--commit`, and `observe` one of another commit than the run.

`--executables` names the answer of the configured graph that `collect.sh` gathers: one `<label><tab><path of the file Bazel runs, in the runfiles tree>` a line.
A rule declares its executable in its implementation, so no `bazel query` holds it, and it is the name of the one case of a report Bazel writes itself.
A plan that is given no such answer, or one that names no file for a target, says so for each target whose runner enumerates no case of its own, and those targets are UNKNOWN: the alternative is to take the name from the run the inventory judges.

A Bun target's files are the tracked test files that its command picks and its rule gives the test, as Bun finds no file outside the runfiles: two targets can split a directory by their `srcs` under one command. A file whose name is no test file's runs only where the command names it in full.
A tree whose files git does not list is UNKNOWN, and so is a Bun target whose command runs none of them.

Without `--target` the plan holds every public test target.
Each `--target` narrows it to the named targets, and the plan records in `restricted` every public test target that the selection left out: a plan of one target and a plan of the whole repository are otherwise the same document, and an inventory made from either would hold a run to whatever its caller asked for.

### `build`

The plan, the static census of the sources and the evidence of one uncached run give the inventory: the expected tests of each target, each with the evidence that names it.

```
python3 tools/inventory/cli.py build --plan out/plan.json --census out/census.jsonl --cases out/cases.jsonl --bun-rows out/bun-rows.json --lists out/lists --shard-lists out/shard-lists --run-lists out/run-lists --labels out/labels.tsv --testlogs out/testlogs --bep out/bep.json --unreadable out/unknown.txt --skips packages/envoy/scripts/database-skips.sh --hand tools/inventory/unreported-cases.tsv --commit "$(git rev-parse HEAD)" --out out/inventory.json
```

It needs everything `collect.sh` gathers: the lists the test binaries declare, the reports of the run, the constant case names of the sources, the Bun rows, the configured skips the repository already declares and the hand-written list of computed names.
A configured skip is one line of `EXPECTED_SKIPS`, a JSON array of an import path, a test name and a reason, so it can name any case exactly, such as a browser test whose name is a sentence; a line of any other form makes the inventory UNKNOWN and is named.

Some of the expected tests exist only because a run reported them, so the inventory records in `evidence_run` the run whose events `--bep` names, with the options that run was given: an inventory made from the run under test expects of that run what it did, and `compare` refuses it for that.
That run is held to the rule a run under test is held to: a target is UNKNOWN, by name, for each expected test the run did not end, since a test that did not run to its end can name subtests of its own that no list then holds.
It is held as well to the rule of a run that names what a target computes, in "What ends a test".
It carries over the `restricted` and `excluded` lists of the plan, and `--unreadable` brings in what the gatherer itself could not read, so a judgement over the saved files reads a gathering that reported UNKNOWN as one, not as a gathering that found everything.
The inventory records those items in `unreadable`, an empty list where the gatherer had none, and records `null` there where no `--unreadable` file was given or that file could not be read: a gathering that reported UNKNOWN and a gatherer nobody asked are otherwise one document. The observations of a run record the same, and `compare` refuses either document without the list.
A target whose runner enumerates no case of its own is read by the writer of its report.
Bazel writes a report only where the test wrote none: it holds one case, named after the file Bazel ran, which the plan gives from the configured graph, and for a rule Bazel shards, one report for each shard, each case named after its shard.
A report the test wrote names its own cases, which nothing but a run that executed them names, so they are those of the evidence run, which is a reference by design.
A target with no report, with no file named, whose cases are not the ones the graph gives, or whose reports come from both writers, stays incomplete and named.
So does a target whose test failed and wrote no report: a test of many cases killed at its deadline and a test of one case that failed leave the same report, Bazel's one failed case, so nothing says which tests the target holds until an evidence run passes.
The same holds for a Go target, whose binary lists its tests and whose run alone names their subtests.

The tests a Go target runs are those `bazel/casecap/census` reads from its sources, with the target's `-test.run`, `-test.skip` and shard, and with the build tag that a `--tagged` target takes its tests by. The census gives its reason for each test it leaves out, and a test that is in the binary's own list or in the census alone makes the target UNKNOWN.

A Bun target's own `-t` is a part of what it runs in the same way, and Bun reports each case it leaves out as skipped.
The inventory puts such a case in `absent` with that reason and does not expect it there.
Bun matches the pattern against the names of the enclosing describes and of the case, a space between them.
The run is held to that reading: a case the pattern takes that is skipped, and a case it leaves out that ended, are findings.
A case that every target's pattern leaves out is UNKNOWN and named, so two targets that split a file cannot drop a case between them.

Both routes to a Go target's declared tests are read: the unchanged binary's own `-test.list` and the lists the run left. Where the runner's lists are the only route, nothing confirms what the runner under test wrote, and the target is UNKNOWN.
The inventory to judge a run by is the one a **reference** gather wrote, never the one gathered in the run under test: `collect.sh` builds both documents of a run from that run's own events, so an inventory from the run under test records it as its evidence run, and `compare` refuses it for that. A filtered evidence run is refused as well: the names only a run can give are in the list because that run reported them.

### `observe`

The build event file and the reports of a run give what that run did: for each target, whether its result came from a cache, and the result of each test the binary itself reported, each with the test action that reported it.

```
python3 tools/inventory/cli.py observe --bep out/bep.json --testlogs out/testlogs --plan out/plan.json --commit "$(git rev-parse HEAD)" --configuration "bazel test --config=ci --nocache_test_results" --role under-test --run-id nightly-2026-12-26 --unreadable out/unknown.txt --out out/observations.json
```

It needs the build event file of the run and the reports the run wrote.
A report of the test selector or of the runner is not evidence that a test ran: the events of the test binary are.

Each run also names what no later reader can derive from its files: the commit it tested, the configuration it ran in, and its role, which is `reference`, `under-test`, `decision` or `control`.
A run whose events name another commit than `--commit`, or that names none of these, is UNKNOWN.
Each target lists its test actions, one for each run number, shard and attempt, with how the action ended and who wrote its report, Bazel or the test.
Each result names the action that produced it, the one whose `test.xml` the report is, so a retry of one test action is told from two reports of one attempt.
Bazel's own count of a target's runs, shards, attempts and results is held to the results the events hold, so a shard whose result was lost is named although no report is missing.
An action that was stopped, and one that failed with no failed test in its report, make the run UNKNOWN: the binary ended outside the tests its report names.
A report is matched to its action by the path the run wrote it to, which ties bytes to a path and not to a producer, so `collect.sh` leaves the run's own invocation in `testlogs/INVOCATION`: a tree that names another run, or none, is UNKNOWN rather than read as this run's.
A report another run left at the same path, in a tree that names this run, is read as this run's where the action passed: Bazel's events carry no digest of a report to hold it to.
The observations also hold the invocation the run's events carry and what its own command line says about the tests it ran, read from the parsed command line and from the canonical one, since a Starlark setting such as `--@rules_go//go/config:tags`, which decides which test files compile at all, is in the canonical one alone.
Every word of that line is judged by one rule: it is an option this reader knows to leave the tests of a target alone, or an option a later reader needs, or it is UNKNOWN and named. A reader that keeps the options it knows and drops the rest is blind to every option nobody thought of, which is how `--action_env=TESTBRIDGE_TEST_ONLY=…`, a filter that reaches a test action, left no trace at all.
The value of a `--test_env` is dropped, since the name is what selects and a value is where a credential would sit, and no UNKNOWN ever shows a value.
The count of words the line held is recorded beside the options: a list of no option says nothing unless a reader knows how many words it is out of. The count is of both lines together, the parsed one and the words the canonical one adds to it, so it is at least as large as either.
Where the events hold neither line, the run says nothing about whether it left tests out by name, and that is UNKNOWN; where they hold one of the two, the options are read from it and the line that is missing is named.
An option this repository starts to pass, in `.bazelrc`, `.github/actions/setup-bazel` or `bazel/full-suite.sh`, makes every inventory and every observation UNKNOWN until `evidence.py` classifies it; `tools/testkeys/ci.go` reads the same line by the same rule.

### `compare`

The inventory and one or more observation files give the verdict.

```
python3 tools/inventory/cli.py compare --inventory out/reference-a/inventory.json --reference out/reference-a/observations.json --reference out/reference-b/observations.json --observed out/observations.json
```

It judges each observation file against the inventory, so two runs that agree with each other and both lack an expected test are incomplete, not a pass.
One rule holds for every document it reads, the inventory as well as each run: what the document does not say, what it says it could not read, and what narrowed it, is a finding, and a verdict with a finding is never a pass.
So a document that records no invocation, no options or no count of the words they came from is refused for that, and a reader cannot restore any of those holes by dropping a key.
Each expected test that a run number did not end is a finding, with the reason of "What ends a test".
A skipped test that nothing declares is a fail, and a declared one that no target it names ended is incomplete.
A test reported twice by one test action is a fail, whether or not the two results agree. So is a test that two shards of one run report, unless the report shows subtests of it.
Such a test is ended only where each shard ended it, and a shard that reports a subtest of it and nothing of the test did not. One loss stays unseen: a shard that reports such a test and no subtest of it, after a binary that exits between two tests. No target has that shape; the one that shares a test between its 12 shards gives each shard a subtest of its own.
An observation of another commit than the inventory, or one that names no commit, no configuration or no role, is incomplete.

`--reference` names the unchanged uncached runs the inventory was derived from, and takes more than one.
Every name a reference ended in a pass or a failure must be in the inventory, so a name taken out of it by hand is caught by the run that executed the test.
A reference is judged before it is believed: one that enumerated nothing, that came from a cache, that names an unread item, that is of another commit, that left tests out by name, that does not call itself a reference, that carries no id, that did not pass, or that is the very run under test holds the inventory to nothing, and the comparison says which.
What left tests out by name is read from the options the run's own events record as well as from the configuration it was given, and covers every spelling this repository can produce: `-test.run` and `-test.skip` in either dash form, `--test_filter`, a `--test_env` or an `--action_env` that sets `TESTBRIDGE_TEST_ONLY`, and Bun's `-t` and `--test-name-pattern`.
A filter is read on every run and not on the reference alone: a subtest whose name the code computes is expected only because a run reported it, so a filter on the run under test takes names out of the run that nothing else would name.
A run read a second time under another name is the same run, which the invocation its events carry says where its id does not.
A target no reference ended a test of is held to nothing either, and is named: a reference of one target says nothing about the names of another.
Every run is held to the writer the inventory names: Bazel writes a report only where the test wrote none, so a run whose report came from the other writer did not report the same thing, whatever names it holds.
A failure Bazel wrote is no result of the target's tests: in the run under test it is `test-unreported` and the verdict is incomplete, and in a reference it ends no test. So a target of one case that fails without a report of its own is incomplete, never complete.
A name the run ended and a reference that ran the target did not is a finding, and so is each expected test a reference did not end.
Where two references ran the same target, or one ran it twice, a name one ended and the other did not is a disagreement: the comparison names it and is incomplete, rather than falling back to a count.

The inventory is judged too. One that does not say whether it holds every public test target, which tests no full run selects, what of it or of its evidence could not be read, or which run that evidence came from, is UNKNOWN; one made from the run under test holds that run to its own names and is refused.
`--subset` is the caller's statement that the inventory covers the targets it names and not every public test target: without it an inventory a `--target` selection narrowed is incomplete, naming how many public test targets it leaves out, and with it the verdict records what that waived.

## What UNKNOWN means

UNKNOWN is the answer where a list is empty or could not be made, where an expected test has no evidence, or where a run, a report or a scan does not say which items it examined.

UNKNOWN is not a pass.
A check that enumerated nothing has not passed, and an empty answer that reads as a clean one is the failure this tool exists to prevent.
Every UNKNOWN names the item it is about, so a reader can see what was not read rather than what was not found.

A target the inventory could not read whole is UNKNOWN, and the tests it did enumerate are still compared: ignorance about one file of a target does not excuse the run from the cases that target enumerated, and the verdict is incomplete either way.

## Gathering the evidence of a run

`collect.sh` gathers everything the inventory needs from one uncached run, at the repository root.

```
tools/inventory/collect.sh --out <directory> [--test-arg <arg>]... [--run-id <name>] [--role reference|under-test|decision|control] [--rules <saved query answer>] <public test label>...
```

It asks the configured graph, with the flags of the run it serves, for the file Bazel runs for each label (`executables.tsv`), since another configuration can build another file; a query that answers for no target leaves every target whose report Bazel writes UNKNOWN and named.
It writes the rule graph, the plan, the build event file and the whole output of the run, the reports, the lists each test binary declares (by its own `-test.list`, and again as the shard the wrapper runs), the lists the run itself left in its undeclared outputs, the static census of the sources, the Bun rows, the inventory and the observations, with `unknown.txt` naming every item it could not read and `labels.tsv` mapping each mangled file name back to its label.

That gather is `executables.sh`, which takes the labels and the flags of the run and may be run on its own, over every test target of the repository:

```
tools/inventory/executables.sh --out out/executables.tsv --unknown out/unknown.txt --log out/bazel-cquery.log --flag --config=ci --labels out/test-labels.txt
```

One `cquery` over every test target of this repository runs Bazel out of heap, so it asks in batches, and a batch Bazel refuses it splits in half and asks again, down to one target.
Only a target whose own query fails stays unanswered, and that target alone is named: the batch is a speed knob and not a correctness one, so no heap size of any one machine is in this repository.
It exits 2 where a target is left unanswered, and `collect.sh` gives the plan the answer it does hold.

A `-test.run` or `-test.skip` test argument does not narrow the target's own filter: Go's flag parsing takes the last value of a flag, so the run executes another set of tests than the public target does, and `unknown.txt` says so. A `-t` or `--test-name-pattern` leaves Bun tests out by name in the same way. Such a run is no reference.

It keeps both routes to a target's declared tests, the binary's own listing and the lists the run left, because the two disagreeing is a finding the inventory must see.

It exits 0 only where the inventory and the observations were both complete, and 2 where either reported UNKNOWN, where an item is unknown or where the run gathered nothing.

The run is heavy, so it belongs in a build Job rather than on a session's machine.

```
/opt/legion-remote-test/legion-remote-test.sh --owner sami --project infra --script tools/inventory/collect.sh --out=/tmp/inventory --run-id=api-shards //packages/envoy/internal/dispatch/api:api_test
```

Each flag takes a one word form as well as two words, and after `--script` it needs it: the build Job runner passes the rest of the line to the script, and refuses any word there that is one of its own options, which `--out` and `--test-arg` both are.

## The hand-written list

`unreported-cases.tsv` names each subtest whose name the code computes at run time and which is an expected test all the same.

A row is three tab-separated columns: the target, the case and the reason, which names the configuration or the code that computes the name.
A row with an empty reason is malformed.
A computed name is an expected test only where this list names it; every other computed name is reported with its site, so a reader sees what the enumeration could not name.

## The suites

Each test module runs outside Bazel too, as `PYTHONPATH=bazel:tools python3 -m unittest inventory.<module>_test`, and skips nothing.
`build_test` needs the pinned TypeScript compiler: Bazel gives it, and outside Bazel `bun install` or `BUN_TIMEOUT_TYPESCRIPT` does. Without one it fails, naming the path it looked at: a skip there once hid a failure until `ci` ran it.
