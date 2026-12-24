# dispatch-spec-job.sh

- `dispatch-spec-job.sh`

  one Playwright spec file of `packages/dispatch`, run alone with `--workers=1` in one Playwright project (`chromium` unless `--project` names another), or the rows of it whose titles `--grep` matches, against a Dispatch that the repository's e2e harness (`packages/dispatch/e2e/playwright.config.ts` and its global setup) builds from one commit, as one Kubernetes Job under gVisor on the browser CI image digest the caller names, under the rules of `docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md`, "Running a workload in the cluster from a role".
  A check that runs a spec this way before a merge runs it again after the merge with this script at the merged commit, so both results come from the same bytes of it.
  `--spec` names the file, `packages/dispatch/e2e/<file>.e2e.ts`, and has no default;
  `--commit` names the commit the Job checks out from GitHub, which it builds as it is, with the tip of `main` merged into it in the Job's own clone (`--merge-main`), or as a negative control (`--base <commit>`), as [The tree](#the-tree) says;
  `--client <commit>` serves another commit's web client in place of the tree's, a negative control of the client alone ([The client](#the-client)).
  The Job downloads Go and Bun as that tree pins them ([The toolchain](#the-toolchain)), builds what the harness reads, runs the spec, and writes its report directory as one tarball, `<prefix>/<run>/report.tgz` under `--out`, with the pod's own credential ([What the Job runs](#what-the-job-runs));
  the script reads it back from there with its own credential, since the worker deletes the Job's pods seconds after the Job ends, prints each row's errors and attachments, one `PASS` or `FAIL` line for each row and `PLAYWRIGHT EXIT STATUS: <n>`, and exits with Playwright's exit status, 0 only when every row passed ([What it prints](#what-it-prints)), or, with `--expect-fail <regex>`, with the verdict of a negative control read from the JSON report ([A negative control](#a-negative-control)).
  Needs a pod whose credential may create and delete a Job on the cluster that takes it (`kubectl -n <namespace> auth can-i create jobs` and `auth can-i delete jobs` answer `yes`, with `--kubeconfig` where that cluster is not the pod's own), `kubectl`, `curl`, `jq`, `tar` and `gzip`, a Cloud Storage prefix both the Job's pod and this pod may write and read (`--out`), the browser CI image by digest (`--image`, the digest the `alone` job of `.github/workflows/dispatch-browser.yaml` runs), and the deployment's namespace, compute class, storage class, labels and annotations (`--namespace`, `--node-selector`, `--storage-class`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
  `--dry-run` renders the manifest, validates it with `kubectl` (a server dry run where this pod may create a Job, which prints the Job's `spec.managedBy`, `kueue.x-k8s.io/multikueue` on a MultiKueue manager; else `kubectl`'s own schema, and not at all where `kubectl` reaches no cluster), prints it, creates nothing, and exits.
  Legion pod only

## Owner and project

Pass `--label owner=<login>` for the person responsible for the run; it has no default.
Pass `--label project=<key>` for the project, or set `LEGION_PROJECT`.
An explicit project label takes precedence over `LEGION_PROJECT`.
Both values must match `^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$`: 1–63 characters, starting with a lower-case letter, ending with a lower-case letter or digit, and containing only lower-case letters, digits, `_` and `-`.
The script refuses a missing or invalid value before cluster access, naming the input and its rule without rewriting it.
Both labels appear on the Job and its pod template alongside the other `--label` inputs.

## The tree

The Job clones nothing whole: it fetches what the way it builds needs, from `https://github.com/cybermonklabs/legion`, into a repository of its own on its disk.

- `--commit <c>` alone: `c` at depth one, checked out as it is.

- `--commit <c> --merge-main`: `c`, and `main`'s whole history without its blobs (`--filter=blob:none`), so the merge finds its base; it checks out `c` and runs `git merge --no-edit origin/main`.
  The merge commit is the Job's alone, and nothing is pushed.
  `run.txt` records the tip of `main` it merged as `main=`.

- `--commit <c> --base <b>`: `b` and `c` at depth one; it checks out `b` and copies from `c` every file under `packages/dispatch/e2e/` that `c` adds or changes against `b` (`git diff --no-renames --diff-filter=AMT`), so the spec and its helpers run against `b`'s code.
  A `c` that deletes or renames a file there is refused, since the copy would leave it in place (`--no-renames` reads a rename as a delete and an add), and so is a `c` that adds and changes nothing there.
  `run.txt` records the files it copied as `copied=`.

Each way prints the log of the commits it read and `git status --short`, records the commit the spec runs at as `ran_at=` and the spec's SHA-256 in `run.txt`, and stops where that tree holds no `--spec`.

## The client

`--client <k>` goes with `--commit <c>` alone or with `--merge-main`, never with `--base` or with `c` itself, and with no stub project (`stub`, `stub-…`).
A stub project loads its page from its own file server, `e2e/stub/static-server.ts`, which serves `webDistOf("a")` of `e2e/harness-processes.ts`: the dist `DISPATCH_E2E_WEB_DIST` names, or the tree's `web/dist`.
It never reads `DISPATCH_E2E_SERVER_WEB_DIST`, the variable the Job hands `k`'s dist in, so a stub run with `--client` would test the tree's own client and read as a control of `k`'s.
After the tree's builds, the Job fetches `k` at depth one into a repository of its own and prints its log, runs `bun install --frozen-lockfile --ignore-scripts` there with the tree's Bun, and `bun run build:contracts` and `bun --bun run build:web` in its `packages/dispatch`, so `k`'s Vite runs on Bun whether or not `k`'s own script says `--bun`.
It hands that `web/dist` to the harness as `DISPATCH_E2E_SERVER_WEB_DIST`, which `e2e/run-server.sh` serves in place of the tree's own (`packages/dispatch/e2e/README.md`), so the tree's server and specs run against `k`'s client.
`run.txt` records `client=` and the command with that variable before it.
A step of it that fails stops the run in its stage: `client-checkout`, `client-install`, `client-contracts` or `client-web`.

## The toolchain

The browser CI image carries no Go and no Bun.
The Job downloads both at the versions the checked-out tree pins, and checks each against the SHA-256 that the same file pins beside the version:

- Go: `ARG GO_VERSION` of `packages/daemon/docker/worker.Dockerfile`, and its `go.dev/dl` tarball checked against `ARG GO_SHA256` beside it.

- Bun: `.bun-version`, and the binary `bun-linux-x64/bun` of that release's zip checked against the `digest` of the `bun-linux-x64` row of `.github/ci-tools.yaml`, whose `version` must be `.bun-version`'s.
  The Job reads that row and checks the binary through the tree's `.github/scripts/ci-tools.sh` (`ci_tools_field`, `ci_tools_digest` and `ci_tools_verify`), the one reader of that manifest, as `.github/actions/setup-bun` does, with the image's python3 and PyYAML.

Each of those files pins a version and its digest together, and the tree is the one the Job builds, so a run at the merged commit after the merge builds with what that commit pins, and the caller passes no value that could drift from it.
`packages/envoy/go.mod` names Go's version but no digest.
A tree that no longer pins a value the Job reads stops the run in its `tools` stage, naming the file.

## What the Job runs

The Job's container runs `lib/dispatch-spec-job-container.sh`, which the script writes into the manifest, all of it after the header that ends at its first blank line, since a Job holds no checkout.
From the tree's root, `bun install --frozen-lockfile --ignore-scripts`;
in `packages/envoy`, `go build -tags testhooks -o ./dispatch-e2e ./cmd/dispatch` and `go build -o /dev/null ./internal/dispatch/store/cmd/connections`, which the harness builds again (`run-server.sh`) and runs with `go run` (`harness-postgres.ts`), so both find their packages in the cache;
in `packages/dispatch`, `bun run build:contracts` and `DISPATCH_TEST_HOOKS=1 bun --bun run build:web`, the test build (`build:web:test` spelled out, since the commit the Job checks out may predate that script);
with `--client`, the client's tree and its build ([The client](#the-client));
then, from `packages/dispatch`, with the image's PostgreSQL 18:

```sh
DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin bunx playwright test \
  --config e2e/playwright.config.ts --project=<the project> --workers=1 \
  --reporter=list,json,html,./e2e/failure-reporter.ts [--grep <regex>] e2e/<the spec>
```

The project is `--project`'s, `chromium` by default, such as `stub` for a `*.stub.e2e.ts`.
`--grep <regex>` is Playwright's own, a JavaScript regular expression of the rows' titles, and `run.txt` records it as `grep=`.

The pod's environment sets no `CI`, so the configuration gives each row no retry.
`GOTOOLCHAIN` is `local`, and `HOME`, `TMPDIR`, the Go and Bun caches and the tree are on the Job's disk at `/scratch`.
After Playwright the Job prints each row with its status, its errors and every attachment, read from the JSON report, and keeps them as `rows.txt`.

It then writes its report directory as one tarball, with the pod's own credential, which no process's arguments carry: `report.json`, the HTML report, the list reporter's output (`playwright-output.txt`), the test results, `rows.txt`, its whole log (`job.log`) and `run.txt`, which names the tree it ran at, the toolchain, the command and `playwright_status`.
It uploads the tarball whatever happened before, and exits 0 once the upload succeeds, so a failed row does not make the Job run again.
A step that failed before Playwright ran is in `run.txt` as `stopped=<stage>`, and its output is in `job.log`.
Only a failed upload exits non-zero; the Job then starts again from the beginning, as it does after a pod lost with its machine (`backoffLimit: 2`).

The pod runs as uid and gid 1001, the image's `pwuser`, since `initdb` refuses root and a uid with no passwd entry, with 4 CPU requested and 12 allowed, 12Gi of memory, a 19Gi ephemeral disk of `--storage-class`, and a 1Gi `/dev/shm` in memory, since CI runs the image with `--ipc=host`.
A spec of ten rows takes about seven minutes from the Job's start to its end, five of them before Playwright starts, and uses about 5.2G of the disk.
With `--client`, the client's checkout and build took two minutes more and 0.6G more of the disk, measured in one run.

## What it prints

The script waits for the Job's end on the cluster it created the Job on.
A Job that a MultiKueue manager holds in its queue is suspended and has not failed;
once it has started, it ends within its deadline of 5400 s, which the wait gives 900 s more to be recorded.
The script then reads the report with its own credential and prints its object with its generation, `run.txt`, `rows.txt`, one line for each row of the JSON report and Playwright's exit status.
It extracts nothing: it reads four files of the tarball, `run.txt`, `job.log`, `rows.txt` and `report.json`, and the HTML report and the test results stay in the object.
The tarball comes from a pod that runs the code of `--commit`, which may be anyone's, and the script writes it under `$TMPDIR`, which may be a volume that other roles share or a `/tmp` that is memory in a gVisor pod.
A gzip bomb is small to store and large to expand: a 305 KB tarball of one zero-filled file expands to 300 MB.
The script therefore refuses a report larger than its cap of 256 MiB (`report_max_bytes`), stored, served or expanded, and a file of it larger than its bound of 64 MiB, a quarter of the cap (`report_file_max_bytes`): it prints the cap or the file and its bound, and exits 2.
The cap is about fifty times the largest report measured (a failing run's with its test results, 2.2 MB stored and 5.0 MB expanded).
The tarball is held to the cap and each of the four files to a quarter of it, each read through `head -c` one byte past its bound to tell one that is too long, and a tarball longer than the cap is refused before any file is read;
the tarball and the files lie side by side in the script's scratch directory, so the report takes at most twice the cap, and one byte, of that shared space.
The script reads the object's metadata first and refuses a `size` above the cap;
it downloads that same generation through `head -c` one byte past the cap, and refuses a download longer than the cap, as served;
it reads the gzip stream, expanded, through `head -c` one byte past the cap into no file, and refuses one that expands past the cap;
and it writes each of the four files through `tar -xzOf <tarball> ./<name>`, cut by `head -c` one byte past its bound, into a file of its own, and refuses one longer than its bound rather than cut it short.
`tar -O` writes only the data of the regular members that the name matches, every copy of it and every member under a directory of that name, and `head` counts their total.
A name for which `tar` exits non-zero makes no file, and a report with no `run.txt`, or an empty one, is a report that could not be read.
A row passed where Playwright's outcome for it is `expected`.
For the report of a negative-control run the lines read:

```text
FAIL [chromium] autolink-backslash.e2e.ts:212 paragraph https://x.y/a\: getMarkdown() reads back as the link and saves byte for byte (outcome unexpected, last result failed)
PASS [chromium] autolink-backslash.e2e.ts:212 paragraph https://x.y/a: getMarkdown() reads back as the link and saves byte for byte (outcome expected, last result passed)
…
rows: 10, passed: 4
PLAYWRIGHT EXIT STATUS: 1
```

| Exit status | When |
| --- | --- |
| 0 | Playwright exited 0 and every row of its report passed. |
| 1 | Playwright exited 1 with a row in its report, or it exited 0 with a row that did not pass (a skipped one). |
| 2 | The harness could not run, and nothing is proved: a usage error, a missing input, no Kubernetes credential or one that may not delete the Job, a namespace that refuses the Job, a report that could not be read, a report larger than its cap, stored, served or expanded, a file of the report larger than its bound, a Job that stopped before Playwright ran, whose last 100 lines of log it prints, or a report that holds no row, whatever Playwright exited with, such as a spec its project ignores (a `*.stub.e2e.ts` under `chromium`), a `--grep` that matches no row, or a spec that fails to load. |
| 3 | The Job reached no report inside its deadline, and nothing is proved. |
| other | Playwright's own exit status, passed on. |

The `PLAYWRIGHT EXIT STATUS` line tells Playwright's own status apart from the script's.
On every exit the script deletes the Job, by its name, or by its label `dispatch-spec-run=<run>` where it never read the create's answer.
A delete that fails turns a run that passed into exit 2, so the script creates no Job where `kubectl -n <namespace> auth can-i delete jobs` does not answer `yes`, and exits 2 at once.

## A negative control

With `--expect-fail <regex>` the run is a negative control, and the script reads its verdict from the JSON report, never from what a reporter printed, through `lib/dispatch-spec-job-verdict.jq`, which jq runs in the pod that runs the script.
The regular expression is jq's (`test`, Oniguruma), and the script refuses one that jq does not read before it creates anything.
The control holds, and the script exits 0, only when all of these hold:

- Playwright exited 1, and the report holds at least one failed row;

- the last result of each failed row ended `failed`, so a row that timed out or was interrupted after a soft assertion (`expect.soft`) failed holds no control, whatever that soft assertion said;

- the first error of that result is an assertion whose message's first line the regular expression matches;

- where that assertion is of a locator or a page (`expect(locator)…`, `expect(page)…`), it waited out its timeout and ended on no error: its message holds a `Timeout: <n>ms` line after the matcher's line, and no `Error: ` line after it;

- and no row was interrupted, skipped, flaky or not run.

A row that passed does not count against it.
An assertion's message opens with the matcher's line, `expect(<receiver>)…`, after `Error: `, or, where the assertion names a message of its own, with `Error: <that message>`, a blank line and the matcher's line;
`expect.poll(…, { message })` puts that message in front twice, so it may stand again, alone, between them, and nothing else may;
a test timeout, a fixture or a hook that throws, a thrown error, or an assertion before the one the regular expression names, such as a setup's `toBeVisible`, holds no control.
An assertion of a locator or a page retries until its timeout, and Playwright reports an error that ends the wait as that assertion failing, with the same first lines: a crashed or closed page, or a box never found.
It writes `Timeout:` only where the wait ran out, and the error as an `Error: ` line after the matcher's line (`Error: Page crashed`, `Error: element(s) not found`), so the condition on an assertion of a locator or a page holds none of these as a control.
An assertion of a value (`expect(received)…`) waits for nothing, and needs no `Timeout:` line.
The script reads the message without its CSI sequences and without any other control character but a tab and a line feed.
Otherwise the control does not hold, and the script exits 1, whatever Playwright exited with.
It prints one line for each row, `ok` or `AGAINST`, with why, a line for each condition of the run that fails, and the verdict:

```text
======== the negative control: --expect-fail ^Error: the comment box writes the bullet the newline key adds$
ok      [chromium] textarea-list-tab.e2e.ts:137 comment › bullet list keys: failed first at an assertion the regex matches, having waited out its timeout (Timeout: 15000ms): Error: the comment box writes the bullet the newline key adds
AGAINST [chromium] textarea-list-tab.e2e.ts:160 comment › numbered list keys: failed first at an assertion that ended on an error, not on the value it waited for: Error: Page crashed
AGAINST [chromium] textarea-list-tab.e2e.ts:206 comment › slow list keys: failed first at no assertion: Test timeout of 30000ms exceeded.
the negative control did not hold, so this run exits 1
```

Exit statuses 2 and 3 keep their meanings: a report with no row, a Job that stopped before Playwright ran and a report that could not be read prove nothing either way.

## The command

Run it detached, with `--dry-run` first, as the script's header shows.
Before the merge, at the pull request's head merged with the tip of `main`:

```sh
bash scripts/e2e/dispatch-spec-job.sh \
  --image ghcr.io/cybermonklabs/legion/ci@sha256:<digest> \
  --commit <head> --merge-main --spec packages/dispatch/e2e/<file>.e2e.ts \
  --namespace <namespace> --kubeconfig <kubeconfig of the cluster that takes the Job> \
  --node-selector <key=value> --storage-class <class> \
  --label owner=<login> --label project=<key> \
  --label <key=value> … --annotation <key=value> … \
  --out gs://<bucket>/<prefix>
```

After the merge, the same command from a checkout of the merge commit, with `--commit <the merge commit>` and no `--merge-main`.
The negative control passes `--base <the merge base>` in place of `--merge-main`: the rows the change makes pass are expected to fail there, and the script exits 1.
The negative control of the client alone keeps `--merge-main` and adds `--client <a commit before the change>`, `--grep` naming the rows the change makes pass and `--expect-fail` the first line of the assertion each of them fails at under that client: the script exits 0 where the control held.
