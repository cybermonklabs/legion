# dispatch-browser-rows-job.sh

- `dispatch-browser-rows-job.sh`

  Dispatch's browser rows, run as one Kubernetes Job on the worker image the caller names by digest, under the rules of `docs/kubernetes.md`, "Running a workload in the cluster from a role".
  The list-key checks of the textareas use it: `c-tab-each-box` and `c-list-continue` before the merge, and `c-tab-production` after the merge, at the commit that production's `/healthz` names.
  The Job fetches `--commit` without blobs from the public `--repo`, `cybermonklabs/legion` by default.
  Where `--merge-with` names a second commit, such as the base branch's tip, the Job deepens the history until the two share an ancestor and merges that commit in.
  It prints the tested commit and its tree.
  It builds Dispatch's contracts, its web client and the `dispatch-e2e` server from that tree.
  With `--control-commit`, it also builds that commit's web client for the negative-control rows.
  It starts its own PostgreSQL, preloading `pg_textsearch` where the image ships it, as Dispatch's migrations create that extension; without it, a `POSTGRES` line warns that such a commit's rows fail.
  It installs Playwright's Chromium and runs each row of the row list, one spec file at a time with `--workers=1` and `--retries=0`, each on a database of its own.
  A row of `expect: pass` holds when Playwright exits 0 with a test passed and none failed.
  A row of `expect: fail`, a negative control served the control client, names a grep and holds only when Playwright exits 1 with a test failed, each failed test's report naming an assertion (`expect(`), and none interrupted or unrun, never on `No tests found` or a fixture or hook that throws.
  The default row list is the reviewed rows of `c-tab-each-box` and `c-list-continue`, and `--print-rows` prints it; `--rows <file>` gives another, as a JSON array of `{label, spec, project, grep, client, expect}`.
  The program the Job runs is `lib/dispatch-browser-rows-job.py`, which the harness writes into the Job's command, since a Job holds no checkout to read it from, so the two files are one recipe and neither is changed without the other.
  The Job writes `results.json` after every step, and `logs.tar.gz` with every step's log at its end, to `<bucket>/<object prefix>/<job>/`, because a MultiKueue worker deletes the Job's pod and its log once the Job ends.
  The harness waits for `results.json` to say `complete`, reads both objects into `--out`, prints each row's exit status, expectation, Playwright totals and failed tests, and exits 0 when every row held, 1 when one did not, 2 when nothing is proved, and 3 when the Job reached no verdict inside its deadline: it failed with the reason `DeadlineExceeded`, or the wait ran out.
  A verdict counts only when `results.json` names no `failure` and exit 0, `logs.tar.gz` matches its `artifact.sha256`, and its commit, `merge_with` and rows are the harness's own; else it exits 2.
  An `EXIT` trap set before the create, as in `pack-memory-job.sh`, deletes the Job on every exit that read no complete `results.json`, by its name or by its `dispatch-browser-rows-run` label.
  `DISPATCH_BROWSER_ROWS_POLL_SECONDS` sets the wait's poll (30 s by default), and the harness reads Cloud Storage at `STORAGE_EMULATOR_HOST`, with no credential, where `lib/dispatch-browser-rows-job.test.ts` sets it; the Job is given no such variable and writes to `https://storage.googleapis.com`.
  Needs a pod whose projected credential may create a Job, or a kubeconfig that may (`--kubeconfig`, a MultiKueue manager's included), python3, kubectl and setsid, a Google identity on both sides that writes (the Job's pod) and reads (the caller's pod) the bucket, the worker image by digest (`--image`), and the deployment's bucket, object prefix, namespace, compute class, labels and annotations (`--bucket`, `--object-prefix`, `--namespace`, `--node-selector`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
  `--dry-run` renders the manifest, validates it with `kubectl` (the namespace's admission where the credential may create a Job, else `kubectl`'s schema) without setsid, creates nothing, and exits.
  Legion pod only
