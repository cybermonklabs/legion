//go:build !testhooks

package docs

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func (TestHooks) state() *testHooks { return nil }

func (Deps) roomFaults() *roombus.Faults { return nil }

func (*Service) parkCompactions(*PgVersioned) {}

type quiesceState struct{}

func (*quiesceState) active() bool { return false }
