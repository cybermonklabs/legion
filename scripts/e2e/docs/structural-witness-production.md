# structural-witness-production.sh

Runs `c-production`: it reads the build commit that production's Dispatch server reports on its health route, holds that serving commit to the pull request's merge commit, and runs [`structural-witness-job.sh`](structural-witness-job.md) at the serving commit from a checkout of it.
So every case and variant of `c-structural` runs on the code production serves, in the driver's Jobs, each with an isolated database.
It reports the deployed revision and the behaviour of the code at it, not production traffic.

```sh
log=$(mktemp "${TMPDIR:-/tmp}/structural-witness-production.XXXXXX")
flock "$log" setsid -f bash scripts/e2e/structural-witness-production.sh \
  --health-url https://<dispatch>/healthz --merge <merge commit> --out <directory> \
  --base <merge base> --image <ref>@sha256:<digest> --namespace <namespace> \
  --kubeconfig <path> --results gs://<bucket>/<prefix> --node-selector <key=value> \
  --label <key=value> … --annotation <key=value> … --dry-run \
  > "$log" 2>&1 < /dev/null
flock "$log" cat "$log"
```

Run it with `--dry-run` first, then again without it and with a new `--out`.

## The health read

The script makes one request to production: a GET of `--health-url`, whose path must end in `/healthz`.
It sends no credential, follows no redirect and writes nothing there.
It refuses a URL that holds a user, a password, a query or a fragment.
Dispatch answers that route with JSON whose `commit` is the commit its binary was built from (`packages/envoy/cmd/dispatch/doc.go`), on a 200 and on a 503 alike.
That member is the serving commit.
Another HTTP status, a failed GET, or a body without 40 lowercase hex digits in `commit` (a build that stamped no commit reports `null`) is a run that could not start.

## The ancestry

The script fetches the serving commit from the repository its own checkout's origin names on GitHub into a checkout of its own under `TMPDIR`, and fetches the history of the serving commit, of the merge commit and of the default branch without trees into that checkout.
It then asserts, in this order:

1. the merge commit is on the default branch;

2. `git merge-base --is-ancestor <base> <merge>` holds and `git merge-base --is-ancestor <merge> <base>` does not: the merge base is an ancestor of the merge commit that does not hold it, so the driver's negative control runs the code before the change and not the change itself;

3. `git merge-base --is-ancestor <merge> <serving>`: the serving commit is the merge commit or a later commit that holds it;

4. the serving commit is on the default branch, so the code that runs is reviewed merged code;

5. the file that runs hashes, with `git hash-object`, to its blob at the serving commit (`git rev-parse <serving>:scripts/e2e/structural-witness-production.sh`), so the bytes that read production and judge the ancestry are the serving commit's.

Where the serving commit does not hold the merge commit, the check is pending: nothing runs, `production.json` says `pending`, and the script exits 4.
Any other failed assertion is a run that could not start, exit 2.

## The driver

The script runs its checkout's `scripts/e2e/structural-witness-job.sh` with `--commit <serving>` and `--out <out>/witness`, passing every other argument through unchanged and in its order.
The driver refuses to run unless its checkout's HEAD is `--commit`, so it runs the serving commit's bytes too, and its `summary.json` records its own provenance and each file's that it and its Jobs run.
The driver runs `compare-controls.ts` from a worktree of the serving commit that it makes and installs itself, so the script installs nothing in its checkout.
Once the driver ends, the script holds that `summary.json` to the serving commit: a record whose `commit` or driver commit is not the serving commit, or whose driver blob or hash is not the serving commit's blob of the driver, fails the run.
It then requires the record to say that the run was a check run (`check_run` true): every row on both sides, the commit and its merge base.
A record that does not say so proves nothing, whatever the driver exited: the check could not run, exit 2.
A driver that wrote no `summary.json` proves nothing either, whatever it exited, so that too is exit 2.

## Inputs

- `--health-url <url>`: production Dispatch's health route, `http(s)://<host>[/<path>]/healthz`.
  It is the deployment's own address, and this public repository holds none.

- `--merge <40 hex>`: the pull request's merge commit, on the default branch.

- `--base <40 hex>`: the pull request's merge base, an ancestor of `--merge` that does not hold it, which the script passes to the driver too.
  The serving commit is on the default branch, so the driver has no merge base of its own to take.

- `--out <directory>`: absent or empty, and outside the script's checkout.

- Every other argument goes to the driver, which names what each needs.
  `--commit` is the script's own, the serving commit, and is refused.
  So are `--grep`, which narrows the rows, and a `--sides` other than `head,base`, which runs one side alone: neither run is a check run.
  So is `--rows`, whose one selection, `all`, judges every row against the merge base for `c-ordinary`, where `c-production` holds the rows of `c-structural` to their expectations.
  So are `--cache` and `--cache-pin`: `c-production` runs once, at the serving commit, so its Jobs fetch every dependency themselves and read nothing another run wrote.
  With `--dry-run` the driver renders and validates its manifests and creates nothing.

It needs `curl`, `jq` and `git` that reaches GitHub.
It needs the script run unchanged from a checkout of this repository whose file is the serving commit's, and everything the driver needs, whose inputs it passes through, among them `bun` at the serving commit's `.bun-version`, which reaches the npm registry for the driver's install.
It refuses a `TMPDIR` inside that checkout, as it refuses an `--out` there: its own directory holds its checkout of the serving commit, and the driver makes its worktree and its install under the same `TMPDIR`.
It starts the driver's Jobs, 18 gVisor Jobs by default, each up to three hours, and nothing of its own.
Like the driver, it runs for as long as the slowest Job, so a role runs it detached, and stops it by signalling its process group, which the driver's clean-up trap also hears.
Like the driver, everything in it after its header is one group, which bash reads whole before it runs any of it: bash reads the later commands of a script file only as it reaches them, so without the group a rewrite of the file in place while its driver runs would change the checks it runs after the driver, though its blob was held at its start.

## What `--out` holds

- `production.json`, written once the health route has been read, whatever the outcome:

  - `verdict` (`pass`, `fail`, `could not run`, `no verdict`, `pending` or `dry run`), `exit` and `reasons`;

  - `health`: the URL, the time of the read (`read_at`), the HTTP status, the body verbatim and the commit it reports;

  - `serving_commit`, `merge_commit`, `base_commit`, `default_branch` and `default_branch_commit`;

  - `ancestry`: `merge_on_default_branch`, `base_is_ancestor_of_merge`, `merge_is_ancestor_of_base`, `serving_holds_merge` and `serving_on_default_branch`, each `null` where the run stopped before asking;

  - `production_script`: the repository (the checkout's origin, as `<owner>/<name>`), the path, the commit and its blob, the hash of the file that ran, and the checkout's HEAD.
    The commit is the serving commit once the file's bytes were held to its blob there, and the checkout's HEAD before that;

  - `driver`: the repository, the path, the serving commit, the driver's blob there and the command that ran it;

  - `driver_exit`, `check_run` (whether the driver's `summary.json` says the run was a check run, `null` where no `summary.json` was read), `dry_run`, `witness_summary` (the driver's `summary.json`), `started_at` and `ended_at`.

- `witness/`: the driver's `--out`, with its `summary.json`, each Job's results and `verdict.json`, each comparison, and the log of the driver's install.

## Exit statuses

- 0: the serving commit holds the merge commit, the driver exited 0, and its `summary.json` names the serving commit and its blob of the driver and says `check_run` true; or a dry run the driver passed.

- 1: the driver exited 1 in a check run, or its `summary.json` names another commit or other driver bytes.

- 2: the check could not run, and nothing is proved either way: a usage error, `--grep`, `--rows`, `--cache`, `--cache-pin` or a `--sides` other than `head,base`, the file not committed at its checkout's HEAD or changed, a `TMPDIR` inside that checkout, a health read that failed or named no commit, a failed fetch, a merge commit or a serving commit not on the default branch, a merge base that is not an ancestor of the merge commit or that holds it, the file not the serving commit's blob, a driver that wrote no `summary.json`, whatever it exited, a `summary.json` that does not say `check_run` true, or the driver's own 2.

- 3: the driver's 3: a Job reached no verdict before its deadline, a step's time budget or its harness's wait to start ran out.

- 4: pending: the serving commit does not hold the merge commit, so nothing ran.

The script joins `.github/e2e-scripts.json` under `elsewhere`: it needs production's address, the deployment's cluster and an operator's merge commit, so no CI job runs it.
