# daemon-dispatch-skew-pack-module-files.sh

Write the Go module files of the one commit in a skew pack, so that each pack's build reads the modules its own commit pins.
[`fetch-daemon-dispatch-skew-pack.sh`](fetch-daemon-dispatch-skew-pack.md), in the `SkewPack` action of each pack of `//scripts/skew-live:daemon_dispatch_skew_live_test`, runs it with the commit and root tree that `scripts/skew-live/BUILD.bazel` pins for the pack, the declared `git` and the Go SDK of `rules_go`'s toolchain:

```sh
scripts/e2e/daemon-dispatch-skew-pack-module-files.sh <pack> <commit> <tree> <output-directory> <go> <import-daemon-dispatch-skew-pack.sh>
```

`<commit>` and `<tree>` must be 40 hexadecimal digits each, and `<output-directory>` must not exist.
`<go>` must be an absolute path to an executable file named `go`, such as the SDK's `bin/go` that the rule passes; the script runs that file with `exec` in its own pipeline stage, so it never runs a shell builtin or a `go` that `PATH` finds, and any other value fails before the script reads the pack.
The script clears each variable that `git rev-parse --local-env-vars` names, sets `GIT_NO_LAZY_FETCH` and `GIT_NO_REPLACE_OBJECTS`, and reads no system or global Git configuration, as [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md) does.
It indexes the pack in a new bare repository under `TMPDIR`, which it removes at exit, and requires exactly one commit there, `<commit>`.
Before it reads a file, it runs [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md) on the pack with `<commit>` and `<tree>`, in a scratch repository, so a pack whose commit has another root tree, or that lacks an object of the commit or holds another object, fails before any download.
It writes these files of that commit at their paths under `<output-directory>`:

- `go.work`, which it requires, and `go.work.sum`, when the commit has one;

- for each directory that `go.work` uses, as `<go> work edit -json` reads it, that directory's `go.mod`, which it requires, and its `go.sum`, when the commit has one.

These are the files that `//:go_work` names on main, so a `go.mod` outside the workspace, such as a fixture under `testdata`, is not among them.
A `use` path that is absolute, leaves the tree, or holds a `\` or a `"` fails.
The script prints `<commit> <tree>`, and the fetch script fails unless that is the pin it passed.
A failure prints `skew pack modules:` and the reason, and exits 1.

The fetch script then downloads the modules they name with `bazel/go/module-proxy.sh` in its workspace mode and archives them as the pack's `files.tar`, which each [`SkewGoBuild`](daemon-dispatch-skew-build.md) action unpacks as a `GOPROXY=file://` tree.
go checks each download against the commit's `go.sum` and `go.work.sum` files, and module-proxy.sh fails on a zip that those files do not pin.
So each module zip in the tree is one that the commit pins, with the bytes it pins.
A `.mod` file that those files do not pin, go checks against the public checksum database during the fetch, and the tree keeps it.
The fetch script writes `<commit> <tree>` to the pack's `commit` file, and [the build script](daemon-dispatch-skew-build.md) checks it against the commit and tree it imports from the same pack.
The pack stays as staged:
the build actions and the launcher read it, and the import checks its bytes.

## Regression test

`//scripts:daemon_dispatch_skew_packs_test` runs the script and module-proxy.sh with the real Go SDK and no network.
It makes a local stand-in for the module proxy with two versions of a module, `v1.1.0` and `v1.2.0`, and a main-like tree that holds only `v1.1.0`.
Its fixture commit has a `go.work` that uses `./app`, whose `go.mod` requires `v1.2.0`, and a `testdata/x/go.mod` that needs go 1.99, which any download in it would fail on.
It packs the commit with [`make-daemon-dispatch-skew-pack.sh`](make-daemon-dispatch-skew-pack.md) and checks:

- that the script prints the commit and its tree, and writes `go.work`, `go.work.sum`, `app/go.mod` and `app/go.sum`, and no `testdata` file and no source file;

- that module-proxy.sh, with a `go` that reads the stand-in proxy, makes a tree with `v1.2.0` and without `v1.1.0`;

- that the imported commit builds with `GOPROXY` set to the main-like tree and then the pack's tree, two trees as the launcher sets them, and `GOFLAGS=-mod=readonly`;

- that the same build fails with the main-like tree alone, with `example.com/skewdep/@v/v1.2.0.mod: no such file or directory`, the form of the pass arm's failure when main's tree lacked a version that a pack pins;

- that module-proxy.sh refuses a second commit whose `app/go.sum` holds a wrong hash for `v1.2.0`, with `app/go.sum:1: go refused this pin of example.com/skewdep v1.2.0: its download does not match`;

- that the script refuses a commit with no `go.work`, a pack of two commits, a pack that lacks a blob of its commit, a complete pack of another commit than `<commit>`, and the fixture commit with another `<tree>`, and writes no file for the last three.

- that the script refuses `source`, `go`, an executable file named `not-go` and an absent `.../bin/go` as `<go>`, before it looks for the pack, and writes no file.
