# Normal package

`go.mod` owns the package at this directory's root.
`p.go` declares `Value`, returning 1.
This preserves the normal-package declarations from the source analysis in a separate module.

## Capture

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/normal`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/normal && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/normal.json" 2> "$E/out/normal.stderr"
```

Observed status:

```text
exit=0
```

`normal.json` is the copied stdout; `normal.stderr` is empty (0 bytes).
The record has `ImportPath: "example.com/golist/normal"`, `Match: ["."]` and `GoFiles: ["p.go"]`.
It has no `Error`, `InvalidGoFiles` or `DepsErrors`.
This is the ordinary default-buildable package case.
