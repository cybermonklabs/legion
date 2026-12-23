# lib/copy-checkout.sh

`copy_checkout SOURCE DESTINATION` copies a Git checkout's working files into an existing scratch directory.
It keeps tracked files with their current edits, untracked files Git does not ignore, and symbolic links, including dangling ones.
It skips paths missing from the working tree and untracked paths Git ignores.

Source the helper from a Bash script with `pipefail` enabled so a failed Git listing or archive fails the copy.
The caller owns the scratch directory, patch application and any dependency installation.

[`copy-checkout.test.ts`](../../lib/copy-checkout.test.ts) tests the copy against a scratch Git checkout with edits, a deletion, ignored and untracked files, and a dangling link.
