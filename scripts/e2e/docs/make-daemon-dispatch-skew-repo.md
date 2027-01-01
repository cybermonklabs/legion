# make-daemon-dispatch-skew-repo.sh

Prepare the two pinned commits of the live skew test in a build action, so that no test imports a pack or checks out a commit.
`//scripts/skew-live:skew-repo`, a `skew_repo` of `bazel/skew_build.bzl`, runs it in one action of mnemonic `SkewRepo`, with the packs of `daemon-pack` and `dispatch-pack`.

```sh
scripts/e2e/make-daemon-dispatch-skew-repo.sh <git> <tar> <import> <daemon-pack> <daemon-commit> <daemon-tree> \
  <dispatch-pack> <dispatch-commit> <dispatch-tree> <output-directory>
```

Each commit and tree is a full 40-digit SHA-1 ID.
The script clears each variable that `git rev-parse --local-env-vars` names, sets `GIT_NO_LAZY_FETCH` and `GIT_NO_REPLACE_OBJECTS`, reads no system or global Git configuration, and sets `umask 022`.
In a scratch repository it imports both packs with [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md), which checks each commit, its root tree, every object of it and no other object.
It checks out each commit with `git worktree add --detach`, as the skew script does, and archives the checkout, without its `.git` file, as a tar of sorted names with time 0, owner 0 and group 0.
Each archive must hold one entry that is not a directory for each file and link that `git ls-tree -r` lists for the commit.
It copies the scratch repository's objects and its `shallow` file, and checks that a new repository that borrows those objects gives each commit its root tree and lacks no object of it.

In `<output-directory>` it writes:

- `objects/`, the objects of both commits, which must be an empty directory or absent before the run;

- `shallow`, the shallow commits of the scratch repository;

- `daemon.tar` and `dispatch.tar`, the two checkouts;

- `record`, a line `skew repo` and then `<daemon|dispatch> commit <commit> tree <tree> files <n>` for each commit, where `<n>` counts its files and links.

A failed check prints `make-daemon-dispatch-skew-repo:` and the reason, exits 1, and leaves no output and no work directory.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md#the-two-arms) borrows the objects and checks the record, and [the skew script](daemon-dispatch-skew.md#the-prebuilt-form) unpacks each tar into its worktree.

## Regression test

`//scripts:daemon_dispatch_skew_packs_test` runs the script twice on two fixture packs: a commit with one file, and a commit with an executable file, a link and a file in a directory.
It checks the record, that the two runs give the same archives, record and `shallow` file, and that the script leaves no work directory.
It unpacks the second archive with `umask 022` and checks that it holds the checkout of its commit, with the same names, types, modes, link target and file contents, each entry with owner `0/0` and time 0.
It checks that the script refuses a wrong root tree, and that a copy of it that archives files alone fails its own count of files and links, each with no output.
