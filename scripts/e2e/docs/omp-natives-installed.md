# omp-natives-installed.sh

The proof compares the Oh My Pi natives that the test fixtures cache with what the installed executable of an image extracts on its own.
It runs the four installed-image rows of `packages/pi-shared/test/omp-natives.test.ts` in a build Job of that image, and nowhere else.

| Case | Bun row | What it checks |
| --- | --- | --- |
| `ordinary-fill` | `installed natives: ordinary fill` | `nativesCache`, with an absolute scratch `XDG_CACHE_HOME` and no `LEGION_TEST_OMP_CACHE`, fills a cache whose files have the paths, sizes and SHA-256 of an independent extraction. |
| `private-build-fill` | `installed natives: private-build fill` | `populatePrivateBuildNatives` fills its explicit scratch root with the same files. |
| `built-size` | `installed natives: writeBuiltSize` | The size sidecar that `writeBuiltSize` writes holds the size that `fs.stat` gives for the independently resolved executable. |
| `ordinary-size` | `installed natives: writeOrdinaryCacheSize` | The size sidecar that `writeOrdinaryCacheSize` writes holds that same size. |

Each row runs its writer in a new Bun process with a from-scratch environment and a cache of its own, so the memoized cache of one row cannot answer the next.
The independent extraction runs the compiled executable directly.
The row finds it without the resolver it checks: the first ELF file among the entry's own target, the `.real` file beside that target and the `omp.real` file beside the entry.
It runs `config get compaction.remoteEndpoint --json` in a fresh `HOME`, as the fill does, and takes `$HOME/.omp/natives`.
An extraction that holds no file fails its row.
Where `LEGION_TEST_INSTALLED_ENTRY` is unset the rows skip.
Where it is set, a row fails when `KUBERNETES_SERVICE_HOST` is unset or `OMP_SESSION_ID` is set, since an installed executable runs only in a build Job's pod.
Tools: `bun`, `python3`, `mktemp`.
Cases: `ordinary-fill`, `private-build-fill`, `built-size`, `ordinary-size`.

## Running it

A Job runs it as a script step ([Script steps](daemon-go-job.md#script-steps)), with the image's installed entry:

```sh
TMPDIR=/path/to/scratch scripts/e2e/daemon-go-job.sh --ref <commit> --image <image> --out /path/to/evidence \
  --step 'script:scripts/e2e/omp-natives-installed.sh' \
  --env 'LEGION_TEST_INSTALLED_ENTRY=/opt/omp/bin/omp'
```

The script first checks the environment it inherits.
It refuses to run where `KUBERNETES_SERVICE_HOST`, `LEGION_TEST_INSTALLED_ENTRY` or `LEGION_E2E_CASE_RECEIPTS` is unset, where `OMP_SESSION_ID` is set, and where the receipts file is inside the step's `TMPDIR`.
It runs Bun in `packages/pi-shared` with only `PATH`, a fresh `HOME` and `TMPDIR`, `LEGION_TEST_INSTALLED_ENTRY` and `KUBERNETES_SERVICE_HOST` in its environment:

```sh
bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline --test-name-pattern '^installed natives: ' \
  --reporter=junit --reporter-outfile="$receipt_xml" test/omp-natives.test.ts
```

## What it reports

It keeps its evidence in a directory of its own under the step's `TMPDIR`, which the Job archives.
That directory holds the JUnit XML, Bun's log, each row's comparison under `tmp/installed-natives-evidence/`, and `case-ids.txt`.
Before it reports a case, it checks the XML.
The XML must hold exactly one node of each row, from `test/omp-natives.test.ts`, with no skip, failure or error, and no other node whose name the pattern selects.
Only then does the script append the four case IDs to the file that `LEGION_E2E_CASE_RECEIPTS` names, which the runner keeps outside the step's `TMPDIR`.
The runner deduplicates the IDs it reads, so the script's own check is the one that refuses a duplicated row.

`bash scripts/e2e/omp-natives-installed.sh --check-junit <junit.xml>` runs that check alone and prints the IDs it would report.
A copy of a passing receipt with a row deleted, duplicated or skipped makes it exit 1.

## Controls

`installed natives control: changed native file` and `installed natives control: wrong size`, in the same test file, run everywhere.
A fill with one changed byte, a shorter file, a missing file or an empty extraction fails its comparison, and so does a size sidecar that differs from the size of its file.
