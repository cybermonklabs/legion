module github.com/sjawhar/legion/tools

go 1.27.5

require (
	github.com/bazel-contrib/bazel-gazelle/v2 v2.0.0-3.0.20260903201314-ed9d0f2d1594
	github.com/bazelbuild/buildtools v0.0.0-20260211083412-859bfffeef82
	github.com/sjawhar/envoy v0.0.0
	github.com/spf13/cobra v1.10.2
	golang.org/x/mod v0.44.0
	golang.org/x/tools v0.54.0
	gopkg.in/yaml.v3 v3.0.1
	honnef.co/go/tools v0.8.2
	mvdan.cc/sh/v3 v3.14.1
)

require (
	github.com/bazelbuild/bazel-gazelle v0.54.0 // indirect
	github.com/golang/protobuf v1.5.4 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/spf13/pflag v1.1.0 // indirect
	golang.org/x/exp/typeparams v0.0.0-20231108232855-2478ac86f678 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/telemetry v0.0.0-20261209163622-71384a4e5764 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/check.v1 v1.0.0-20201130134442-10cb98267c6c // indirect
)

replace github.com/sjawhar/envoy => ../packages/envoy

// Keep this equal to the replace in packages/envoy/go.mod: the root go.work refuses conflicting
// replacements of ygo, and a build with GOWORK=off reads only this one.
replace github.com/reearth/ygo => github.com/cybermonklabs/ygo v1.55.1-legion.43

// github.com/gorilla/websocket at the ygo fork's version, as the root go.work holds it, for a build
// of this module with no workspace.
// With a later one ygo's closing handshake ends on a reset; the hold ends when the fork fixes it.
replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4

tool (
	github.com/bazelbuild/buildtools/buildifier
	github.com/bazelbuild/buildtools/buildozer
	golang.org/x/tools/cmd/deadcode
)
