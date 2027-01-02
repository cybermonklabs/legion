# The inventory

The inventory gives the expected tests of each public Bazel test target, and compares a run's observations with that list.

## The commands

`cli.py` has four commands.
Each exits 0 for pass, 1 for fail and 2 for incomplete or UNKNOWN, and names on stdout every item a non-pass result is about.

### `plan`

The rule graph gives one plan entry for each public test target: its runner, its inner Go test binary and the variant of that binary, or the Bun files it runs.

```
python3 tools/inventory/cli.py plan --rules out/rules.jsonl --out out/plan.json --target //packages/envoy/internal/dispatch/api/tests/issues:issues_test_shard_1
```

It needs the rule graph, which it loads from the file `--rules` names, or asks Bazel for once and saves there (`bazel query //... --output=streamed_jsonproto`), with the commit of the tree at `--root` in `<file>.commit`.

### `build`

The plan, the static census of the sources and the evidence of one uncached run give the inventory: the expected tests of each target, each with the evidence that names it.

```
python3 tools/inventory/cli.py build --plan out/plan.json --census out/census.jsonl --cases out/cases.jsonl --bun-rows out/bun-rows.json --lists out/lists --shard-lists out/shard-lists --run-lists out/run-lists --labels out/labels.tsv --testlogs out/testlogs --bep out/bep.json --unreadable out/unknown.txt --skips packages/envoy/scripts/database-skips.sh --hand tools/inventory/unreported-cases.tsv --commit "$(git rev-parse HEAD)" --out out/inventory.json
```

It needs everything `collect.sh` gathers: the lists the test binaries declare, the reports of the run, the constant case names of the sources, the Bun rows, the configured skips the repository already declares and the hand-written list of computed names.
The inventory to judge a run by is the one a **reference** gather wrote, never the one gathered in the run under test: `collect.sh` builds both documents of a run from that run's own events, so an inventory from the run under test records it as its evidence run, and `compare` refuses it for that. A filtered evidence run is refused as well: the names only a run can give are in the list because that run reported them.

### `observe`

The build event file and the reports of a run give what that run did: for each target, whether its result came from a cache, and the result of each test the binary itself reported, each with the test action that reported it.

```
python3 tools/inventory/cli.py observe --bep out/bep.json --testlogs out/testlogs --plan out/plan.json --commit "$(git rev-parse HEAD)" --configuration "bazel test --config=ci --nocache_test_results" --role under-test --run-id nightly-2026-12-26 --unreadable out/unknown.txt --out out/observations.json
```

It needs the build event file of the run and the reports the run wrote.

### `compare`

The inventory and one or more observation files give the verdict.

```
python3 tools/inventory/cli.py compare --inventory out/reference-a/inventory.json --reference out/reference-a/observations.json --reference out/reference-b/observations.json --observed out/observations.json
```

`--reference` names the unchanged uncached runs the inventory was derived from, and takes more than one.
A reference is judged before it is believed: one that enumerated nothing, that came from a cache, that names an unread item, that is of another commit, that left tests out by name, that does not call itself a reference, that carries no id, that did not pass, or that is the very run under test holds the inventory to nothing, and the comparison says which.
What left tests out by name is read from the options the run's own events record as well as from the configuration it was given, and covers every spelling this repository can produce: `-test.run` and `-test.skip` in either dash form, `--test_filter`, a `--test_env` or an `--action_env` that sets `TESTBRIDGE_TEST_ONLY`, and Bun's `-t` and `--test-name-pattern`.

`--subset` is the caller's statement that the inventory covers the targets it names and not every public test target: without it an inventory a `--target` selection narrowed is incomplete, naming how many public test targets it leaves out, and with it the verdict records what that waived.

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

It exits 2 where a target is left unanswered, and `collect.sh` gives the plan the answer it does hold.

A `-test.run` or `-test.skip` test argument does not narrow the target's own filter: Go's flag parsing takes the last value of a flag, so the run executes another set of tests than the public target does, and `unknown.txt` says so. A `-t` or `--test-name-pattern` leaves Bun tests out by name in the same way. Such a run is no reference.

It exits 0 only where the inventory and the observations were both complete, and 2 where either reported UNKNOWN, where an item is unknown or where the run gathered nothing.

The run is heavy, so it belongs in a build Job rather than on a session's machine.

```
/opt/legion-remote-test/legion-remote-test.sh --owner sami --project infra --script tools/inventory/collect.sh --out=/tmp/inventory --run-id=api-shards //packages/envoy/internal/dispatch/api/tests/issues:issues_test_shard_1 //packages/envoy/internal/dispatch/api/tests/issues:issues_test_shard_2
```

Each flag takes a one word form as well as two words, and after `--script` it needs it: the build Job runner passes the rest of the line to the script, and refuses any word there that is one of its own options, which `--out` and `--test-arg` both are.

## The hand-written list

`unreported-cases.tsv` names each subtest whose name the code computes at run time and which is an expected test all the same.

A row is three tab-separated columns: the target, the case and the reason, which names the configuration or the code that computes the name.
A row with an empty reason is malformed.

## The suites

Each test module runs outside Bazel too, as `PYTHONPATH=bazel:tools python3 -m unittest inventory.<module>_test`, and skips nothing.
`build_test` needs the pinned TypeScript compiler: Bazel gives it, and outside Bazel `bun install` or `BUN_TIMEOUT_TYPESCRIPT` does. Without one it fails, naming the path it looked at: a skip there once hid a failure until `ci` ran it.
