# Merge bot rehearsal files (INFRA-7964)

`scripts/e2e/merge-bot-rehearsals/spike-setup.sh` in cybermonklabs/legion puts these files on this repository's main.

- `.github/workflows/ci.yaml`: the merge bot's tester. One job, `ci`, with the step `Build and test`, on pull requests to main and on pushes to `automation/merge-bot/**` (the bot's staging branches). A failed run uploads bazel's event stream as the artifact `bazel-bep`.
- `tests/ci.sh`: runs `bazel test //...` with the base stamps Dispatch reads.
- `tests/BUILD.bazel`, `tests/planted_failure_absent.sh`: the test fails when the tested tree holds a file `tests/planted/<run id>/FAIL`. A rehearsal member adds that file to plant a failure.
- `MODULE.bazel`, `.bazelversion`: the Bazel workspace (Bazel 7.4.1 through the runner's bazelisk).
