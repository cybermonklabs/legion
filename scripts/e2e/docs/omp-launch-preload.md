# omp-launch-preload.sh

The proof runs the agent preload's launch identity rows against the reaper that an installed image with launch reporting ships.
It runs the `launch preload: <id>` rows of `packages/pi-legion/test/launched-agent.test.ts` in a build Job of that image, and nowhere else.

| Case | What the row observes in one live process, before and after the preload |
| --- | --- |
| `matching` | The marker names the live process by its process ID and start tick, and the preload makes it not dumpable. |
| `no-marker` | With no marker and no qualifying parent, the preload leaves the process dumpable. |
| `cleanup` | The preload removes the marker and the report descriptor variables from the environment it leaves. |
| `adopted-stale` | A survivor that inherited its predecessor's marker is not the process the marker names. |
| `legacy-direct` | The existing rule for a direct child of the shim still holds. |
| `legacy-other-parent` | A process under another parent, with no marker, does not qualify. |
| `wrong-tick` | The right process ID with the wrong start tick does not qualify. |
| `right-tick-wrong-pid` | The right start tick with another live process ID does not qualify. |
| `reaper-timeout` | The released reaper's report that ends by its timeout leaves no marker. |
| `reaper-traced` | A traced reaper leaves no marker. |
| `reaper-closed` | A closed report descriptor leaves no marker. |
| `reaper-full` | A full report queue leaves no marker. |
| `reaper-valid` | A valid report through the released reaper leaves the marker of the reported process. |
| `rejected-commit` | A delivered, authenticated rejection leaves no marker on the reporting child. |

Each row records its observations in a separate `before` and `after` record of the same process: the observed parent, process ID, start tick, incoming marker, loader path and digest, descriptor identity, environment after the preload, and live dumpability.
Tools: `bun`, `python3`, `mktemp`.
Cases: `matching`, `no-marker`, `cleanup`, `adopted-stale`, `legacy-direct`, `legacy-other-parent`, `wrong-tick`, `right-tick-wrong-pid`, `reaper-timeout`, `reaper-traced`, `reaper-closed`, `reaper-full`, `reaper-valid`, `rejected-commit`.

## Running it

A Job of the image with launch reporting runs it as a script step ([Script steps](daemon-go-job.md#script-steps)), with the installed entry and reaper.
`<wrapper-dir>` is the directory of the outer wrapper that the image's `/opt/omp/bin/omp` links to:

```sh
TMPDIR=/path/to/scratch scripts/e2e/daemon-go-job.sh --ref <commit> --image <image> --out /path/to/evidence \
  --step 'script:scripts/e2e/omp-launch-preload.sh' \
  --env 'LEGION_TEST_INSTALLED_ENTRY=/opt/omp/bin/omp' --env 'LEGION_TEST_SUBREAPER=<wrapper-dir>/omp-reaper' \
  --env 'LEGION_TEST_SUBREAPER_CHECK=<wrapper-dir>/omp-reaper-check' --env LEGION_TEST_INSTALLED_REPORTS=1
```

The script first checks the environment it inherits.
It refuses to run where `KUBERNETES_SERVICE_HOST`, `LEGION_TEST_INSTALLED_ENTRY`, `LEGION_TEST_SUBREAPER` or `LEGION_E2E_CASE_RECEIPTS` is unset, where `LEGION_TEST_INSTALLED_REPORTS` is not `1`, where `OMP_SESSION_ID` is set, and where the receipts file is inside the step's `TMPDIR`.
It runs Bun in `packages/pi-legion` with only `PATH`, a fresh `HOME` and `TMPDIR`, `KUBERNETES_SERVICE_HOST`, `LEGION_TEST_INSTALLED_ENTRY`, `LEGION_TEST_SUBREAPER`, `LEGION_TEST_INSTALLED_REPORTS` and, where it is set, `LEGION_TEST_SUBREAPER_CHECK` in its environment:

```sh
bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline --test-name-pattern '^launch preload: ' \
  --reporter=junit --reporter-outfile="$receipt_xml" test/not-dumpable-preload.test.ts test/launched-agent.test.ts
```

## What it reports

It keeps its evidence in a directory of its own under the step's `TMPDIR`, which the Job archives.
That directory holds the JUnit XML, Bun's log, what the rows leave under their `TMPDIR`, which holds their phase records, and `case-ids.txt`.
Before it reports a case, it checks the XML.
The XML must hold exactly one node of each row, from `test/launched-agent.test.ts`, with no skip, failure or error, and no other node whose name the pattern selects.
Only then does the script append the fourteen case IDs to the file that `LEGION_E2E_CASE_RECEIPTS` names, which the runner keeps outside the step's `TMPDIR`.
The runner deduplicates the IDs it reads, so the script's own check is the one that refuses a duplicated row.

`bash scripts/e2e/omp-launch-preload.sh --check-junit <junit.xml>` runs that check alone and prints the IDs it would report.
A copy of a passing receipt with a row deleted, duplicated or skipped makes it exit 1.
[`omp-natives-installed.sh`](omp-natives-installed.md) reports its rows the same way.
