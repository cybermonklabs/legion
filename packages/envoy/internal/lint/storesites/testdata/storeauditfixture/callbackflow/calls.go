package callbackflow

import (
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
)

func unused(js nats.JetStreamContext)       { ignore(js.StreamInfo, js) }
func ignoredAlias(js nats.JetStreamContext) { lookup := js.StreamInfo; ignore(lookup, js) }
func invoked(js nats.JetStreamContext)      { invoke(js.StreamInfo) }
func reassigned(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	lookup("S")
	lookup = js.StreamInfo
	lookup("S")
}
func captured(js nats.JetStreamContext) {
	first := js.StreamInfo
	lookup := first
	first = js.StreamInfo
	lookup("S")
	first("S")
}
func branches(js nats.JetStreamContext, choose bool) {
	lookup := js.StreamInfo
	if choose {
		lookup = js.StreamInfo
		lookup("S")
		return
	}
	lookup("S")
}
func alternatives(js nats.JetStreamContext, choose bool) {
	lookup := js.StreamInfo
	if choose {
		lookup = js.StreamInfo
	}
	lookup("S")
}
func ignore(_ func(string, ...nats.JSOpt) (*nats.StreamInfo, error), js nats.JetStreamContext) {
	js.StreamInfo("S")
}
func invoke(callback func(string, ...nats.JSOpt) (*nats.StreamInfo, error)) { callback("S") }

func Run(js nats.JetStreamContext, name string, args ...string) error {
	switch name {
	case "unused":
		unused(js)
	case "ignoredAlias":
		ignoredAlias(js)
	case "invoked":
		invoked(js)
	case "reassigned":
		reassigned(js)
	case "captured":
		captured(js)
	case "branches", "alternatives":
		if len(args) != 1 {
			return fmt.Errorf("%s requires one boolean", name)
		}
		choose, err := strconv.ParseBool(args[0])
		if err != nil {
			return err
		}
		if name == "branches" {
			branches(js, choose)
		} else {
			alternatives(js, choose)
		}
	default:
		return fmt.Errorf("unknown callbackflow case %q", name)
	}
	return nil
}
