//go:build unix

package proctest

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// ciEventsBytes is the byte limit of the tests' ENVOY_CI_EVENTS, within what a test server
// reserves for a file store.
const ciEventsBytes = 16 << 20

// CIEvents is the tests' one declaration of the CI lane's stream, ENVOY_CI_EVENTS (deployed, the
// hub's topology provisioning makes it and no program does): limits retention over
// notifications.ci.>, file storage, discard new, so a full stream refuses a publication and keeps
// each one it holds, a duplicate window of ENVOY_NOTIFICATIONS' 72 hours
// (contracts.DeliveryDuplicateWindow), and copies copies. The rig makes it beside the declaration's
// stores; a row that fills it lowers its limit. The hub's own declaration (topology.CIEventsStream)
// discards its oldest messages at its byte limit instead, so there a full stream stores each
// publication and refuses none; discard new here is what lets a row drive the lane's failure path
// that a stream's store refusal (bus.ErrCIStreamFull) takes.
func CIEvents(copies int) natsgo.StreamConfig {
	return natsgo.StreamConfig{
		Name:       bus.CIEventsStream,
		Subjects:   []string{bus.CISubjects + ".>"},
		Retention:  natsgo.LimitsPolicy,
		Storage:    natsgo.FileStorage,
		Replicas:   copies,
		Discard:    natsgo.DiscardNew,
		MaxBytes:   ciEventsBytes,
		Duplicates: contracts.DeliveryDuplicateWindow,
	}
}

// CIPublished is each message ENVOY_CI_EVENTS holds, in stream order, read with the stream's
// message get and no consumer.
func (r *Rig) CIPublished(t testing.TB) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := r.JS.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.CIEventsStream, err)
	}
	var messages []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.JS.GetMsg(bus.CIEventsStream, seq)
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, bus.CIEventsStream, err)
		}
		messages = append(messages, msg)
	}
	return messages
}

// Granted is the server of a rig whose processors connect as a NATS user of their own, holding
// exactly the grant the test gives it (NewGrantedRig); the rig's own connections are the server's
// admin's.
type Granted struct {
	Server       *testnats.Granted
	Seed, Public string
}

// Regrant gives the processors' user grant, as an operator who changes a user's grant does: the
// server keeps the connections and applies the grant to them.
func (g *Granted) Regrant(t testing.TB, grant natsgrant.Permissions) {
	t.Helper()
	g.Server.Regrant(t, testnats.GrantedUser{Public: g.Public, Grant: renderGrant(grant)})
}

// Setup is a ProcessorSetup that connects a processor as the granted user, with the processor's
// own reply inbox, through url, the server's own where empty.
func (g *Granted) Setup(setup ProcessorSetup) ProcessorSetup {
	if setup.URL == "" {
		setup.URL = g.Server.URL()
	}
	setup.Seed = g.Seed
	return setup
}

// renderGrant is grant as the test server's configuration holds it.
func renderGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// NewGrantedRig is NewRig on a server of the test's own whose processors connect as a user holding
// exactly grant (Granted.Setup), the stores, the fold's bucket, the notification stream and
// ENVOY_CI_EVENTS made by its admin.
func NewGrantedRig(t *testing.T, grant natsgrant.Permissions, options ...intaketest.Option) (*Rig, *Granted) {
	t.Helper()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: renderGrant(grant)})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	base := &intaketest.Rig{URL: server.AdminURL, Conn: admin, JS: js, Logs: &logtest.Buffer{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the lines the rig's receivers and processors wrote:\n%s", base.Logs.String())
		}
	})
	intaketest.MakeStores(t, admin, options...)
	return completeRig(t, base, 1, options...), &Granted{Server: server, Seed: seed, Public: public}
}
