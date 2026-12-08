# Untagged test-only package

`go.mod` owns the root package, whose only source is the untagged internal test `p_test.go`.
This preserves the internal-test-only declarations from the source analysis in a separate module.
There is no non-test Go source.

## Capture

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/testonly`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/testonly && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/testonly.json" 2> "$E/out/testonly.stderr"
```

Observed status:

```text
exit=0
```

`testonly.json` is the copied stdout; `testonly.stderr` is empty (0 bytes).
The record has `ImportPath: "example.com/golist/testonly"`, `Match: ["."]` and `TestGoFiles: ["p_test.go"]`.
It has no `GoFiles`, `Error`, `InvalidGoFiles` or `DepsErrors`.
This is the default-buildable internal-test-only package case; the absence of `GoFiles` does not make it a tag exclusion.
