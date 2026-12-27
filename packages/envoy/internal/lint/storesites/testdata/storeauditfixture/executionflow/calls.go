package executionflow

import (
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/lint/storesites/testdata/storeauditfixture/callableflow"
)

type lookupFunc = func(string, ...nats.JSOpt) (*nats.StreamInfo, error)

func capturedLater(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	run := func() { lookup("S") }
	lookup = js.StreamInfo
	run()
}
func immediateWrites(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	func() { lookup = js.StreamInfo }()
	lookup("S")
}
func aliasedWrites(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	write := func() { lookup = js.StreamInfo }
	alias := write
	alias()
	lookup("S")
}
func capturedOnce(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	run := func() { lookup("S") }
	run()
}
func copiedCapture(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	copied := lookup
	run := func() { lookup("S") }
	lookup = js.StreamInfo
	run()
	copied("S")
}
func namedAlias(js nats.JetStreamContext)  { run := invoke; run(js.StreamInfo) }
func constrained(js nats.JetStreamContext) { invokeCommon(js.StreamInfo) }
func literalAlias(js nats.JetStreamContext) {
	run := func(callback lookupFunc) { callback("S") }
	alias := run
	alias(js.StreamInfo)
}
func fallbackTrue(js nats.JetStreamContext)  { withFallback(js.StreamInfo, js, true) }
func fallbackFalse(js nats.JetStreamContext) { withFallback(js.StreamInfo, js, false) }
func fallbackUnknown(js nats.JetStreamContext, replace bool) {
	withFallback(js.StreamInfo, js, replace)
}
func forwardTrue(js nats.JetStreamContext)    { forward(js.StreamInfo, js, true) }
func forwardFalse(js nats.JetStreamContext)   { forward(js.StreamInfo, js, false) }
func forwardIgnored(js nats.JetStreamContext) { forwardIgnore(js.StreamInfo, js) }
func crossInvoked(js nats.JetStreamContext)   { run := callableflow.Invoke; run(js.StreamInfo) }
func crossReplaced(js nats.JetStreamContext)  { callableflow.Replace(js.StreamInfo, js, true) }
func crossForwarded(js nats.JetStreamContext) { callableflow.Forward(js.StreamInfo, js, false) }
func invoke(callback lookupFunc)              { callback("S") }
func invokeCommon[F interface {
	~func(string, ...nats.JSOpt) (*nats.StreamInfo, error)
}](callback F) {
	callback("S")
}
func withFallback(callback lookupFunc, js nats.JetStreamContext, replace bool) {
	if replace {
		callback = js.StreamInfo
	}
	callback("S")
}
func forward(callback lookupFunc, js nats.JetStreamContext, replace bool) {
	withFallback(callback, js, replace)
}
func forwardIgnore(callback lookupFunc, js nats.JetStreamContext) { ignore(callback, js) }
func ignore(_ lookupFunc, js nats.JetStreamContext)               { js.StreamInfo("S") }
func maybe(callback func(), cond bool) {
	if cond {
		callback()
	}
}
func maybeWritesTrue(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	maybe(func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func maybeWritesFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	maybe(func() { lookup = js.StreamInfo }, false)
	lookup("S")
}
func maybeWritesUnknown(js nats.JetStreamContext, cond bool) {
	lookup := js.StreamInfo
	maybe(func() { lookup = js.StreamInfo }, cond)
	lookup("S")
}
func orderedCallbacks(first, second func()) { first(); second() }
func orderedWrites(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	orderedCallbacks(func() { lookup = js.StreamInfo }, func() { lookup = js.StreamInfo })
	lookup("S")
}
func orderedMaybe(first, second func(), cond bool) {
	first()
	if cond {
		second()
	}
}
func orderedMaybeTrue(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	orderedMaybe(func() { lookup = js.StreamInfo }, func() { lookup = js.StreamInfo }, true)
	lookup("S")
}
func orderedMaybeFalse(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	orderedMaybe(func() { lookup = js.StreamInfo }, func() { lookup = js.StreamInfo }, false)
	lookup("S")
}
func orderedMaybeUnknown(js nats.JetStreamContext, cond bool) {
	lookup := js.StreamInfo
	orderedMaybe(func() { lookup = js.StreamInfo }, func() { lookup = js.StreamInfo }, cond)
	lookup("S")
}

func Run(js nats.JetStreamContext, name string, args ...string) error {
	cases := map[string]func(nats.JetStreamContext){
		"capturedLater": capturedLater, "immediateWrites": immediateWrites, "aliasedWrites": aliasedWrites,
		"capturedOnce": capturedOnce, "copiedCapture": copiedCapture, "namedAlias": namedAlias,
		"constrained": constrained, "literalAlias": literalAlias, "fallbackTrue": fallbackTrue,
		"fallbackFalse": fallbackFalse, "forwardTrue": forwardTrue, "forwardFalse": forwardFalse,
		"forwardIgnored": forwardIgnored, "crossInvoked": crossInvoked, "crossReplaced": crossReplaced,
		"crossForwarded": crossForwarded, "maybeWritesTrue": maybeWritesTrue, "maybeWritesFalse": maybeWritesFalse,
		"orderedWrites": orderedWrites, "orderedMaybeTrue": orderedMaybeTrue, "orderedMaybeFalse": orderedMaybeFalse,
	}
	if run := cases[name]; run != nil {
		if len(args) != 0 {
			return fmt.Errorf("%s takes no arguments", name)
		}
		run(js)
		return nil
	}
	if len(args) != 1 {
		return fmt.Errorf("%s requires one boolean", name)
	}
	cond, err := strconv.ParseBool(args[0])
	if err != nil {
		return err
	}
	switch name {
	case "fallbackUnknown":
		fallbackUnknown(js, cond)
	case "maybeWritesUnknown":
		maybeWritesUnknown(js, cond)
	case "orderedMaybeUnknown":
		orderedMaybeUnknown(js, cond)
	default:
		return fmt.Errorf("unknown executionflow case %q", name)
	}
	return nil
}
