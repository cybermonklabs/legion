# Patched Go modules

The root `go.work`, `packages/envoy/go.mod` and `packages/daemon/go.mod` replace the module below
with a directory beside this file. `materialize.sh` writes that directory: the module's published
code from the Go module cache, whose hash must equal the module's `h1:` line in
`packages/envoy/go.sum`, with the patches the script lists applied from `patches/`. Run it after a
checkout and before any go command; a go command run before it fails, because the replaced
directory does not exist.

| Module | Version | Patch | What the patch changes |
| --- | --- | --- | --- |
| `github.com/grafana/ai-sdk/providers/anthropic` | v0.1.0-alpha.3 | `patches/grafana-ai-sdk-anthropic-request-capture.patch` | `captureRequestBody` keeps the request body it read as the request's metadata, instead of a second copy of it |

The directory is not committed: published module code can hold test credentials and other text
that the push leak check refuses, as it refused the Anthropic SDK's.

To move the module to a new version: change its version in `materialize.sh` and in the `require`
lines of `packages/envoy/go.mod` and `packages/daemon/go.mod`, update both `go.sum` files, run
`materialize.sh`, and remake the patch if it no longer applies.
