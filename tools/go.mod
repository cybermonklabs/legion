module github.com/sjawhar/legion/tools

go 1.27.3

require (
	github.com/bazelbuild/buildtools v0.0.0-20260211083412-859bfffeef82
	github.com/klauspost/compress v1.21.0
	github.com/sjawhar/envoy v0.0.0
	github.com/spf13/cobra v1.10.2
	google.golang.org/protobuf v1.36.12
	gopkg.in/yaml.v3 v3.0.1
	mvdan.cc/sh/v3 v3.14.1
)

require (
	github.com/getkin/kin-openapi v0.153.0 // indirect
	github.com/go-openapi/jsonpointer v1.0.2 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/oapi-codegen/oapi-codegen/v2 v2.9.0 // indirect
	github.com/oasdiff/yaml v0.1.3 // indirect
	github.com/oasdiff/yaml3 v0.0.16 // indirect
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2 // indirect
	github.com/reearth/ygo v1.49.5 // indirect
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/theory/jsonpath v0.12.3 // indirect
	github.com/yuin/goldmark v1.8.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

tool github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen

replace github.com/sjawhar/envoy => ../packages/envoy

// A replace acts only in a main module: the root go.work applies packages/envoy/go.mod's to this
// module, but a build of it on its own (GOWORK=off), as the proof reader's workflow builds
// ci-test-results, reads only this one; ci-test-results reaches ygo through dispatchbody. Keep it
// equal to envoy's: the root go.work refuses conflicting replacements of ygo, and overriding in
// go.work would leave this line stale under GOWORK=off.
replace github.com/reearth/ygo => github.com/cybermonklabs/ygo v1.55.1-legion.26

// github.com/gorilla/websocket at the ygo fork's version, as the root go.work holds it, for a build
// of this module with no workspace.
// With a later one ygo's closing handshake ends on a reset; the hold ends when the fork fixes it.
replace github.com/gorilla/websocket => github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
