# Nested module

The root `go.mod` declares `example.com/golist/nestedmodule` and owns the root `p.go`.
`inner/go.mod` declares `example.com/golist/nestedmodule/inner` and owns `inner/p.go`.
Both modules have an ordinary package, and neither requires or replaces the other.
There is no `go.work`; all captures used `GOWORK=off`.
This is an added source shape, not one of the five packages in the source analysis.

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
The three commands below are separate captures, not a combined JSON stream.

## Outer module wildcard

Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/nestedmodule`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/nestedmodule && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors ./... > "$E/out/nestedmodule.json" 2> "$E/out/nestedmodule.stderr"
```

Observed status:

```text
exit=0
```

`nestedmodule.json` lists only `example.com/golist/nestedmodule`, with `Match: ["./..."]` and `GoFiles: ["p.go"]`.
Its `Dir` is the outer module directory.
The wildcard omits `inner/`, which belongs to the other module.
`nestedmodule.stderr` is empty (0 bytes).
This is the outer wildcard's module-ownership case.

## Inner module's own package

Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/nestedmodule/inner`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/nestedmodule/inner && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/nestedmodule-inner.json" 2> "$E/out/nestedmodule-inner.stderr"
```

Observed status:

```text
exit=0
```

`nestedmodule-inner.json` lists `example.com/golist/nestedmodule/inner`, with `Match: ["."]` and `GoFiles: ["p.go"]`.
Its `Dir` is the inner module directory.
`nestedmodule-inner.stderr` is empty (0 bytes).
This is the changed nested directory listed under its actual owning module.
Neither this record nor the outer wildcard record has `Error`, `InvalidGoFiles` or `DepsErrors`.

## Inner directory requested through the wrong module

Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/nestedmodule`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/nestedmodule && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors ./inner > "$E/out/nestedmodule-outer-probe.json" 2> "$E/out/nestedmodule-outer-probe.stderr"
```

Observed status:

```text
exit=0
```

`nestedmodule-outer-probe.json` has `ImportPath: "./inner"`, `Match: ["./inner"]`, and no `Dir`.
Its `Error` has an empty `ImportStack`, empty `Pos`, and this exact `Err`:

```text
main module (example.com/golist/nestedmodule) does not contain package example.com/golist/nestedmodule/inner
```

It has no source lists, `InvalidGoFiles` or `DepsErrors`.
`nestedmodule-outer-probe.stderr` is empty (0 bytes).
This is a genuine non-constraint package-pattern error and the result of an incorrect outer-module probe.
It must not be interpreted as a record for the buildable inner package or as a build-tag exclusion.
It can exercise an explicit-pattern package-error case; when used as an inventory-only probe, the probe's own error has the different policy described by the inventory design.
