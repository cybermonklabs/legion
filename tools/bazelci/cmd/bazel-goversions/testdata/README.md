# The fixtures of bazel-goversions' tests

Each file is the standard output of a command bazel-goversions runs for the Envoy server image's recipe, captured with Go 1.27.3 and Bazel 8.9.0 from the checkout at the commit that added this directory.

- `golist-server-image-linux.txt`: in `packages/envoy`, `GOWORK=off GOFLAGS= CGO_ENABLED=0 GOOS=linux go list -deps -f '{{with .Module}}{{.Path}} {{.Version}}{{with .Replace}} => {{.Path}} {{.Version}}{{end}}{{end}}' ./cmd/listener ./cmd/dispatch ./cmd/cipherd ./cmd/cipher`
- `show-repo.txt`: from the root, `bazel mod show_repo` with the canonical name (`@@gazelle++go_deps+<name>`) of the go_deps repository of each module that list names, sorted by module path, as `canonicalRepo` in `main.go` writes them.

To capture one again, run its command and replace the file.
