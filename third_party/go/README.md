# Patched Go modules

The root `go.work`, `packages/envoy/go.mod` and `packages/daemon/go.mod` replace two modules with
directories below this one. `materialize.sh` writes those directories: each is the module's
published code from the Go module cache, whose hash must equal the module's `h1:` line in
`packages/envoy/go.sum`, with the patches the script lists applied from `patches/`. Run it after a
checkout and before any go command; a go command run before it fails, because the replaced
directories do not exist.

| Module | Version | Patch | What the patch changes |
| --- | --- | --- | --- |
| `github.com/grafana/ai-sdk/providers/anthropic` | v0.1.0-alpha.3 | `patches/grafana-ai-sdk-anthropic-request-capture.patch` | `captureRequestBody` keeps the request body it read as the request's metadata, instead of a second copy of it |
| `github.com/anthropics/anthropic-sdk-go` | v1.84.0 | `patches/anthropic-sdk-go-encoder-pool.patch` | the JSON encoder does not put a buffer above 64 KiB back in its reuse pool |

The directories are not committed: the SDK's published code holds test credentials and other text
that the push leak check refuses.

To move a module to a new version: change its version in `materialize.sh` and in the `require`
lines of `packages/envoy/go.mod` and `packages/daemon/go.mod`, update both `go.sum` files, run
`materialize.sh`, and remake any patch that no longer applies.
