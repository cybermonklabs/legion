// Package listenertest is the public form of internal/listenertest, for the tests of code outside
// Envoy's tree, such as Dispatch's: a listener process on the test's own NATS server, and a stand-in
// for a session's client. It holds only aliases and forwarders, so internal/listenertest stays the
// one place they are described and changed.
//
// Under go test, Start builds the listener's binary, and fails in a package whose TestMain does not
// go through listenerservertest.Main or listenerservertest.Run, which remove that binary. A
// listener of listenerservertest runs on a NATS server of its own instead of the test's.
package listenertest

import (
	"testing"

	nats "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
)

type (
	Listener = listenertest.Listener
	Options  = listenertest.Options
	Rule     = listenertest.Rule
	StandIn  = listenertest.StandIn
)

var Done Rule = listenertest.Done

func Start(t testing.TB, options Options) *Listener {
	t.Helper()
	return listenertest.Start(t, options)
}

func StartStandIn(t testing.TB, conn *nats.Conn, sessionID string, rule Rule) *StandIn {
	t.Helper()
	return listenertest.StartStandIn(t, conn, sessionID, rule)
}
