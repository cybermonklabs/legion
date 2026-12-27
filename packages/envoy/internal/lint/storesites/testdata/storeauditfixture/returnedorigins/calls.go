package returnedorigins

import (
	"fmt"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/returnedcallables"
)

func returned(js nats.JetStreamContext) { run := returnedcallables.Give(js); run("S") }
func inward(js nats.JetStreamContext)   { returnedcallables.Invoke(js.StreamInfo) }
func wrapped(js nats.JetStreamContext)  { run := returnedcallables.GiveWrapped(js); run("S") }
func Run(js nats.JetStreamContext, name string, args ...string) error {
	if len(args) != 0 {
		return fmt.Errorf("%s takes no arguments", name)
	}
	switch name {
	case "returned":
		returned(js)
	case "inward":
		inward(js)
	case "wrapped":
		wrapped(js)
	default:
		return fmt.Errorf("unknown returnedorigins case %q", name)
	}
	return nil
}
