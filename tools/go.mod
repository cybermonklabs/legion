module github.com/sjawhar/legion/tools

go 1.27.3

require (
	github.com/bazelbuild/buildtools v0.0.0-20260211083412-859bfffeef82
	github.com/klauspost/compress v1.20.1
	github.com/sjawhar/envoy v0.0.0
	github.com/spf13/cobra v1.10.2
	golang.org/x/crypto v0.61.0
	google.golang.org/protobuf v1.36.12
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	golang.org/x/sys v0.51.0 // indirect
	gopkg.in/check.v1 v1.0.0-20201130134442-10cb98267c6c // indirect
)

replace github.com/sjawhar/envoy => ../packages/envoy
