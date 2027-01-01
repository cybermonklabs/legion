// Package roleresolutiontest is the test kit of roleresolution: the listener's role and session
// registries (internal/store, internal/session), opened on a test's NATS server through
// internal/listenertest, for the tests of code outside Envoy's tree that resolve a role's holder,
// such as Dispatch's outbox tests. It holds only aliases and forwarders, so those packages stay
// the one place each registry is described and changed.
package roleresolutiontest

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

// Registry is internal/store.Registry: the listener's interest and role claim buckets, through
// which a test claims a role as a session's plugin does.
type Registry = store.Registry

// RoleReleaseAuthority is internal/store.RoleReleaseAuthority: what a test may release a role's
// claim under.
type RoleReleaseAuthority = store.RoleReleaseAuthority

// SessionRegistry is internal/session.SessionRegistry: the listener's session registry, through
// which a test registers a session as its plugin does.
type SessionRegistry = session.SessionRegistry

type (
	RegistryOption        = store.OpenOption
	SessionRegistryOption = session.SessionRegistryOption
)

// DeliveryConsumer is the delivery a session registers when it reads its consumer itself.
const DeliveryConsumer = session.DeliveryConsumer

// OpenRoleRegistry forwards to internal/listenertest.OpenRoleRegistry: the registry stops its
// watchers when the test ends.
func OpenRoleRegistry(t testing.TB, conn *natsgo.Conn, opts ...RegistryOption) *Registry {
	t.Helper()
	return listenertest.OpenRoleRegistry(t, conn, opts...)
}

// OpenSessionRegistry forwards to internal/listenertest.OpenSessionRegistry: the registry stops its
// watcher when the test ends.
func OpenSessionRegistry(t testing.TB, conn *natsgo.Conn, opts ...SessionRegistryOption) *SessionRegistry {
	t.Helper()
	return listenertest.OpenSessionRegistry(t, conn, opts...)
}

// WithRequestWait bounds each request that opening the role registry sends.
func WithRequestWait(d time.Duration) RegistryOption {
	return store.WithRequestWait(d)
}

func WithSessionRequestWait(d time.Duration) SessionRegistryOption {
	return session.WithSessionRequestWait(d)
}

// WithSessionClock dates and judges the registry's registrations on now.
func WithSessionClock(now func() time.Time) SessionRegistryOption {
	return session.WithSessionClock(now)
}

// RoleClaimKeyOf is the key of role's claim in the role claim bucket.
func RoleClaimKeyOf(role string) string {
	return store.RoleClaimKeyOf(role)
}
