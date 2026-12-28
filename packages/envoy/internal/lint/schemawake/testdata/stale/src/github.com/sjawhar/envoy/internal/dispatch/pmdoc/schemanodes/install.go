package schemanodes

import "github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"

// RegisterWake registers nothing.
func RegisterWake(hub *pglisten.Hub) <-chan struct{} { // want `^schemawake: schemanodes makes no Wake registration, and it makes one \(RegisterWake\): the installer loops on the wake, and a reinstall must not run in a Hub\.Handle handler$`
	return nil
}
