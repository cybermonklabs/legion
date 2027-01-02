# Check for sandbox inspection

Run `bash scripts/no-sandbox-git-reads/check.sh` in a Git checkout.
The checkout uses Bun and the TypeScript compiler from its installed workspace dependencies.
It checks tracked files and unignored new files in `packages/`, `docs/`, `deploy/`, `scripts/` and `.github/`.
It reports retired operations, records, wire messages and paths, along with direct Git and Jujutsu process starts in the daemon, listener and plugins.
The scan skips its own files, which contain the search terms and controls.

Each row of `allow.txt` gives a repository-relative path, a match key, its occurrence count, and a reason, separated by tabs.
Retired text uses the exact term as its key.
Commands use the executable name and subcommand, such as `git rev-parse`.
The key also keeps explicit repository selectors such as Git's `-C` or Jujutsu's `--repository`, and JavaScript's `cwd` option.
`--git-dir`, `--work-tree`, and Jujutsu's repository options use the same key for separate and attached values.
Calls that pass the subcommand in a variable use `<dynamic>` in its place.
Repository paths assembled by concatenating runtime values use `<dynamic>` as the option value.
The scan prints the source call for each occurrence and reports a stale row when the file contains fewer occurrences of its key than the row lists.

Run `bash scripts/no-sandbox-git-reads/check.sh --self-test` to exercise the scanner on a scratch checkout.
The controls allow a Go context variable refactor, shadowed JavaScript callbacks, and equivalent spellings of a repository option.
They reject added or duplicate commands, nested Go contexts, changes to repository or working-directory options, Node child-process launches, and calls to the retired branch-head helper.
They also exercise stale counts and source link targets.
The Go matcher reads executable literals and names such as `gitBin` in direct `exec.Command` and `exec.CommandContext` calls, including nested context expressions.
The JavaScript matcher reads `spawn` and `spawnSync`, and uses the TypeScript compiler to resolve Node child-process imports and promisified bindings in their lexical scope.
For `exec` and `execSync`, it reads Git or Jujutsu at the start of a literal shell command.
Executables resolved through other names, such as `const vcs = "git"` followed by `exec.Command(vcs, "status")`, and binary file contents fall outside the scan.
The Kubernetes driver exercises the messages a running daemon sends to its workers.

`bazel test //scripts/no-sandbox-git-reads:no_sandbox_git_reads_test` runs the scan and controls using pinned Python, Bun, and TypeScript, and the five scan roots declared from `//:tree`.
Bazel reads the literal targets of source links from the Git index and passes them as test data.
At test time the scanner reads the runfiles and link targets without access to the index.
