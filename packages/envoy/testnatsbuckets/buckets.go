package testnatsbuckets

import (
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
)

type Options struct {
	Replicas        int
	PrivateProjects bool
	NkeySeedFile    string
}

// Provision sets up the buckets a listener copies on one test-owned loopback server.
// It returns the server's address without any URL credentials.
func Provision(uri string, settings Options) (string, error) {
	if strings.Contains(uri, ",") {
		return "", fmt.Errorf("the URL names a list of servers (it holds a ','), and nats.go would dial any of them: a fixture provisions one server, its own, so give it that server alone")
	}
	server, local := bus.LoopbackNATSServer(uri)
	if !local {
		return "", fmt.Errorf("the URL names no server on this machine's loopback that fixturebuckets can read (127.0.0.1, localhost or ::1): a fixture provisions only its own server")
	}
	options := []nats.Option{nats.Name("fixturebuckets")}
	if settings.NkeySeedFile != "" {
		option, err := nats.NkeyOptionFromSeed(settings.NkeySeedFile)
		if err != nil {
			return "", fmt.Errorf("FIXTUREBUCKETS_NKEY_SEED_FILE must name a readable NATS user seed file")
		}
		options = append(options, option)
	}
	conn, err := nats.Connect(uri, options...)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if err := bustest.Provision(conn, settings.Replicas); err != nil {
		return "", err
	}
	if settings.PrivateProjects {
		js, err := conn.JetStream()
		if err != nil {
			return "", err
		}
		if err := bustest.ProvisionPrivateProjects(js, settings.Replicas); err != nil {
			return "", err
		}
	}
	return server, nil
}
