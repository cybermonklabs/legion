# make-daemon-dispatch-skew-repo.sh

Prepare the two pinned commits of the live skew test in a build action, so that no test imports a pack or checks out a commit.
`//scripts/skew-live:skew-repo`, a `skew_repo` of `bazel/skew_build.bzl`, runs it in one action of mnemonic `SkewRepo`, with the packs of `daemon-pack` and `dispatch-pack`.

```sh
scripts/e2e/make-daemon-dispatch-skew-repo.sh <git> <import> <daemon-pack> <daemon-commit> <daemon-tree> \
  <dispatch-pack> <dispatch-commit> <dispatch-tree> <output-directory>
```

Each commit and tree is a full 40-digit SHA-1 ID.
The script clears each variable that `git rev-parse --local-env-vars` names, sets `GIT_NO_LAZY_FETCH` and `GIT_NO_REPLACE_OBJECTS`, reads no system or global Git configuration, and sets `umask 022`.
In a scratch repository it imports both packs with [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md), which checks each commit, its root tree, every object of it and no other object.
It checks out each commit into its own output directory with `git read-tree` into a scratch index and `git checkout-index --all`, so the checkout has no `.git` file.
Each checkout must hold one file or link for each file and link that `git ls-tree -r` lists for the commit.
It copies the scratch repository's objects and its `shallow` file, and checks that a new repository that borrows those objects gives each commit its root tree and lacks no object of it.

In `<output-directory>` it writes:

- `objects/`, the objects of both commits;

- `shallow`, the shallow commits of the scratch repository;

- `daemon_tree/` and `dispatch_tree/`, the two checkouts;

- `record`, a line `skew repo` and then `<daemon|dispatch> commit <commit> tree <tree> files <n>` for each commit, where `<n>` counts its files and links.

Each of `objects/`, `daemon_tree/` and `dispatch_tree/` must be an empty directory or absent before the run.
A failed check prints `make-daemon-dispatch-skew-repo:` and the reason, exits 1, leaves those three directories empty, and leaves no other output and no work directory.
[`daemon-dispatch-skew-live.sh`](daemon-dispatch-skew-live.md#the-two-arms) borrows the objects and checks the record, and [the skew script](daemon-dispatch-skew.md#the-prebuilt-form) reads each checkout in place.

## Regression test

`//scripts:daemon_dispatch_skew_packs_test` runs the script twice on two fixture packs: a commit with one file, and a commit with an executable file, a link and a file in a directory.
It checks the record, that the two runs give the same record, `shallow` file and checkouts, and that the script leaves no work directory.
It checks with `diff -r` that the second checkout holds the files of its commit, and that it has the same names, types, modes, link target and file contents as a checkout by Git.
It checks that the script refuses a wrong root tree, and that a copy of it that deletes the links of its checkout fails its own count of files and links, each with no output and empty directories.
