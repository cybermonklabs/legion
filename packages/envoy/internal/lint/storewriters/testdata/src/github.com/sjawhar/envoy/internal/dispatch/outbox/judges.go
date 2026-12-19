package outbox

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// ruleAtCallOf stands in for package api's: a capability judge names there the writer whose own
// write refuses, and runs nothing.
func ruleAtCallOf(code, detail string, rule any) any { return rule }

// judgeLens names the store's writer at call time.
func judgeLens(wider bool) any {
	if wider {
		return ruleAtCallOf("VISIBILITY_WIDER_THAN_PARENT", "the store's write refuses it", graphstore.Write) // allowed: a rule named at call time
	}
	return nil
}

// holdWriter hands the writer to a function that may run it.
func holdWriter() any {
	return hold("VISIBILITY_WIDER_THAN_PARENT", "held", graphstore.Write) // want `^storewriters: outbox/judges\.go#holdWriter writes the store \(graphstore\.Write at internal/dispatch/outbox/judges\.go:19\)`
}

func hold(_, _ string, writer any) any { return writer }
