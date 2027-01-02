# daemon-dispatch-skew-build.sh

Build one binary of a pinned commit for `//scripts/skew-live:daemon_dispatch_skew_live_test`, offline, from the Go modules that the commit's own module files pin.
The `SkewGoBuild` action of `skew_go_build` (`bazel/skew_build.bzl`) runs it for the targets `daemon-build` and `dispatch-build` in `scripts/skew-live/BUILD.bazel`:

```sh
scripts/e2e/daemon-dispatch-skew-build.sh <daemon|dispatch> <commit> <tree> <pack> <files.tar> <commit-file> <go> <git> <tar> \
  <import> <cc> <zig> <zig-cache> <binary> <record>
```

`<pack>`, `<files.tar>` and `<commit-file>` are the outputs of the commit's `skew_pack`, as [the fetch script](fetch-daemon-dispatch-skew-pack.md) writes them.
The script checks that `<commit-file>` holds `<commit> <tree>`, unpacks `<files.tar>` with the declared `<tar>`, and requires at least one module zip in it.
It imports the pack into a scratch repository with [`import-daemon-dispatch-skew-pack.sh`](import-daemon-dispatch-skew-pack.md), which checks the commit, its root tree, every object of it and no other object, and then checks the commit out with `git worktree add --detach`.
`<git>` is first on `PATH`, so the import, the checkout and go's VCS stamp use the declared Git, with no inherited Git repository variables and no system or global Git configuration.

The Go environment is offline and names no path outside the work directory:
`GOROOT` is the directory of `<go>` after `readlink -f`;
`GOPROXY` is the unpacked `files.tar` alone, as a `file://` URL;
`GOFLAGS` is `-modcacherw -mod=readonly -trimpath`;
`GOSUMDB=off`, `GOENV=off`, `GOTOOLCHAIN=local`, and empty `GOWORK`, `GONOSUMDB`, `GONOPROXY`, `GOPRIVATE` and `GOINSECURE`;
`HOME`, `TMPDIR`, `GOMODCACHE`, `GOCACHE` and `GOPATH` are in the work directory, and Go telemetry is off.
cgo is on, with `CC=zig-cc.sh` (`<cc>`, first on `PATH`), `CGO_CFLAGS="-O2 -g0"`, `LEGION_ZIG=<zig>`, a copy of `<zig-cache>` and `TEST_TMPDIR` the work directory, as `ZIG_ENVIRONMENT` in `bazel/go/module_seed.bzl` sets them.

The daemon kind runs `go test -c -race -o daemon.test ./internal/daemon` in `packages/daemon`, with the flags of `packages/envoy/scripts/nats-server-stamp.sh` when the commit has that script.
`go test -c` vets the package as `go test` does, so a vet failure fails the build.
The dispatch kind runs `go build -tags testhooks -o dispatch ./cmd/dispatchd` in `packages/envoy` (its earlier path at a pinned commit from before that move), the arguments with which the pinned `testbuild` package builds Dispatch.
A go command that fails fails the script, and the build log holds go's message.

After the build, the script runs `git status --porcelain --untracked-files=all --ignored=matching -- '*.sum'` in the worktree.
A sums file that the build changed, added or wrote where `.gitignore` hides it means that the build read a module that the commit does not pin:
the script exits 3 and names each file.
For the dispatch kind, `go version -m` must show `-tags=testhooks` and `vcs.revision=<commit>`.

It writes `<binary>` and `<record>`, and the record holds these lines:

- `skew build <kind>`;

- `commit <commit> tree <tree>`;

- the output of `go version`;

- `env GOOS=<os> GOARCH=<arch> CGO_ENABLED=1 CC=zig-cc.sh GOFLAGS=-modcacherw -mod=readonly -trimpath`;

- `command go <arguments> in <module directory>`;

- `sums unchanged`;

- one `build <key>=<value>` line for each `build` line of `go version -m` of the binary;

- `sha256 <the binary's sha256>`, the last line.

Its work directory is the binary's path with `.work` added, and it removes that directory when it ends.
A step that fails writes neither output.

`SkewGoBuild` declares every input, the pack, `files.tar`, the commit file, the rules_go SDK, the Zig `cc`, `zig`, its library and the cgo standard library cache, and `//bazel/tools:git` and `@tar//:tar` with their runfiles, and it reads no network.
So it may run on a remote executor, and the remote cache keeps its outputs.
A second build in a new output base with the same disk cache took both `SkewGoBuild` actions from the cache, as its execution log showed.
The binaries are not byte-for-byte reproducible:
two uncached builds of the same commit, in output bases at different paths, gave a daemon test binary of 478527600 and 478526016 bytes and a Dispatch of 242647472 and 242647232 bytes, with different sha256.
So the record's sha256 names the bytes that this action wrote, and another executor that runs the action again may write other bytes with another record.
Its `resource_set` is 4 CPUs and 10240 MB for the daemon kind and 4 CPUs and 7200 MB for the dispatch kind, so a local scheduler counts them.
Both targets are compatible with x86_64 Linux alone, for execution and for the target, so `zig-cc.sh` compiles for `x86_64-linux-gnu.2.28` and the binary runs on the test's machine.

The launcher checks each record against its own pins, and each binary's sha256 against its record, before any arm, as [the launcher's page](daemon-dispatch-skew-live.md#the-two-arms) describes.

`//scripts:daemon_dispatch_skew_packs_test` runs the script on a Dispatch-shaped fixture commit, with the `files.tar` of its fetch fixture and a `cc` and `zig` that fail when they run.
It checks that the build succeeds and that the record holds the kind, the commit, the command, `sums unchanged`, `-tags=testhooks`, `vcs.revision=<commit>`, `-trimpath=true` and the binary's sha256.
It checks that a `files.tar` that lacks the version the commit pins fails with go's message naming the module, that a go that adds a line to `go.work.sum` makes the script exit 3 naming `go.work.sum`, and that a commit file of another commit is refused, each with no output and no work directory.
It checks that the launcher's `check_build_record` accepts the binary and its record, refuses a changed binary beside the record by its sha256, and refuses a record of another commit.
It then runs a copy of `daemon-dispatch-skew-live-go.sh` without its sha256 comparison and requires the test's changed-binary case to fail on it.
