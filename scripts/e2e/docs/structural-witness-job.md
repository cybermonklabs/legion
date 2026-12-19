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
    A Job of either side whose listing fails (`rows` nonzero) could not run, whether or not it reached its time budget later.
    A Job whose control skips fails the run too.
    After its controls and again after its rows it copies the witness records they wrote into its results, each copy a step of its own in its statuses (`controls-records`, `collect-records`).
    After its builds and before its first `playwright test`, it writes to `script-hashes` the path, the blob at its checkout's HEAD and the `git hash-object` of each file of its checkout that it runs, a step of its own in its statuses (`script-hashes`): the Playwright config, `e2e/run-server.sh`, which starts each Dispatch process, its witness file and, on the base side, `build-dispatch-build.sh`.
    Before its first step, it runs `dispatch_driver_isolate_work` of [`lib/dispatch-driver.sh`](lib/dispatch-driver.md), the drivers' shared isolation, which puts every home, cache and temporary file of the Job on its own volume and unsets the database URLs and process selections the image may set.
    It uploads its statuses, the log of each step, both Playwright reports and every witness record to `<prefix>/<run>/<side>-<processes>-<shard>/results.tgz` under `--results`, with its pod's own Google identity, after each step and every 300 seconds while the rows run.
    Each step runs in the background, in a process group of its own, under a time budget that ends 600 seconds before `--deadline` counted from the start of its script, which reads `--deadline` as `SWJ_DEADLINE`.
    Kubernetes counts the Job's own deadline from the Job's start, so the budget ends before that deadline by 600 seconds less the time the pod took to start, and after it for a pod that replaces a stopped one.
    The driver refuses a `--deadline` of 600 seconds or less, which would leave no step a budget.
    At the budget's end the Job stops the step's group (TERM, then KILL 5 seconds later), records the step's status as `timeout` and ends its script, whose last checkpoint uploads that step's log.
    The margin holds the pod's scheduling and image pull, which come before the script and which it cannot see, the stop of the step and that last upload.
    A pod stopped at the Job's deadline takes the TERM within a second while a step runs, since the script waits for its step in the background, or else once the checkpoint in progress ends: its token request has 5 seconds at most, and its upload 20, which carry the 2.9 MB of a full run's largest results object at 146 kB/s.
    The TERM trap then stops the step and uploads its results the same way; where a stalled upload spent 20 of the pod's 30 seconds of grace, the stop's 5 seconds and an ordinary upload still fit in them.

  - The builds' bound and the install's second try.
    The two steps that download Go modules, `head-build` and `base-build`, also end after 900 seconds of their own, since `go build` waits on a stalled module fetch for as long as it stalls: such a step records 124, and the Job ends at once and could not run.
    The slowest of these builds in the recorded runs took 233 seconds (a `base-build`; `head-build`s took 61 to 127).
    The install step runs `bun install --frozen-lockfile` once more where the first failed after `prebuild-install` timed out downloading better-sqlite3's prebuilt binary from GitHub: that download's 30-second idle timeout is fixed in `prebuild-install`'s code, and the module's fallback, a build from source, needs `make`, which the image lacks.
    The second install runs the failed install script again, and the step's log holds both installs.
    `lib/structural-witness-job.test.ts` runs both steps from this driver's own text (its libraries, then the in-Job script up to its cache code, then the driver's line for the step) over stand-ins for `go` and `bun`: a build that stalls, stopped at a bound lowered to 2 seconds, against one that ends inside it; an install that times out once and passes on its retry, against one that times out twice, one that fails for another cause, and one that passes at once.

  - The head's server.
    A head-side Job builds the commit's server in a step of its own, `head-build`, as `e2e/run-server.sh` would at the harness's start (`go build ./cmd/dispatch` in `packages/envoy`), and the harness takes it as `DISPATCH_E2E_SERVER_BIN`, as the base side hands it the merge base's build.
    So that build and the Go modules it downloads run under the step's time budget and its own bound, not inside the harness's 600-second wait for the server's port.
    A controls or rows step whose report ran no test (none expected, unexpected, skipped or flaky) and holds an error says the harness never started, so no test of it failed: the Job reached no verdict where each of its errors is the harness's own "did not … within <n> s" for a wait that ran out, and could not run where any other error is among them, as could a controls step that wrote no report.
    Each Job's `verdict.json` gives the verdict of its controls as `controls_verdict` (`pass`, `fail`, `not started`, or null where they did not finish or left no report), and `summary.json` lists those under `controls`; such a step's controls are `not started`.

  - The cache.
    With `--cache gs://<bucket>/<prefix>`, each Job reads and writes, with its pod's own Google identity, three kinds of object under the prefix, each named by what fixes its contents, in a layout other tools of these checks share.
    `legion-<commit>.tar.zst` holds `repo/`, a depth-1 repository of the commit with every blob, checked out.
    `bun-cache-<the first 16 hex of the sha256 of bun.lock>.tar.zst` holds `bun-cache/`, `BUN_INSTALL_CACHE_DIR` after an install from that lockfile.
    `playwright-chromium-<version>.tar.zst` holds the contents of `PLAYWRIGHT_BROWSERS_PATH` after `playwright install chromium`, named by the one `playwright-core` version bun.lock pins.
    A step of its own restores each object before the fetch it saves: `cache-checkout`, `cache-bun` and `cache-browsers`, and on the base side `cache-base-checkout` and, where the merge base's bun.lock differs, `cache-base-bun`.
    Where none was restored, the step of the same name with `-save` writes it after that fetch, only if it is still absent (`ifGenerationMatch=0`), so that Jobs that race write it once.
    The installers still run after a restore, and fetch only what it lacks.
    An object over 2 GiB, one that holds no member, one whose members hold over 6 GiB in all, or one of more members than its kind's bound is rejected before it is unpacked; the largest objects today hold 415 MB, and 1.6 GB unpacked.
    The size is held to 6 GiB twice: as the sum of the sizes `tar --zstd -tv` lists, and as the bytes `tar -xO` writes when it extracts the same members to a pipe that counts them and stops past the bound.
    The listed sizes alone do not bound what tar writes: a sparse member of the old PAX forms lists the size its header claims and writes whatever its map holds, holes as zeros, which gVisor's filesystem stores as written.
    A size that is no number, or past bash's integers, rejects the object.
    tar reads through each member's data to reach the next header, so a member whose header claims a large size makes the listing last as long as decompressing that size, whatever the object's own size; the 300-second bound on each command below is what ends it ([`lib/structural-witness-cache.md`](lib/structural-witness-cache.md)).
    The member bounds are 10,000 for a checkout object's `repo/.git/objects`, the only members it unpacks, 250,000 for a bun cache and 10,000 for Chromium, where the real objects hold 6, 75,945 and 616: unpacking each member costs a file and its time whatever its size, so an object of millions of empty files would hold its step for hours under the byte bound alone.
    A read or write that fails, or an object rejected, costs the Job only the time: the step still passes, the object stays as it is, and the Job fetches from the network as it does with no cache.
    Each transfer ends where it stalls, below 1 MB/s for 60 seconds or past 1800 seconds.
    Every other command a cache step runs on an object, its files or `bun.lock` (`sha256sum`, tar's listing and count, unpacking and packing, the move into place and each command of a checkout object's check) ends after 300 seconds, where a restore of the 415 MB bun object took 18 to 30 s in all in real Jobs, and the object is then rejected.
    The prefix should be one whose objects expire, since each commit adds a checkout object; a Job writes an expired object again.
    Each Job records in `cache-objects`, and its `verdict.json` under `cache`, every object it used, wrote or rejected: its path, generation and sha256, whether it was pinned, content-checked, unpinned, written or rejected, and why it was rejected; `summary.json` lists them all under `cache`, beside the cache's URL, its pins, and whether the run allowed unpinned objects (`unpinned_objects_allowed`).
    Without `--cache` no cache step runs, and the Jobs fetch everything from the network.

  - What a Job may use from the cache.
    Every build account can replace a cache object, so a Job uses a checkout object, in any run, only once its content is checked: the object holds the commit, `git fsck --full --strict` finds every object it holds sound and the commit's tree whole, and the Job makes the checkout from those objects alone, hard-linked into a fresh repository so that no byte of them is written again, with no fetch from GitHub.
    The object's index, files, config and hooks are never unpacked, so no edit of them reaches the checkout.
    The checkout step uses a restored checkout only where the restore finished whole, which it marks; a move into place that failed leaves no mark, and the step removes what is there and fetches.
    The bytes tar writes are bounded, but not what a checkout object costs after: a hard link names a file again in a member of no size, and git inflates an object to a thousand times its stored size or more.
    So before git reads them the Job rejects an object that holds anything but files and directories, since a real object store holds nothing else: a symbolic link could lead the check into another checkout's objects, and a FIFO named like a loose object would hold `git fsck` at its open.
    It rejects one that holds a file of more than one link, which a copy would write out once for each link.
    `stat` reads each entry's type and link count, so these checks do not rest on the type a directory listing reports.
    It rejects one whose files' apparent size is over 6 GiB in all, which counts a sparse file whole, and one whose objects inflate to over 6 GiB in all, by the sizes `git cat-file --batch-all-objects` reads from their headers.
    Each command of the check ends after 300 seconds, where a real object's `git fsck` takes 3 to 6, and the object is then rejected.
    So a checkout object puts at most 6 GiB of files and a checkout of at most 6 GiB on the Job's volume.
    A check run uses a bun-cache or playwright-chromium object only where `--cache-pin <object>=<generation>:<sha256>` names it: the Job reads that generation alone and checks the sha256 of the bytes it read; it reads no unpinned one, fetches that dependency from npm or Playwright instead, and may still write the object where it is absent.
    A pinned object whose generation is gone, or whose bytes have another sha256, is rejected, and the Job fetches from upstream.
    The bun and Chromium objects are checked no other way: a pin holds a Job to the bytes its sha256 names, and an unpinned object's sha256 in the record only names the bytes a Job used.
    A run that is no check run reads unpinned objects too, and a Job that used one writes no object from then on, since what it builds may hold that object's bytes: each `-save` step after it logs why and writes nothing.
    So a pin's sha256 comes only from a Job's or a session's own build from upstream, by its own install or download: a `written` record, which only a Job that used nothing unpinned makes, never from reading an object already in the cache; the driver cannot tell where a pin came from, so `summary.json` records every pin.
    A check run's Job whose record names an object it used neither content-checked nor at its pin could not run.

  - Provenance.
    The driver refuses to run, a dry run too, when its checkout's HEAD is not `--commit`, when the file that runs is not committed there, or when its `git hash-object` differs from its blob there.
    So the driver's bytes are the commit's that the Jobs build: a run of the commit merged with main checks out that merge commit first.
    `summary.json` records the repository (the checkout's origin, as `<owner>/<name>`), the path, the commit, the blob and the hash of the file that ran, so `c-production` names the merged driver it ran.
    It refuses `compare-controls.ts`, which it runs from the same checkout, and the two libraries each Job's script begins with, [`scripts/e2e/lib/dispatch-driver.sh`](lib/dispatch-driver.md) and [`scripts/e2e/lib/structural-witness-cache.sh`](lib/structural-witness-cache.md), on the same terms.
    A Job holds no checkout of the driver: the script each Job runs is the text of those libraries followed by the heredoc `IN_JOB_SCRIPT` in the driver, which writes all three into the Job's command, since the isolation must hold before the Job's first step and the cache's restores run before its checkout, so before its checkout could hold either library; the Job clones the commit from the same repository.
    The driver records the sha256 of the text it wrote, each Job records the sha256 of the text it ran and the commits it cloned and built, and a Job whose record differs fails the run.
    A Job whose `script-hashes` names a hash of one of its files other than that file's blob at `--commit` fails the run.
    `summary.json` lists under `scripts` each file the run runs besides the driver, with its repository, path, commit, blob and the hash of the file that ran: the driver's hash for `compare-controls.ts` and the libraries, and each Job's hash, by part, for the files it ran; each Job's `verdict.json` holds its own under `scripts`.

  - The verdict.
    The driver reads each Job's conditions through `--kubeconfig` alone until the Job is Complete or Failed, past its deadline and 900 seconds more, or past `--queue-wait` without starting, then downloads every results object into `--out` with `gcloud storage`.
    It reads each Job's own statuses and Playwright reports, never the Job's phase: a Job is Failed whenever its script exits nonzero, on a failed row as on a broken build.
    A Job whose statuses end in a step's `timeout` reached no verdict inside its deadline, as one whose controls or rows had not finished by its deadline did; its script exits first, so the Job ends Failed.
    It checks that the shards of each side and process count together ran every selected row their file lists, a skipped row among them, since each Job's verdict judges its skips.
    Playwright 1.64.1 gives shard i of n floor(T/n) of the T rows it shares out, the rows its listing does not skip at load, and one more to each of the first T mod n shards, so each shard whose rows finished must have run exactly that share: one that ran another count could not run, whatever else is late, even where it could not keep its records after.
    Every row of the witness files is a test group of its own, with no serial suite and no `beforeAll` or `afterAll`.
    Playwright moves a group of rows whole to the shard where its first row falls, so a group that straddles two shards' ranges puts at least two shards off their share: the run could not run, unless each of those shards reached no verdict before its rows finished, where it reaches no verdict, and it never passes; groups inside the ranges leave every share as it is, and the shards still run every row.
    Then, for each process count, it runs `bun packages/dispatch/e2e/witness/compare-controls.ts` from its own checkout over the head's and the merge base's collected records, as the README says.
    Where the rows of a side and process count, or a comparison, fall short only for shards that reached no verdict, and every other shard ran exactly its share, the run reached no verdict, and `summary.json` gives that reason; any other shortfall is a run that could not run.
    `summary.json` in `--out` holds the commit, the base, the provenance of the driver and of the in-Job script, each file's provenance under `scripts`, the image and its `postgres` step, every Job's name and results object, each shard's counts and failing and skipped titles and the skips it may not make (`skip_faults`), the controls' verdicts, the rows of each side and process count, each comparison's output and exit status, why a row count or a comparison falls short, the row selection (`check_rows`), the grep and the pattern each Job ran (`job_grep`), the cache (`cache`), and the start and end times.
    A run with `--grep`, or with one side alone (`--sides`), says that it is no check run, and [`structural-witness-production.sh`](structural-witness-production.md) refuses both.
    A Job whose copy of its witness records failed keeps no whole set of them: it could not run unless one of its controls or rows failed, and the row coverage and the comparison read its collected records as absent.
    Exit statuses: 0 every row, control and comparison passed, no control skipped, and no row skipped but the base side's report rows; 1 the Jobs ran and a row, a control or a comparison failed, a control skipped, a row skipped that its Job may not skip or a report row ran on the base side, or a Job's record names another commit or script, or a file it ran differs from its blob at the commit; 2 the harness could not run (a missing input, a checkout whose HEAD is not `--commit`, the driver, `compare-controls.ts` or the library not committed there or changed, a refused manifest, a Job that started no pod or stopped before its rows other than at its deadline or its time budget, a harness that could not start, a Job whose listing failed, a Job that could not keep its witness records, a base-side Job that listed no rows, a shard that ran other than its share, a check run that used an unchecked cache object, missing results, or shards that together missed a row or a comparison without every shard's records, for a cause other than a Job that reached no verdict); 3 a Job reached no verdict: its deadline, a step's time budget or its harness's wait to start ran out first, and the rows and comparisons such Jobs leave short count here too where every other shard ran exactly its share.
    Where more than one holds, 1 wins over 2, and 2 over 3.

  - Inputs and running.
    Needs a kubeconfig (`--kubeconfig`) whose identity may create, read and delete Jobs in the namespace (`--namespace`); `kubectl`, `jq`, `git` that reaches GitHub, `gcloud` with read access to the results bucket, `tar`, `sha256sum`, `setsid`, and `bun` with this checkout's `node_modules` for `compare-controls.ts`; the script run unchanged from a checkout of this repository at `--commit`; the image by digest (`--image`), holding bash, git, curl 8.4.0 or later (an older one lets a body of unknown length past `--max-filesize`), jq, tar, bun, go, PostgreSQL 18 in `/usr/lib/postgresql/18` and `/usr/share/postgresql/18` with `pg_textsearch`'s library and extension files (each Job adds the preload in a copy of it, as "The Jobs" says) and Chromium's libraries, and, with `--cache`, `zstd` and a `tar` that runs it, whose pods reach GitHub, the npm registry, Go's module proxy, Playwright's browser download and the metadata server of a Google identity that may write the results prefix (`--results`) and read and create objects under `--cache`; and the deployment's compute class, labels and annotations (`--node-selector`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
    A MultiKueue manager's admission also wants `--managed-by kueue.x-k8s.io/multikueue`.
    `--base` defaults to the merge base of the commit and the default branch, read from a fetch of their history without trees; a commit already in that history, as a serving commit after a merge is, is refused without `--base`, so `c-production` names the merge base of the pull request it checks.
    `c-production` runs the driver through [`structural-witness-production.sh`](structural-witness-production.md), which reads the serving commit, checks the driver out at it and passes it `--commit`.
    `--dry-run` renders every manifest, validates each with a server-side dry run, creates nothing, and exits.
    A smoke run narrows the rows with `--grep` and runs one shard a file (`--shards-one 1 --shards-two 1`), so that no shard is empty.
    Its `--grep` must keep a control row of each process count it runs: `compare-controls.ts` fails a comparison with no control in either side's records, so such a run ends in fail.
    Run it detached, as `docs/kubernetes.md`, "Running a workload in the cluster from a role", and the driver's header set out (`flock "$log" setsid -f bash …`): it runs as long as its slowest Job, and its clean-up, which deletes every Job of the run, is a trap that a tool killing a long call does not let run.

  Legion pod only
