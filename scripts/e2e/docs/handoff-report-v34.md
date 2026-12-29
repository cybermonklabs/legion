# Published v34.1.0 against current Dispatch

`TestV34LegacyHandoffWorksAgainstNewDispatchLive` runs the published Legion daemon and worker shim with the Oh My Pi plugins packed from the same release's source, against a scratch Dispatch built from the checkout under test.
The released implementer calls `legion handoff_complete` through its daemon: Dispatch records one legacy handoff for the implementer's registered session, the same pane finishes, and the released daemon starts one real tester turn.
A refused driver request to the direct report route first proves the Dispatch access log can see a report PUT on the tested issue.
The old daemon and pane must make no such PUT.
This check does not stop the daemon or pair it with a newer plugin.

## Prepare and run

Use a clean, committed checkout of the candidate in the existing off-box two-tree proof environment, on Linux amd64.
Set `CANDIDATE_COMMIT` and `CANDIDATE_TREE` from the independently recorded candidate build, not from the proof checkout.
Set `LEGION_OMP_PATH` and `LEGION_TEST_PG_DSN` as for [the two-tree proof](late-completion.md#explicit-server-and-plugin-trees).
The latter names isolated loopback PostgreSQL; the proof creates separate daemon and Dispatch databases, and never uses the shared sessions database.
The runtime needs tmux, jj, Git, Bun and the GitHub command-line tool (`gh`).
The model, GitHub API and Envoy listener are stand-ins; the daemon, pane, shim, Dispatch, PostgreSQL and NATS are real.

From that checkout's root, after installing its dependencies:

```bash
set -euo pipefail
root=$PWD
out=$(mktemp -d "${TMPDIR:-/tmp}/legion-v34-handoff.XXXXXXXX")
release=legion-v34.1.0
archive=legion-linux-amd64.tar.gz
curl -fL "https://github.com/cybermonklabs/legion/releases/download/$release/$archive" -o "$out/$archive"
(cd "$out" && gh attestation download "$archive" --repo cybermonklabs/legion && gh attestation trusted-root >trusted_root.jsonl)

export LEGION_E2E_REPO_ROOT="$root"
export TWO_TREE_EXPECT_SERVER_COMMIT=6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865
export TWO_TREE_EXPECT_SERVER_TREE=60d69bceeb87b719c7974917acf60bf62518b3a8
export TWO_TREE_EXPECT_CLIENT_COMMIT="$CANDIDATE_COMMIT" TWO_TREE_EXPECT_CLIENT_TREE="$CANDIDATE_TREE"
. "$root/scripts/e2e/lib/two-tree-completion.sh"
LEGION_E2E_TWO_TREE_INPUT=$(two_tree_prepare "$root" "$release" '' omp "$out")
export LEGION_E2E_TWO_TREE_INPUT
stamp=$(jq -er '.client.stamp' "$LEGION_E2E_TWO_TREE_INPUT")
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'v34 legacy handoff' handoff-report-v34 TestV34LegacyHandoffWorksAgainstNewDispatchLive \
  "$out" 30m '' "$stamp"
```

The driver holds the downloaded archive to the [release's published SHA-256](https://api.github.com/repos/cybermonklabs/legion/releases/tags/legion-v34.1.0).
It verifies the signing certificate against the production `release.yaml` workflow on `refs/heads/main`, the exact source commit, and a GitHub-hosted runner.
The source build that `two_tree_prepare` makes provides the native store seed, plugin source and independent contract map, not the daemon or shim executable that runs.
The test extracts the executable from the verified release archive and compares its reported release, commit and contract map with that pinned source.
The two-tree fixture checks the live daemon and shim executable digests and the launch-selected plugin files and registration contracts.

A passing run must print the named test's `--- PASS` line; a skip or no match is not a pass.
In the printed evidence directory, `release-provenance.json` holds the verified certificate result, `legacy-handoff-compatibility.json` holds the runtime identities, legacy handoff, projected steps and request-count control, and `proof.log`, `daemon.log`, and `dispatch.log` are the process transcripts.
