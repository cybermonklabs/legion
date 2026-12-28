package schemanodes

import "github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"

// RegisterWake registers the schema channel on the shared listener.
func RegisterWake(hub *pglisten.Hub) <-chan struct{} {
	return hub.Wake(Channel) // allowed: the package's one Wake
}
