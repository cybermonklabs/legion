# Check for sandbox inspection

Run `bash scripts/no-sandbox-git-reads/check.sh` in a Git checkout.
It checks tracked files and unignored new files in `packages/`, `docs/`, `deploy/`, `scripts/` and `.github/`.
It reports retired operations, records, wire messages and paths, along with direct Git and Jujutsu process starts in the daemon, listener and plugins.
The scan skips its own files, which contain the search terms and controls.

Each row of `allow.txt` gives a repository-relative path, an exact match printed by the check, its occurrence count, and a reason, separated by tabs.
The scan reports each additional occurrence at its source line and reports a stale row when a file has fewer occurrences than the row lists.

Run `bash scripts/no-sandbox-git-reads/check.sh --self-test` to exercise the scanner on a scratch checkout.
The controls include a Git status call added to a scratch copy of the historical upgrade test, a repeated allowed command, a stale count, Bun spawn options, and source links.
The Go matcher reads executable literals and names such as `gitBin` in direct `exec.Command` and `exec.CommandContext` calls, including nested context expressions.
Executables resolved through other names, such as `const vcs = "git"` followed by `exec.Command(vcs, "status")`, and binary file contents fall outside the scan.
The Kubernetes driver exercises the messages a running daemon sends to its workers.

`bazel test //scripts/no-sandbox-git-reads:no_sandbox_git_reads_test` runs the scan and controls using pinned Python and the five scan roots declared from `//:tree`.
Bazel reads the literal targets of source links from the Git index and passes them as test data.
At test time the scanner reads the runfiles and link targets without access to the index.
