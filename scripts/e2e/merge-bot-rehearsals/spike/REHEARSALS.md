# Merge bot rehearsal files (INFRA-7964)

`scripts/e2e/merge-bot-rehearsals/spike-setup.sh` in cybermonklabs/legion puts these files on this repository's main.

- `.github/workflows/ci.yaml`: the merge bot's tester. One job, `ci`, with the step `Build and test`, on pull requests to main and on pushes to `automation/merge-bot/**` (the bot's staging branches). A failed run uploads bazel's event stream as the artifact `bazel-bep`.
- `tests/ci.sh`: runs `bazel test //...` with the base stamps Dispatch reads. On a push to a test branch it gives the tests `CI_TEST_BRANCH=1` and `CI_RUN_ATTEMPT`, GitHub's try number of the run; on a pull request `CI_TEST_BRANCH=0`.
- `tests/BUILD.bazel`, `tests/planted_failure_absent.sh`: the test fails when the tested tree holds a planted file under `tests/planted/<run id>/`. A rehearsal member adds that file to plant a failure. `FAIL` fails on every run. `fail-on-test-branch` fails on every try on a test branch and passes on a pull request. `fail-once` fails on the first try on a test branch and passes on a rerun and on a pull request.
- `MODULE.bazel`, `.bazelversion`: the Bazel workspace (Bazel 7.4.1 through the runner's bazelisk).
