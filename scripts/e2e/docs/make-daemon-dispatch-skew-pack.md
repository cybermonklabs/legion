# make-daemon-dispatch-skew-pack.sh

Make a Git pack of one commit and its tree, without history, for [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md).

```sh
scripts/e2e/make-daemon-dispatch-skew-pack.sh <clone> <commit> <new-pack-file>
```

`<clone>` is a Git repository that holds the commit and its whole tree, and `<commit>` is any name of the commit that `git rev-parse` resolves there.
The pack holds the commit, its root tree and every tree and blob below that tree.
It leaves out gitlinks, the commits that submodule entries name, and every ancestor of the commit.
`git pack-objects` writes it in one thread (`pack.threads=1`) and reuses no delta or object of the clone's packs, so it computes every delta again, with at most 64 MiB of memory for its delta window.

The script writes the pack to a temporary file beside `<new-pack-file>`, then makes `<new-pack-file>` a hard link to it with `ln -T`, and removes the temporary name at exit.
So an existing file or directory at `<new-pack-file>` fails the command and stays as it was.
The script prints the commit ID, its root tree ID and `<new-pack-file>` on one line.
A wrong number of arguments prints the usage and exits 2.

[`fetch-daemon-dispatch-skew-pack.sh`](fetch-daemon-dispatch-skew-pack.md) runs it in the `SkewPack` action of each pack of the [skew Bazel test](daemon-dispatch-skew.md#the-bazel-test).
[The import's regression test](import-daemon-dispatch-skew-pack.md#regression-test) also covers this script.
