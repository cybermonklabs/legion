// go-licenses, which scripts/go-third-party-notices.sh builds with
// `go build github.com/google/go-licenses/v2` here (GOWORK=off: no Go workspace of the repository
// lists this module), in the checkout and in each image that copies this go.mod and go.sum to
// /usr/local/tools/pinned/go-licenses beside the script's /usr/local/bin. The tool directive's
// module is this module's one requirement of its own, so the versions below are go-licenses' own
// go.mod's, as `go install github.com/google/go-licenses/v2@<version>` builds it, and the build
// reads no list of versions from the module proxy: that install loads the newest release's go.mod,
// and fails while a release is on the proxy and not yet in the checksum database. To raise it, run
// `GOWORK=off go get -tool github.com/google/go-licenses/v2@<v>` and `GOWORK=off go mod tidy` here.
module github.com/sjawhar/legion/tools/pinned/go-licenses

go 1.24

tool github.com/google/go-licenses/v2

require (
	github.com/davecgh/go-spew v1.1.1 // indirect
	github.com/go-logr/logr v1.2.0 // indirect
	github.com/golang/groupcache v0.0.0-20210331224755-41bb18bfe9da // indirect
	github.com/google/go-licenses/v2 v2.0.1 // indirect
	github.com/google/licenseclassifier/v2 v2.0.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/otiai10/copy v1.10.0 // indirect
	github.com/sergi/go-diff v1.2.0 // indirect
	github.com/spf13/cobra v1.7.0 // indirect
	github.com/spf13/pflag v1.0.5 // indirect
	go.opencensus.io v0.24.0 // indirect
	golang.org/x/mod v0.27.0 // indirect
	golang.org/x/net v0.43.0 // indirect
	golang.org/x/sync v0.16.0 // indirect
	golang.org/x/sys v0.35.0 // indirect
	golang.org/x/text v0.28.0 // indirect
	golang.org/x/tools v0.36.0 // indirect
	k8s.io/klog/v2 v2.90.1 // indirect
)
