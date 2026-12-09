# The fixtures of bazel-goversions' tests

`golist-server-image-linux.txt` and `show-repo.txt` are captured command outputs for the Envoy server image, taken with Go 1.27.3 and Bazel 8.9.0 from the checkout at the commit that added them.
The capture did not record GOARCH; these fixtures test module parsing and comparison, not platform coverage.

- `golist-server-image-linux.txt`: in `packages/envoy`, `GOWORK=off GOFLAGS= CGO_ENABLED=0 GOOS=linux go list -deps -f '{{with .Module}}{{.Path}} {{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}{{end}}' ./cmd/listener ./cmd/dispatch ./cmd/cipherd ./cmd/cipher`

- `show-repo.txt`: from the root, `bazel mod show_repo` with the canonical name (`@@gazelle++go_deps+<name>`) of the go_deps repository of each module that list names, sorted by module path, as `canonicalRepo` in `main.go` writes them.

To capture one again, run its command and replace the file.

`architecture/` is a synthetic module with an extra dependency imported only on arm64.
The Go fixture helper serves version v1.0.0 of that dependency through a local file proxy, with no network access; Bazel's injected resolution selects v1.1.0.
The amd64 listing agrees, while the repaired comparator reports the arm64-only difference.

To exercise the same dependency against the old comparator, copy its original `main.go`, the current `architecture_fixture_test.go`, and `old-control/architecture_test.go` into one scratch directory.
Set `GOVERSIONS_TESTDATA` to this directory's absolute path, then run `go test -count=1 -v -run '^TestArchitectureOnlyDependencyControl$'` with those three Go file paths.
The old control must fail after reporting agreement (exit 0 from the comparator), not because of a missing module or tool.

The owner argv/environment controls run the native Go execution owner, using Bazel's declared `release-go` executable or one file-mode build shared by the plain-Go test process.
Canonical-source mutation controls compile each changed owner once before installing the fake Go command.
The native-acquisition control supplies cross-target variables and a workspace with missing modules, then executes the resulting helper and checks its selected target environment.
