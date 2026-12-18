# structural-witness-job.sh

- `structural-witness-job.sh`

  the Job driver of the structural witness checks, `c-structural`, whose Jobs run it before a merge, and `c-production`, which runs it again after the merge at the commit production serves:
  it builds a commit of this repository in Kubernetes Jobs, each with an isolated database, the browser harness's own PostgreSQL, and runs there every case and variant of `c-structural` in witness mode (`packages/dispatch/e2e/README.md`, "The concurrent-edit witness"):
  the rows of both witness files that the driver's `check_rows` selects, on one Dispatch process and on two, in every order and topology they hold, at the commit and at its merge base, which is the negative control.
  `check_rows` takes the header-row deletes (the table menu's, the API's, and the promotion table repair makes after a delete that promotes no row) and T-two-header-deletes, every list case (the K- rows), each with its variants, every single-writer control of the table and list classes (`control:T-` and `control:K-`, which `c-ordinary` compares with the merge base's), and the deliberate-delete report rows (`c-report:`).
  The witness's other classes hold losses that other changes measure and fix, so their rows would fail whatever this change does; a smoke run's `--grep` narrows this selection further.

  - The Jobs.
    Each side and process count is split into shards by Playwright's own `--fully-parallel --shard <i>/<n>`, one Job a shard (`--shards-one`, 3 by default, and `--shards-two`, 6 by default), so a full run is 18 Jobs.
    Each Job runs the commands of that README's "Merge-base controls and ordinary edits" with `--reporter=list,json`: first the observer and store-gate controls alone on its topology, collecting nothing when either fails, then its shard of the rows with `--workers=1 --max-failures=0`.
    The head side runs the README's head commands on the commit's own build.
    The base side builds the merge base's server and dashboard with `packages/envoy/scripts/build-dispatch-build.sh --commit <base>` from the commit's checkout, and runs the commit's harness against them with `DISPATCH_E2E_WITNESS_MERGE_BASE=1`, `DISPATCH_E2E_SERVER_BIN` and `DISPATCH_E2E_SERVER_WEB_DIST`, as the README's merge-base commands do.
    For that build the Job fetches the commit's history and the release tags without trees, and lends its checkout a checkout of the merge base as an alternate object store, since `build-dispatch-build.sh` reads both from the checkout it runs in.
    Before its checkout, each Job copies the image's PostgreSQL 18 (`/usr/lib/postgresql/18` and `/usr/share/postgresql/18`) to `/work/pg`, a step of its own in its statuses (`postgres`).
    It appends `shared_preload_libraries = 'pg_textsearch'` to the copy's `postgresql.conf.sample` where the image's lacks it, proves the copy with an `initdb` of the harness's own arguments, and points `DISPATCH_E2E_PG_BIN` at the copy's `bin`.
    The harness's `initdb` writes each cluster's `postgresql.conf` from that sample, and Dispatch's migrations create the `pg_textsearch` extension, which fails unless the server preloads its library.
    A PostgreSQL binary finds its share and lib directories by their path relative to its own, so the copy keeps the `usr/lib` and `usr/share` layout, and the image's installation stays as it is.
    The step refuses an image with no `pg_textsearch` library, and a sample that already sets `shared_preload_libraries` without it, which the appended line would override.
    It writes `appended` or `present` to `postgres-preload`, which the Job's `verdict.json` records as `postgres_preload`, and `summary.json` names the step under `postgres`.
    Each Job also lists every row of its file with Playwright's `--list`.
    A head-side Job that skips a row fails the run.
    On the base side the deliberate-delete report rows (`witness c-report:`) skip themselves, since the merge base has no reporter to measure: a base-side Job fails the run when it skips any other row, or runs one of the report rows its listing holds, and could not run when it listed no rows.
    A Job whose control skips fails the run too.
    After its controls and again after its rows it copies the witness records they wrote into its results, each copy a step of its own in its statuses (`controls-records`, `collect-records`).
    After its builds and before its first `playwright test`, it writes to `script-hashes` the path, the blob at its checkout's HEAD and the `git hash-object` of each file of its checkout that it runs, a step of its own in its statuses (`script-hashes`): the Playwright config, `e2e/run-server.sh`, which starts each Dispatch process, its witness file and, on the base side, `build-dispatch-build.sh`.
    Before its first step, it runs `dispatch_driver_isolate_work` of [`lib/dispatch-driver.sh`](lib/dispatch-driver.md), the drivers' shared isolation, which puts every home, cache and temporary file of the Job on its own volume and unsets the database URLs and process selections the image may set.
    It uploads its statuses, the log of each step, both Playwright reports and every witness record to `<prefix>/<run>/<side>-<processes>-<shard>/results.tgz` under `--results`, with its pod's own Google identity, after each step and every 300 seconds while the rows run.
    Each step runs in the background, in a process group of its own, under a time budget that ends 600 seconds before the Job's deadline, counted from the start of its script, which reads `--deadline` as `SWJ_DEADLINE`.
    The driver refuses a `--deadline` of 600 seconds or less, which would leave no step a budget.
    At the budget's end the Job stops the step's group (TERM, then KILL 5 seconds later), records the step's status as `timeout` and ends its script, whose last checkpoint uploads that step's log.
    The margin holds the pod's scheduling and image pull, which come before the script and which it cannot see, the stop of the step and that last upload.
    A pod stopped at its deadline runs the script's TERM trap at once, since the script waits for its step in the background, so it stops the step and uploads its results the same way.

  - Provenance.
    The driver refuses to run, a dry run too, when its checkout's HEAD is not `--commit`, when the file that runs is not committed there, or when its `git hash-object` differs from its blob there.
    So the driver's bytes are the commit's that the Jobs build: a run of the commit merged with main checks out that merge commit first.
    `summary.json` records the repository (the checkout's origin, as `<owner>/<name>`), the path, the commit, the blob and the hash of the file that ran, so `c-production` names the merged driver it ran.
    It refuses `compare-controls.ts`, which it runs from the same checkout, and `scripts/e2e/lib/dispatch-driver.sh` on the same terms.
    A Job holds no checkout of the driver: the script each Job runs is that library's text followed by the heredoc `IN_JOB_SCRIPT` in the driver, which writes both into the Job's command, since the isolation must hold before the Job's first step and so before its checkout holds the library; the Job clones the commit from the same repository.
    The driver records the sha256 of the text it wrote, each Job records the sha256 of the text it ran and the commits it cloned and built, and a Job whose record differs fails the run.
    A Job whose `script-hashes` names a hash of one of its files other than that file's blob at `--commit` fails the run.
    `summary.json` lists under `scripts` each file the run runs besides the driver, with its repository, path, commit, blob and the hash of the file that ran: the driver's hash for `compare-controls.ts` and the library, and each Job's hash, by part, for the files it ran; each Job's `verdict.json` holds its own under `scripts`.

  - The verdict.
    The driver reads each Job's conditions through `--kubeconfig` alone until the Job is Complete or Failed, past its deadline and 900 seconds more, or past `--queue-wait` without starting, then downloads every results object into `--out` with `gcloud storage`.
    It reads each Job's own statuses and Playwright reports, never the Job's phase: a Job is Failed whenever its script exits nonzero, on a failed row as on a broken build.
    A Job whose statuses end in a step's `timeout` reached no verdict inside its deadline, as one whose controls or rows had not finished by its deadline did; its script exits first, so the Job ends Failed.
    It checks that the shards of each side and process count together ran every selected row their file lists, a skipped row among them, since each Job's verdict judges its skips.
    Then, for each process count, it runs `bun packages/dispatch/e2e/witness/compare-controls.ts` from its own checkout over the head's and the merge base's collected records, as the README says.
    Where the rows of a side and process count, or a comparison, fall short only for shards that reached no verdict inside their deadline, the run reached no verdict, and `summary.json` gives that reason; any other shortfall is a run that could not run.
    `summary.json` in `--out` holds the commit, the base, the provenance of the driver and of the in-Job script, each file's provenance under `scripts`, the image and its `postgres` step, every Job's name and results object, each shard's counts and failing and skipped titles and the skips it may not make (`skip_faults`), the controls' verdicts, the rows of each side and process count, each comparison's output and exit status, why a row count or a comparison falls short, the row selection (`check_rows`), the grep and the pattern each Job ran (`job_grep`), and the start and end times.
    A run with `--grep`, or with one side alone (`--sides`), says that it is no check run, and [`structural-witness-production.sh`](structural-witness-production.md) refuses both.
    A Job whose copy of its witness records failed keeps no whole set of them: it could not run unless one of its controls or rows failed, and the row coverage and the comparison read its collected records as absent.
    Exit statuses: 0 every row, control and comparison passed, no control skipped, and no row skipped but the base side's report rows; 1 the Jobs ran and a row, a control or a comparison failed, a control skipped, a row skipped that its Job may not skip or a report row ran on the base side, or a Job's record names another commit or script, or a file it ran differs from its blob at the commit; 2 the harness could not run (a missing input, a checkout whose HEAD is not `--commit`, the driver, `compare-controls.ts` or the library not committed there or changed, a refused manifest, a Job that started no pod or stopped before its rows other than at its deadline or its time budget, a Job that could not keep its witness records, a base-side Job that listed no rows, missing results, or shards that together missed a row or a comparison without every shard's records, for a cause other than a Job that reached no verdict); 3 a Job reached no verdict inside its deadline, its controls or rows unfinished by then or one of its steps at its time budget, and the rows and comparisons such Jobs leave short count here too where no other shard falls short.
    Where more than one holds, 1 wins over 2, and 2 over 3.

  - Inputs and running.
    Needs a kubeconfig (`--kubeconfig`) whose identity may create, read and delete Jobs in the namespace (`--namespace`); `kubectl`, `jq`, `git` that reaches GitHub, `gcloud` with read access to the results bucket, `tar`, `sha256sum`, `setsid`, and `bun` with this checkout's `node_modules` for `compare-controls.ts`; the script run unchanged from a checkout of this repository at `--commit`; the image by digest (`--image`), holding bash, git, curl, jq, tar, bun, go, PostgreSQL 18 in `/usr/lib/postgresql/18` and `/usr/share/postgresql/18` with `pg_textsearch`'s library and extension files (each Job adds the preload in a copy of it, as "The Jobs" says) and Chromium's libraries, whose pods reach GitHub, the npm registry, Go's module proxy, Playwright's browser download and the metadata server of a Google identity that may write the results prefix (`--results`); and the deployment's compute class, labels and annotations (`--node-selector`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
    A MultiKueue manager's admission also wants `--managed-by kueue.x-k8s.io/multikueue`.
    `--base` defaults to the merge base of the commit and the default branch, read from a fetch of their history without trees; a commit already in that history, as a serving commit after a merge is, is refused without `--base`, so `c-production` names the merge base of the pull request it checks.
    `c-production` runs the driver through [`structural-witness-production.sh`](structural-witness-production.md), which reads the serving commit, checks the driver out at it and passes it `--commit`.
    `--dry-run` renders every manifest, validates each with a server-side dry run, creates nothing, and exits.
    A smoke run narrows the rows with `--grep` and runs one shard a file (`--shards-one 1 --shards-two 1`), so that no shard is empty.
    Its `--grep` must keep a control row of each process count it runs: `compare-controls.ts` fails a comparison with no control in either side's records, so such a run ends in fail.
    Run it detached, as `docs/kubernetes.md`, "Running a workload in the cluster from a role", and the driver's header set out (`flock "$log" setsid -f bash …`): it runs as long as its slowest Job, and its clean-up, which deletes every Job of the run, is a trap that a tool killing a long call does not let run.

  Legion pod only
