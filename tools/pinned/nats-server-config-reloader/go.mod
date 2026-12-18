// The NATS config reloader, at the release chart 2.15.1 runs by default (its values.yaml's
// reloader.image.tag, 0.24.0). nack publishes no release binary. The natslive tests of
// packages/envoy/infra/gcp run the one //bazel/tools:nats_server_config_reloader builds from
// bazel/tools/nats-server-config-reloader, which pins the same release; no build reads this module.
// The tool directive's module is this module's one requirement of its own, so the versions below
// are nack's own go.mod's, as `go install` builds it, and a build here reads no list of versions
// from the module proxy: `go install <package>@<version>` loads the newest release's go.mod, and
// fails while a release is on the proxy and not yet in the checksum database. To raise it, run
// `GOWORK=off go get -tool github.com/nats-io/nack/cmd/nats-server-config-reloader@<v>` and
// `GOWORK=off go mod tidy` here and in bazel/tools/nats-server-config-reloader.
module github.com/sjawhar/legion/tools/pinned/nats-server-config-reloader

go 1.26.0

tool github.com/nats-io/nack/cmd/nats-server-config-reloader

require (
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/nats-io/nack v0.24.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
)
