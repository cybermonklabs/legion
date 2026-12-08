# Syntax error in a declaration

`p.go.planted` preserves the source analysis's malformed declaration, `func Invalid( {`, with a valid package clause.
Its stored package name is `syntaxerror` rather than the analysis's `broken`.
`go.mod` gives the shape a module of its own.
The syntax error is intentional and must not be repaired.

## Stored and runtime names

The stored name is `p.go.planted`; the producer's runtime name was `p.go` with the same bytes.
The suffix follows the stored-source convention in `tools/quality/internal/plant/plant.go`.
A recursively run `gofmt` reads `.go` files under `tools/`, so the malformed source must not remain there with a `.go` extension.
A reader that needs this source as Go writes it as `p.go` in its own temporary module.

Before the capture, `go.mod` and the planted source were copied into `/legion/scratch/tmp/golist-capture.B6YAQl/syntaxerror`, with the source named `p.go`.
After the producer exited, that exact temporary `/legion/scratch/tmp/golist-capture.B6YAQl/syntaxerror/p.go` was removed (exit 0).
No malformed `.go` file was created in the repository.

## Capture

Installed toolchain: `go version go1.27.3 linux/amd64`.
The complete environment and toolchain version capture are in `../README.md`.
Working directory: `/legion/scratch/tmp/golist-capture.B6YAQl/syntaxerror`.

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl/syntaxerror && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$E/out/syntaxerror.json" 2> "$E/out/syntaxerror.stderr"
```

Observed status:

```text
exit=0
```

`syntaxerror.json` is the copied stdout; `syntaxerror.stderr` is empty (0 bytes).
The record has `ImportPath: "example.com/golist/syntaxerror"`, `Match: ["."]` and `GoFiles: ["p.go"]`.
It has no `Error`, `InvalidGoFiles` or `DepsErrors`, despite the genuine syntax error in the source.
This is the syntax-error package left selected for a linter, not a package-error listing.

## Temporary restoration recipe

Run this recipe from this fixture directory with `TMPDIR` set to an absolute scratch directory.
The recipe is for a fresh capture; the command above records the actual capture's paths.
It restores `p.go` only in a new temporary module and removes that exact file on shell exit, including a producer failure.
Its JSON, stderr and status stay in the temporary capture directory.

```sh
fixture=$(pwd -P)
capture=$(mktemp -d "$TMPDIR/golist-syntaxerror.XXXXXX")
E=$(mktemp -d "$TMPDIR/golist-goenv.XXXXXX")
mkdir -p "$E/home" "$E/tmp"
(
    trap 'rm -f -- "$capture/p.go"' EXIT
    cp "$fixture/go.mod" "$capture/go.mod" &&
    cp "$fixture/p.go.planted" "$capture/p.go" &&
    cd "$capture" &&
    env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off GOMAXPROCS=2 GOWORK=off GOFLAGS= go list -e -json=Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors . > "$capture/syntaxerror.json" 2> "$capture/syntaxerror.stderr"
    status=$?
    printf '%s\n' "$status" > "$capture/syntaxerror.exit"
    exit "$status"
)
```
