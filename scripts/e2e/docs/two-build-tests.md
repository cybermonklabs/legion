# two-build-tests.sh

Runs the tests of `packages/envoy/cmd/dispatch` behind the build tag `twobuild` beside a build of the release before.
`TWO_BUILDS_PREVIOUS` names that release's commit.
`TWO_BUILDS_ONLY` names the tests to run, with commas between them. Without it every one runs.

Tools: `go`, `bun`, `git`, `psql`, `python3`, `sha256sum`, `tar`.
Cases: `ran`.
