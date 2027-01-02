package testnatscallout

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ProvisionRoleStores gives the hub what the role service opens and does not create: each of its stores that the hub
// lacks, the records that say that the service serves every role, and a synced list with no private project.
func (h *Hub) ProvisionRoleStores(t testing.TB, admin *nats.Conn) {
	t.Helper()
	rolestoretest.ProvisionMissing(t, &testnats.Cluster{Servers: []*testnats.Server{h.server}}, admin)
	service := roles.Group{Side: roles.GroupService}
	rolestoretest.Serve(t, admin, service, service)
	rolestoretest.Private(t, admin)
}
