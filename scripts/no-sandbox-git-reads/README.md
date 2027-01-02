# Check for sandbox inspection

Run `bash scripts/no-sandbox-git-reads/check.sh` in a Git checkout.
It checks tracked files and unignored new files in `packages/`, `docs/`, `deploy/`, `scripts/` and `.github/`.
It reports retired operations, records, wire messages and paths, along with direct Git and Jujutsu process starts in the daemon, listener and plugins.
The scan skips its own files, which contain the search terms and controls.

Each row of `allow.txt` gives a repository-relative path, the exact match printed by the check, and a reason, separated by tabs.
A specific historical file can use `*` in the match column to preserve all its historical entries.
The check fails on an unexpected match or an unused exception.

Run `bash scripts/no-sandbox-git-reads/check.sh --self-test` to exercise the scanner on a scratch checkout.
The controls cover daemon and plugin subprocess calls, changes to Bun spawn options, retired records and paths, a symbolic link target, a provisioning command, and an unused exception.
The scanner uses text patterns, so arbitrary command construction and binary contents are outside its coverage.
The Kubernetes driver exercises the messages a running daemon sends to its workers.

`bazel test //scripts/no-sandbox-git-reads:no_sandbox_git_reads_test` runs the scan and controls from the declared runfiles without a Git index.
Bazel supplies pinned Python and the files in the five scan roots from `//:tree`.
