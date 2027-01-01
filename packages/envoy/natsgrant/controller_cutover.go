package natsgrant

import "github.com/sjawhar/envoy/internal/bus"

// ControllerCutoverOperator is the grant of the operator who makes the cutover's requests to one
// Dispatch worker (bus.ControllerProjectionOperatorPrefix) and reads their answers
// (bus.ControllerProjectionReplyPrefix). It is the only writer of that request family
// (protectedFamilies): no listener and no Dispatch grant publishes there.
func ControllerCutoverOperator() Permissions {
	return built(Permissions{
		Publish:   []string{bus.ControllerProjectionOperatorPrefix + "*"},
		Subscribe: []string{bus.ControllerProjectionReplyPrefix + "*"},
	})
}
