package rolestore_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALookAtAHubWithoutARoleServiceWritesNoErrorLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "test-machine", time.Hour)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	if read, err := rolestore.NewGroupReader(func() *nats.Conn { return conn }).ReadGroup(testwait.Context(t), bus.RoleGroupRest); err == nil {
		t.Fatalf("the reader finds %+v on a hub without a role service", read)
	}
	if others, err := rolestore.HasOtherStores(testwait.Context(t), conn); others || err != nil {
		t.Fatalf("the hub has another store of the role service: %t, %v", others, err)
	}
	if got := lines.APIErrors(t); len(got) != 0 {
		t.Errorf("one look wrote %d error lines: %v", len(got), got)
	}
}
