# External-test-only package

`go.mod` owns the root package, whose only source is `p_test.go` with package clause `externalonly_test`.
This preserves the external-test-only declarations from the source analysis in a separate module.
There is no non-test Go source.

## Capture

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/externalonly`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/externalonly && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/externalonly.json" 2> "$E/out/externalonly.stderr"
```

Observed status:

```text
exit=0
```

`externalonly.json` is the copied stdout; `externalonly.stderr` is empty (0 bytes).
The record has `ImportPath: "example.com/golist/externalonly"`, `Match: ["."]` and `XTestGoFiles: ["p_test.go"]`.
It has no `GoFiles`, `Error`, `InvalidGoFiles` or `DepsErrors`.
This is the default-buildable external-test-only package case; the absence of `GoFiles` does not make it a tag exclusion.
