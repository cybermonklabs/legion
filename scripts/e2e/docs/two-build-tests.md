# two-build-tests.sh

Runs every test of `packages/envoy/cmd/dispatch` behind the build tag `twobuild` beside a build of the release before.
`TWO_BUILDS_PREVIOUS` names that release's commit.

Tools: `go`, `bun`, `git`, `psql`, `python3`, `sha256sum`, `tar`.
Cases: `ran`.
