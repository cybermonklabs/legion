# fetch-daemon-dispatch-skew-pack.sh

Fetch one pinned commit for `//scripts/skew-live:daemon_dispatch_skew_live_test`, and the Go modules that its own module files pin.
The `SkewPack` action of `skew_pack` (`bazel/skew_build.bzl`) runs it for each of the two pinned commits:

```sh
scripts/e2e/fetch-daemon-dispatch-skew-pack.sh <seconds of one try> <remote> <commit> <tree> <git> <tar> <go> \
  <make-pack> <module-files> <import> <downloader> <pinned> <archiver> <output-directory>
```

It makes a scratch bare repository with no inherited Git repository variables and no system or global Git configuration, and runs `git fetch --depth=1 --no-tags` of the commit's ID from `<remote>`.
Each try has its own limit, and a try that fails or reaches its limit is tried again, at most 3 tries in all, `SKEW_PACK_RETRY_WAIT` seconds times the try's number apart (5 by default).
After 3 failed tries it fails with `cannot fetch <commit> from <remote> in 3 tries`.
It then checks that the object is a commit whose root tree is `<tree>`, and fails with `<commit> has root tree <actual>, not the pinned <tree>` when it is not.
[`make-daemon-dispatch-skew-pack.sh`](make-daemon-dispatch-skew-pack.md) writes the commit and the objects of its tree as a pack.

[`daemon-dispatch-skew-pack-module-files.sh`](daemon-dispatch-skew-pack-module-files.md) checks the pack as the launcher's import does and writes the commit's `go.work`, `go.work.sum`, and each `go.mod` and `go.sum` of a module that `go.work` uses.
`bazel/go/module-proxy.sh`, with `bazel/tools/go-module-pinned.sh`, downloads the modules those files pin, and go checks each download against them.
`bazel/change-base-archive.sh` packs that tree as `files.tar`, with sorted names, time 0, owner 0 and mode 0644.
The script puts `<git>` and `<tar>` first on `PATH`, so the archive is written by the declared `tar` (`@tar//:tar` in the action), not by the machine's own.

It writes three files in `<output-directory>`:

- `pack`, the commit's objects;

- `files.tar`, the module tree;

- `commit`, `<commit> <tree>`.

Its work directory is the output directory's path with `.work` added, and it removes that directory when it ends.
A step that fails writes none of the three files.

`//scripts:daemon_dispatch_skew_packs_test` runs it against a `file://` fixture remote and a local stand-in for the module proxy.
It checks that a fetch by ID gives a pack that the import accepts and a `files.tar` that holds the module version the commit pins and no other, and that two fetches give the same bytes.
It checks that an ID that the remote lacks, a root tree that is not the commit's, and a `go.sum` whose pin does not match its download each fail by name and leave no output and no work directory.
It then runs a copy of the script without its own tree check and requires the test's tree case to fail on it, with the import's `wrong root tree` in place of the script's message.
