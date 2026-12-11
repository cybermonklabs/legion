# dispatch-browser-rows-job.sh

- `dispatch-browser-rows-job.sh`

  Dispatch's browser rows, run as one Kubernetes Job on the worker image the caller names by digest, under the rules of `docs/kubernetes.md`, "Running a workload in the cluster from a role".
  The list-key checks of the textareas use it: `c-tab-each-box` and `c-list-continue` before the merge, and `c-tab-production` after the merge, at the commit that production's `/healthz` names.
  The Job fetches `--commit` from the public repository `--repo` (`cybermonklabs/legion` by default) without its blobs.
  Where `--merge-with` names a second commit, such as the base branch's tip, the Job deepens the history until the two share an ancestor and merges that commit in.
  It prints the tested commit and its tree.
  It builds Dispatch's contracts, its web client and the `dispatch-e2e` server from that tree.
  Where `--control-commit` is given, it also builds that commit's web client, for the rows served as a negative control.
  It starts a PostgreSQL of its own, installs Playwright's Chromium, and runs each row of the row list, one spec file at a time with `--workers=1` and `--retries=0`, each on a database of its own.
  A row holds when Playwright's exit status matches the row's `expect`: `pass` for a row of the tested tree, and `fail` for a negative control served the control client.
  The default row list is the reviewed rows of `c-tab-each-box` and `c-list-continue`, and `--print-rows` prints it; `--rows <file>` gives another, as a JSON array of `{label, spec, project, grep, client, expect}`.
  The program the Job runs is `lib/dispatch-browser-rows-job.py`, which the harness writes into the Job's command, since a Job holds no checkout to read it from, so the two files are one recipe and neither is changed without the other.
  The Job writes `results.json` after every step, and `logs.tar.gz` with every step's log at its end, to `<bucket>/<object prefix>/<job>/`, because a MultiKueue worker deletes the Job's pod and its log once the Job ends.
  The harness waits for `results.json` to say `complete`, reads both objects into `--out`, prints each row's exit status, expectation and Playwright totals, and exits 0 when every row held, 1 when one did not, 2 when nothing is proved, and 3 when the Job reached no verdict inside its deadline.
  Needs a pod whose projected credential may create a Job, or a kubeconfig that may (`--kubeconfig`, a MultiKueue manager's included), python3 and kubectl, a Google identity on both sides that writes (the Job's pod) and reads (the caller's pod) the bucket, the worker image by digest (`--image`), and the deployment's bucket, object prefix, namespace, compute class, labels and annotations (`--bucket`, `--object-prefix`, `--namespace`, `--node-selector`, `--label`, `--annotation`), whose values are in that deployment's own declaration and in no file of this repository.
  `--dry-run` renders the manifest, validates it with `kubectl` (the namespace's admission where the credential may create a Job, else `kubectl`'s own schema), creates nothing, and exits.
  Legion pod only
