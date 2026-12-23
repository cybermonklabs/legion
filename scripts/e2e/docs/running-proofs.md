# Running end-to-end proofs

## Named Go tests

Use the [daemon Go build Job](daemon-go-job.md) for a named test on the build cluster:

```sh
scripts/e2e/daemon-go-job.sh --ref HEAD \
  --step 'packages/daemon:./internal/execfile:TestAScriptWrittenBesideForksAlwaysRuns' \
  --out /path/to/evidence
```

The `ci` job on GitHub pull requests runs affected small Bazel tests.
Separately, the deployment runs `bazel test //...` and posts the `legion/full-suite` commit status.
See [which tests a CI job ran](../../../docs/testing/which-tests-a-ci-job-ran.md) for its results.

## Proof scripts

Run a proof from the repository root with the prerequisites in its guide.
Use a Linux VM for a proof that requires native `ptrace`, seccomp user notification or a privileged Docker daemon.
Do not use a Legion issue pod for those proofs.

For example, run the pre-push recorder control on a native Ubuntu 24.04 host:

```sh
bash scripts/e2e/prepush-strace-control.sh
```

The script prints its evidence directory.
Keep its transcript and each control's result.
Do not publish credentials, private source or private test data with the evidence.
