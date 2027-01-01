package testnatscallout

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

// ProvisionRoleStores gives the hub what the role service opens and does not create: each of its stores that the hub
// lacks, the records that say who serves a role, and a synced list with no private project. The role service serves the
// roles of project that served names, and the listener every other role.
func (h *Hub) ProvisionRoleStores(t testing.TB, admin *nats.Conn, project string, served ...string) {
	t.Helper()
	rolestoretest.ProvisionMissing(t, &testnats.Cluster{Servers: []*testnats.Server{h.server}}, admin)
	listener := roles.Group{Side: roles.GroupListener}
	small := listener
	for _, name := range served {
		role, err := rolelease.NewRole(project, name)
		if err != nil {
			t.Fatalf("testnatscallout: a role for the role service to serve: %v", err)
		}
		small.Side, small.Roles = roles.GroupService, append(small.Roles, role.Key())
	}
	rolestoretest.Serve(t, admin, small, listener)
	rolestoretest.Private(t, admin)
}
