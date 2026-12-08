# Unresolved import

`go.mod` owns the root package, but provides no dependency for `example.com/missing`.
`p.go` imports that absent package and calls `missing.Value()`.
This is an added source shape, not one of the five packages in the source analysis.
The unresolved import is intentional and must not be supplied or replaced.

## Capture

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/unresolvedimport`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/unresolvedimport && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/unresolvedimport.json" 2> "$E/out/unresolvedimport.stderr"
```

Observed status:

```text
exit=0
```

`unresolvedimport.json` is the copied stdout; `unresolvedimport.stderr` is empty (0 bytes).
The record has `ImportPath: "example.com/golist/unresolvedimport"`, `Match: ["."]` and `GoFiles: ["p.go"]`.
It has one `DepsErrors` entry with `Pos: "p.go:3:8"` and this error text:

```text
no required module provides package example.com/missing; to add it:
	go get example.com/missing
```

The suggestion is part of Go's error, not a command used to make the fixture.
There is no top-level `Error` or `InvalidGoFiles`.
This is the dependency-error case, despite the producer's successful exit status.
