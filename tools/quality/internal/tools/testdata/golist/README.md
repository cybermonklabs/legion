# Go list fixtures

These seven source shapes have separate modules and real `go list` captures from the installed go1.27.3 toolchain on linux/amd64.
They are test data, not packages in the tools module's build.
These local `go list` captures are not CI results.

Each `.json` file is a complete, unmodified stdout stream from one command.
These `.json` files are verbatim `go list` outputs, so the root `biome.json` excludes them from formatting only, and Biome still parses and lints them.
Each matching `.stderr` file preserves that command's stderr, including an empty stream.
The shape's README records its working directory, command, exit status and intended case.
Multiple captures of one shape remain separate, even when their stdout is identical.
Empty selected fields are absent from Go's JSON; their absence was not written by hand.

## Capture environment

The source modules were copied into `/legion/scratch/tmp/golist-capture.B6YAQl/<shape>` before listing.
The copies had the same source bytes as these fixtures, with `syntaxerror/p.go.planted` named `syntaxerror/p.go` during its capture.
Source-copy SHA-256 values were compared before listing.
The absolute `Dir` values and paths in errors are the real neutral scratch paths, not rewritten checkout paths.
The syntax-error copy's temporary `p.go` was removed after its command.

Every listing used this complete process environment through `env -i`:

```text
PATH=/usr/local/bin:/usr/bin:/bin
HOME=/legion/scratch/tmp/golist-goenv.t2KvmG/home
TMPDIR=/legion/scratch/tmp/golist-goenv.t2KvmG/tmp
XDG_CONFIG_HOME=/legion/scratch/tmp/golist-goenv.t2KvmG/config
XDG_CACHE_HOME=/legion/scratch/tmp/golist-goenv.t2KvmG/cache
GOPATH=/legion/scratch/tmp/golist-goenv.t2KvmG/gopath
GOCACHE=/legion/scratch/tmp/golist-goenv.t2KvmG/gocache
GOMODCACHE=/legion/scratch/tmp/golist-goenv.t2KvmG/gomodcache
GOTOOLCHAIN=local
GOPROXY=off
GOMAXPROCS=2
GOWORK=off
GOFLAGS=
```

`/usr/local/bin/go` resolved to `/opt/go/bin/go`.
The installed toolchain's `go.env` sets `CGO_ENABLED=0`; none of these sources uses cgo.
`GOTOOLCHAIN=local` prevents a toolchain download, and `GOPROXY=off` prevents module-proxy downloads.
All caches, configuration, home and temporary paths stayed under `/legion/scratch/tmp`.
No install or network download was used.

All listing commands selected exactly these fields:

```text
Dir,ImportPath,Match,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,IgnoredGoFiles,InvalidGoFiles,Error,DepsErrors
```

The shape READMEs use `E=/legion/scratch/tmp/golist-goenv.t2KvmG`, the actual capture environment directory.
Outputs were first redirected to `$E/out/` and then copied byte-for-byte into the shape directories.
The copied stdout files and nonempty stderr file were compared by SHA-256.
The empty stderr files preserve streams measured as zero bytes.

## Toolchain version

The version command ran once, from `/legion/scratch/tmp/golist-capture.B6YAQl`:

```sh
E=/legion/scratch/tmp/golist-goenv.t2KvmG
cd /legion/scratch/tmp/golist-capture.B6YAQl && env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$E/home" TMPDIR="$E/tmp" XDG_CONFIG_HOME="$E/config" XDG_CACHE_HOME="$E/cache" GOPATH="$E/gopath" GOCACHE="$E/gocache" GOMODCACHE="$E/gomodcache" GOTOOLCHAIN=local GOPROXY=off go version
```

It exited 0 and printed:

```text
go version go1.27.3 linux/amd64
```

`go-version.stdout` preserves that observed stdout line, including its newline.
`go-version.stderr` is empty.
The version command used the same environment as the listings except that `GOMAXPROCS`, `GOWORK` and `GOFLAGS` were not set.

## Shapes and observed metadata

| Shape | Source metadata | Error metadata |
| --- | --- | --- |
| `normal` | `GoFiles: ["p.go"]` | No `Error`, `InvalidGoFiles` or `DepsErrors`. |
| `tagonly` | `IgnoredGoFiles: ["p_test.go"]`; no usable source lists | `Error` is the build-constraint exclusion with empty `Pos`; no `InvalidGoFiles` or `DepsErrors`. |
| `testonly` | `TestGoFiles: ["p_test.go"]`; no `GoFiles` | No `Error`, `InvalidGoFiles` or `DepsErrors`. |
| `externalonly` | `XTestGoFiles: ["p_test.go"]`; no `GoFiles` | No `Error`, `InvalidGoFiles` or `DepsErrors`. |
| `syntaxerror` | `GoFiles: ["p.go"]` despite the malformed declaration | No `Error`, `InvalidGoFiles` or `DepsErrors`. |
| `unresolvedimport` | `GoFiles: ["p.go"]` | One `DepsErrors` entry at `p.go:3:8`; no `Error` or `InvalidGoFiles`. |
| `nestedmodule` | The outer wildcard lists only the outer package; the inner module lists its own `p.go`. | A separate wrong-module probe has a non-constraint `Error` and no `Dir`; no `InvalidGoFiles` or `DepsErrors`. |

The tag-only wildcard/probe capture has `Match: ["."]`, not `"./..."`, and stderr says the wildcard matched no packages.
The outer nested-module wildcard omits `inner/`; the capture from `inner/` records that module's own import path and directory.
No captured record has `InvalidGoFiles`.
The malformed declaration is a syntax-error source, not evidence that `go list` diagnoses body syntax errors.
The wrong-module probe is a package-pattern error, not a malformed-package-header capture.

## Repeating a capture

The tests read every capture as made under one directory, `golangciCaptureRoot` in `golangci_inventory_test.go`, so a recapture redoes all ten JSON streams of the seven shapes, each with its stderr, under one new root: two of `tagonly`, three of `nestedmodule` and one of each other shape.
Make one fresh neutral directory under `$TMPDIR`, and take as the new root the resolved path that `pwd -P` prints inside it, since `golangciInventoryOf` reads the captures against a tree whose symbolic links are resolved.
Copy only each shape's `go.mod` and source files into `<root>/<shape>`; for `nestedmodule`, retain both `go.mod` files and the `inner/` directory.
Use new cache and configuration directories under `$TMPDIR` with the environment above as the new `E`.
Run this README's version command from the new root, and each shape's listed argv from the module directory its README names, under the new root and with the new `E`.
For `syntaxerror`, copy `p.go.planted` to `<root>/syntaxerror/p.go`, and remove that copy once its command exits, as that README's restoration recipe does.
Fresh captures contain their own absolute paths; keep each stdout and stderr stream verbatim rather than replacing those paths in them.

Then set `golangciCaptureRoot` to the new root, and write the new root and the new `E` in place of the old ones wherever these READMEs record them:

- this README's copy directory, environment block, `E` line, version working directory and version command;
- each shape's working directories and command lines;
- the prose of `syntaxerror/README.md` that names the copy directory and the removed `p.go`;
- the directory both commands ran from and the quoted `Error.Err` path in `tagonly/README.md`.

From the repository root, `grep -rn -F '<old root>' tools/quality/internal/tools` lists each place that still names the old root, the captures and `golangciCaptureRoot` included, and prints nothing once the recapture is complete; the same grep for the old `E` prints nothing then too.
