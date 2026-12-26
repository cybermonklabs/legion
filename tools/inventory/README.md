# The inventory

The inventory gives the expected tests of each public Bazel test target, and compares a run's observations with that list.

It makes the expected list without the test selector, without a changed runner and without a job's target selection, so a check of what ran is judged against a list that the thing under test did not write.
The expected tests of a Go target are the names that `-test.list` gives for its unchanged test binary and the subtests that an unchanged, uncached run reports, mapped to the arguments, tags and shards of the public target.
The expected tests of a Bun test file are those that an unchanged, uncached `bun test` reports, and each literal test name in the file.
The mapping from a public target to its test binary and its variant is `bazel/casecap`, which the inventory reuses rather than writing a second one.

A check that reads the inventory has one of three results: pass, fail or incomplete.
Only pass satisfies a check.

## The commands

`cli.py` has four commands.
Each exits 0 for pass, 1 for fail and 2 for incomplete or UNKNOWN, and names on stdout every item a non-pass result is about.

### `plan`

The rule graph gives one plan entry for each public test target: its runner, its inner Go test binary and the variant of that binary, or the Bun files it runs.

```
python3 tools/inventory/cli.py plan --rules out/rules.jsonl --out out/plan.json //packages/envoy/internal/dispatch/api:api_test
```

It needs the rule graph, which it loads from the file `--rules` names, or asks Bazel for once and saves there (`bazel query //... --output=streamed_jsonproto`).

### `build`

The plan, the static census of the sources and the evidence of one uncached run give the inventory: the expected tests of each target, each with the evidence that names it.

```
python3 tools/inventory/cli.py build --plan out/plan.json --root . --census out/census.jsonl --cases out/cases.jsonl --bun-rows out/bun-rows.json --lists out/lists --shard-lists out/shard-lists --run-lists out/run-lists --labels out/labels.tsv --testlogs out/testlogs --skips packages/envoy/scripts/database-skips.sh --hand tools/inventory/unreported-cases.tsv --commit "$(git rev-parse HEAD)" --out out/inventory.json
```

It needs everything `collect.sh` gathers: the lists the test binaries declare, the reports of the run, the constant case names of the sources, the Bun rows, the configured skips the repository already declares and the hand-written list of computed names.

### `observe`

The build event file and the reports of a run give what that run did: for each target, whether its result came from a cache, and the result of each test the binary itself reported.

```
python3 tools/inventory/cli.py observe --bep out/bep.json --testlogs out/testlogs --run-id nightly-2026-12-26 --out out/observations.json
```

It needs the build event file of the run and the reports the run wrote.
A report of the test selector or of the runner is not evidence that a test ran: the events of the test binary are.

### `compare`

The inventory and one or more observation files give the verdict.

```
python3 tools/inventory/cli.py compare --inventory out/inventory.json out/observations.json out/second-run/observations.json
```

It judges each observation file against the inventory, so two runs that agree with each other and both lack an expected test are incomplete, not a pass.
A skipped test whose inventory entry says in which configuration it really runs is reported as a skip with that configuration.
A skipped test that nothing declares is a fail: a later isolation check must never read such a skip as a pass.

## What UNKNOWN means

UNKNOWN is the answer where a list is empty or could not be made, where an expected test has no evidence, or where a run, a report or a scan does not say which items it examined.

UNKNOWN is not a pass.
A check that enumerated nothing has not passed, and an empty answer that reads as a clean one is the failure this tool exists to prevent.
Every UNKNOWN names the item it is about, so a reader can see what was not read rather than what was not found.

## Gathering the evidence of a run

`collect.sh` gathers everything the inventory needs from one uncached run, at the repository root.

```
tools/inventory/collect.sh --out <directory> [--test-arg <arg>]... [--run-id <name>] [--rules <saved query answer>] <public test label>...
```

It writes the rule graph, the plan, the build event file and the whole output of the run, the reports, the lists each test binary declares (by its own `-test.list`, and again as the shard the wrapper runs), the lists the run itself left in its undeclared outputs, the static census of the sources, the Bun rows, the inventory and the observations, with `unknown.txt` naming every item it could not read and `labels.tsv` mapping each mangled file name back to its label.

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
