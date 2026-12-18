# Fixtures of legacy-subjects-chain.test.sh

Each file here is an answer captured from the program it stands for, as the commands below captured it on 2026-12-12; the test's fakes answer with these bytes, or in their format, which the test's first case holds the fake `dispatch` to.

## gate/: the answers of legacy-subjects-gate.sh

`<name>.out` is the gate's whole output (standard output and error, as `2>&1` joins them), `<name>.rc` its exit status, and `<name>.json` the record it wrote to `--record`; `refused` wrote none.
Each was captured from `legacy-subjects-gate.test.sh`'s own fake stack, by running its `readings` group from a copy whose trap keeps the cases' directory and whose `run_gate` keeps each run's output and status beside the case's record:

```sh
s=$(mktemp -d "$TMPDIR/chain-gate-capture.XXXXXX")
cd packages/envoy/scripts
mkdir "$s/lib"
cp legacy-subjects-gate.sh legacy-subjects-purge.sh "$s/"
cp lib/legacy-subjects-gate-*.* lib/legacy-subjects-purge-nats.sh "$s/lib/"
awk -v q="'" '
$0 == "trap " q "rm -rf \"$root\"" q " EXIT" { print "trap " q "echo \"kept $root\" >&2" q " EXIT"; next }
keep && $0 == "  status=$?" { print "  status=$?; printf \"%s\\n\" \"$output\" >\"$FAKE/output\"; echo \"$status\" >\"$FAKE/status\""; keep = 0; next }
$0 == "  output=$(PATH=\"$root/bin:$PATH\" bash \"$gate\" \"$@\" 2>&1)" { keep = 1 }
{ print }' legacy-subjects-gate.test.sh >"$s/legacy-subjects-gate.test.sh"
bash "$s/legacy-subjects-gate.test.sh" readings   # prints the kept directory last: kept <root>
```

Each fixture is `<root>/case-<n>-<random>/{output,status,record.json}` of the case named below. Find a case by its name, never by a number from an earlier capture, since cases added to the group move the numbers: the run prints one `ok: <name>` line for each case, in order, and a case's `<n>` is the count of those lines before its own.

| Fixture | Case of `legacy-subjects-gate.test.sh readings` | Last line, exit |
| --- | --- | --- |
| `first-reading` | a clean fleet's first reading is a first reading, never GATE OPEN | `FIRST READING: …`, 4 |
| `open` | a clean fleet read twice, 200 s apart, with the five facts true, opens | `GATE OPEN`, 0 |
| `shut` | a listener whose count rose between the readings shuts the gate | `GATE SHUT`, 1 |
| `unknown-apart` | readings further apart than a listener's durable outlives its listener are UNKNOWN | `UNKNOWN`, 3 |
| `unknown-stream` | a stream made anew between the readings is UNKNOWN | `UNKNOWN`, 3 |
| `refused` | a first reading of an earlier version of the gate is refused | the usage, 2 |

The outputs name the capture's own scratch paths, its fake cluster `example-cluster` and its fake listener `envoy-hub.example-tailnet.ts.net`; they hold no private name.

## dispatch/: the dispatch command's answers

Captured on 2026-12-12 from Dispatch against test files on the issue INFRA-8590, with the `dispatch` command of `@sjawhar/pi-envoy` from an Oh My Pi session, each answer its standard output (standard error was empty each time), in this order:

| Fixture | Command | Exit |
| --- | --- | --- |
| `artifact-json.out` | `dispatch artifact --issue INFRA-8590 --name chain-capture-test.json --path chain-capture-test.json`, the file `gate/open.json` | 0 |
| `artifact-txt.out` | `dispatch artifact --issue INFRA-8590 --name chain-capture-test.txt --path chain-capture-test.txt` | 0 |
| `doc-read-json.out` | `dispatch doc-read --issue INFRA-8590 --artifact chain-capture-test.json` | 0 |
| `doc-read-txt.out` | `dispatch doc-read --issue INFRA-8590 --artifact chain-capture-test.txt` | 0 |
| `doc-read-missing.out` | `dispatch doc-read --issue INFRA-8590 --artifact chain-capture-missing.json` | 1 |
| `read.out` | `dispatch read --issue INFRA-8590 --events 1` | 0 |
| `artifact-md.out` | `dispatch artifact --issue INFRA-8590 --name chain-capture-test.md --content-file chain-capture-test.md` | 0 |
| `doc-read-md.out` | `dispatch doc-read --issue INFRA-8590 --artifact chain-capture-test.md` | 0 |
| `artifact-md-held.out` | the same upload again, with no `--force` | 2 |
| `artifact-md-force.out` | `dispatch artifact --issue INFRA-8590 --name chain-capture-test.md --content-file chain-capture-test-v2.md --force --precondition-json '{"document":"<the token doc-read-md.out names>"}'` | 0 |
| `artifact-md-stale.out` | that upload again, naming the same token, which no longer names the live version | 1 |
| `doc-read-md-v2.out` | `dispatch doc-read --issue INFRA-8590 --artifact chain-capture-test.md` | 0 |

`chain-capture-test.txt`, `chain-capture-test.md` and `chain-capture-test-v2.md` are the files uploaded.
In `read.out` the issue's link names `dispatch.internal.example` and its assignee `person@example.com` in place of the deployment's host and the person's address, and its References and Referenced by lists are cut to their first three entries; nothing else is changed in any capture.
The first line of each `artifact-md*.out` is the warning the capturing session's own AskGate printed, which the fake does not print: the test compares the last line of those answers.
