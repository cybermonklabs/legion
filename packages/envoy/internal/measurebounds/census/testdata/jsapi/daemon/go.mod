module github.com/cybermonklabs/legion/packages/daemon

go 1.24

require (
	github.com/nats-io/nats.go v1.0.0
	github.com/cybermonklabs/legion/packages/envoy v0.0.0
)

replace (
	github.com/nats-io/nats.go => ../natsgo
	github.com/cybermonklabs/legion/packages/envoy => ../envoy
)
