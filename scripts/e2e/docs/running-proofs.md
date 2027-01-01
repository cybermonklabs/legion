# Running end-to-end proofs

## Named Go tests

Use the [daemon Go build Job](daemon-go-job.md) for a named test on the build cluster:

```sh
TMPDIR=/path/to/scratch scripts/e2e/daemon-go-job.sh --ref HEAD \
  --step 'packages/daemon:./internal/execfile:TestAScriptWrittenBesideForksAlwaysRuns' \
  --out /path/to/evidence
```

The `ci` job on GitHub pull requests runs affected small Bazel tests.
Separately, the merge bot runs `bazel test //...` and publishes `legion/full-suite` for the exact tree it tested.
See [which tests a CI job ran](../../../docs/testing/which-tests-a-ci-job-ran.md) for its results.

## Proof scripts

Run a proof from the repository root with the prerequisites in its guide.
Some proofs are also Bazel tests, which run the script whole on inputs their targets declare: [`lib/proofs.bzl`](lib/proofs.md#libproofsbzl) lists them.
For example, `bazel test //scripts:pane_environment_tmux_test` runs `pane-environment-tmux.sh`.
Use a Linux VM for a proof that requires a privileged Docker daemon.
Do not use a Legion issue pod for those proofs.

Keep each proof's transcript and evidence directory.
Do not publish credentials, private source or private test data with the evidence.
