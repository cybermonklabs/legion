# Tag-only package

`go.mod` owns the root package, whose only Go source is `p_test.go` with `//go:build smoke`.
The default tags exclude that file.
This preserves the tag-only test declarations from the source analysis in a separate module.

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
Both commands ran from `/legion/scratch/tmp/golist-capture.B6YAQl/tagonly`.

## Explicit pattern

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/tagonly && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/tagonly.json" 2> "$E/out/tagonly.stderr"
```

Observed status:

```text
exit=0
```

`tagonly.json` is the copied stdout; `tagonly.stderr` is empty (0 bytes).
The record has `Match: ["."]` and `IgnoredGoFiles: ["p_test.go"]`.
There are no `GoFiles`, `CgoFiles`, `TestGoFiles` or `XTestGoFiles` fields.
`Error.Pos` is empty, and `Error.Err` is exactly `build constraints exclude all Go files in /legion/scratch/tmp/golist-capture.B6YAQl/tagonly`.
There are no `InvalidGoFiles` or `DepsErrors`.
This is the explicit package exclusion case.

## Wildcard with an explicit inventory probe

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/tagonly && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors ./... . > "$E/out/tagonly-wildcard.json" 2> "$E/out/tagonly-wildcard.stderr"
```

Observed status:

```text
exit=0
```

`tagonly-wildcard.json` and `tagonly-wildcard.stderr` are the copied streams from this second command.
Its stdout is byte-identical to `tagonly.json`, but it remains a separate capture.
Stderr is 41 bytes, including the final newline:

```text
go: warning: "./..." matched no packages
```

The record's `Match` is only `["."]`, not `"./..."`.
The wildcard omits the tag-only package; only the explicit probe emits the record and its ignored file.
This is the changed tag-only directory probed beside a wildcard case, not a wildcard-only stdout capture.
