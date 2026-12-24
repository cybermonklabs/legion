# Check for sandbox inspection

Run `bash scripts/no-sandbox-git-reads/check.sh` from this Git checkout.
The check lists matches in `packages/`, `docs/`, `deploy/`, `scripts/` and `.github/`, including changes not yet staged.
It reports each old operation, record, wire message or guide it finds, along with Git and Jujutsu process starts in the daemon, listener and plugins.
A match fails the check unless `allow.txt` identifies it and says why it is not daemon inspection of a worker sandbox.

An exception contains the exact repository-relative file path, the match printed by the check and a reason, separated by tabs.
Use `*` in the match column only for a specific historical file whose old entries must remain readable.
A directory is not an exception.

The check reads source text and path names, not arbitrary command construction or binary assets.
It detects direct command calls and the executable identifiers used around them.
It skips its own files because they necessarily name the removed operations and the control inputs.
Run the separate Kubernetes driver to check what a running daemon sends to its workers.

Run `bash scripts/no-sandbox-git-reads/check.sh --self-test` to exercise the same scan on a scratch checkout.
It must find a sandbox Git status read, a removed record, and the removed command and guide.
It also checks a multiline invocation in Go and a plugin, and a permitted provisioning command.
