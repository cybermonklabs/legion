//go:build unix

package fanouttest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/topology"
)

// LiftControlByteLimit takes ENVOY_CONTROL's byte limit away as the operators ops, as an operator
// gives the full stream room: it takes writes again and keeps every message it held.
func LiftControlByteLimit(t testing.TB, ops Operators) {
	t.Helper()
	config := configOf(t, ops, topology.ControlStream)
	config["max_bytes"] = json.RawMessage("-1")
	apiRequest(t, ops.Conn(topology.ControlStream), "$JS.API.STREAM.UPDATE."+topology.ControlStream, config)
}
