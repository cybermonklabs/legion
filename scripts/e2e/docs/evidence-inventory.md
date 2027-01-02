# Inventory evidence

`evidence-inventory.py` matches each case of a test inventory to a passing event from build-service runs of one named commit.
It reads the run record and `artifacts.tar.gz` that `legion-remote-test.sh --bazel` stores for each run.

```sh
python3 scripts/e2e/evidence-inventory.py \
  --inventory tests/census/infra-3570/faults/v-child-fixtures/inventory.tsv \
  --revision "$HEAD" --run run-one --run run-two
```

`--revision` takes the full commit of 40 lower-case hex characters.
Each `--run` directory holds `run-record.json` and `artifacts.tar.gz`.
Repeat `--run` for disjoint runs of the same commit.

## Inventory

The inventory is a TSV file with the header `case`, `kind`, `target`, `test`, `subtests` and `original`.
`case` is a unique name, and `kind` is `original` or `supplement`.
`target` is the Bazel label that runs the test.
`subtests` is `-` for the test itself, or the path of one subtest below `test` as Go names it in the report.
A subtest path can hold commas and slashes, and never white space, since Go writes each space as `_`.
`original` names the original test or path that the case stands for, and `-` for a supplement.

## Identity

The checker reads each run's identity before any test result.
It refuses every run when one of them fails this check, prints no case, and exits one.
A run passes the check when:

- the run record's `test_run.commit` is the named revision;

- `test_run.flags` holds `--nocache_test_results`;

- the SHA-256 of `artifacts.tar.gz` is the record's `test_run.evidence.sha256`;

- the build event file's `COMMIT_SHA` build metadata is the named revision;

- the build event file's options hold `--nocache_test_results` or `--cache_test_results=0`.

## Results

For each target, the checker reads the build event file's `testResult` and `testSummary` events and each `test.xml` they name.
It prints a header and one tab-separated line per inventory case: the case, the target, the test path, the status and the run.
The run is the directory name before `artifacts.tar.gz` in the record's `test_run.evidence.object`.

| Status | Meaning |
| --- | --- |
| `PASS` | Each named test or subtest has one passing test case in the target's report. |
| `MISSING` | No run holds the target, or its report has no test case of that name. |
| `FAIL` | A named test case has a failure or an error. |
| `SKIPPED` | A named test case was skipped. |
| `CACHED` | Bazel marked the target's result `cachedLocally` or `cachedRemotely`. |
| `RETRIED` | Bazel ran the target more than once, in one run or in two runs, or the report names the test case twice. |

The last line on standard error counts the cases that pass.
The checker exits zero when every case passes, one for any other status or a refused identity, and two for unreadable or invalid input.

## Runs for v-child-fixtures

The inventory names tests of `//packages/daemon/internal/daemon:daemon_test_shard_1` and `//packages/envoy/internal/dispatch/api/tests/workflow:workflow_test_shard_1`.
With `-test.run`, the Go wrapper runs every named test in that shard target, so one run of both labels holds every case.

```sh
/opt/legion-remote-test/legion-remote-test.sh --owner engineering --project infra --ref "$HEAD" \
  --bazel //packages/daemon/internal/daemon:daemon_test_shard_1 \
  --bazel //packages/envoy/internal/dispatch/api/tests/workflow:workflow_test_shard_1 \
  --test-arg -test.v --test-arg -test.run --test-arg "^($(cut -f4 "$INVENTORY" | tail -n +2 | sort -u | paste -sd '|'))\$"
```

Download the run's `run-record.json` and `artifacts.tar.gz` into one directory and give it to `--run`.

## Tests

```sh
python3 -I -m unittest discover -s scripts/e2e -p 'evidence_test.py'
```

`EvidenceInventoryTest` runs the checker on the fixture in `scripts/e2e/testdata/evidence-inventory`.
