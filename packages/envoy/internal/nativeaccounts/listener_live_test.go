//go:build natslive

package nativeaccounts_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

// The rig's listener rows are Cipher's: a listener entry of BROKER_NATS_SERVICES is admitted under
// listener/<machine id> with natsgrant.Listener and the private projects' reads, and Dispatch's
// entry, whose user the listener beside envoy-dispatch connects as, under dispatch/<machine id>
// with natsgrant.Dispatch and the private projects' writes (natscallout's serviceGrant), each in
// CLIENTS, where INFRA-7057 spec v24 line 207 keeps the retained listener and Dispatch until the
// serving-account step. CLIENTS imports what those grants use of the stores and no more (v24 line
// 252): each service import is a subject one of the grants publishes, each stream import a subject
// one subscribes to, every subject a grant publishes into a store is carried by one import, and no
// two of CLIENTS' imports reach one subject, since nats-server forwards a publish once for each
// import it matches.
func TestTheRigsListenerRowsAreCiphersGrantsAndTheStoresTheyUse(t *testing.T) {
	t.Parallel()
	listener := nativeaccounts.ListenerEntry{MachineID: "rows-listener"}
	dispatch := nativeaccounts.ListenerEntry{MachineID: "rows-dispatch", Dispatch: true}
	wantListener := natsgrant.Listener(listener.MachineID)
	wantListener.Publish = append(wantListener.Publish, natsgrant.PrivateProjectsRead()...)
	wantDispatch := natsgrant.Dispatch(dispatch.MachineID)
	wantDispatch.Publish = append(wantDispatch.Publish, natsgrant.PrivateProjectsWrite()...)
	for _, row := range []struct {
		entry nativeaccounts.ListenerEntry
		name  string
		grant natsgrant.Permissions
	}{{listener, "listener/rows-listener", wantListener}, {dispatch, "dispatch/rows-dispatch", wantDispatch}} {
		if got := row.entry.Name(); got != row.name {
			t.Errorf("the entry %+v is admitted under %q, want %q", row.entry, got, row.name)
		}
		if got := row.entry.Grant(); !reflect.DeepEqual(got, row.grant) {
			t.Errorf("the entry %+v holds %+v, want Cipher's %+v", row.entry, got, row.grant)
		}
	}

	crossings := nativeaccounts.ListenerCrossings(nil, listener, dispatch)
	var publish, subscribe []string
	for _, entry := range []nativeaccounts.ListenerEntry{listener, dispatch} {
		grant := entry.Grant()
		publish, subscribe = append(publish, grant.Publish...), append(subscribe, grant.Subscribe...)
	}
	covered := func(subject string, by []string) bool {
		return slices.ContainsFunc(by, func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) })
	}
	var imported []string
	for _, c := range crossings {
		if c.Into != nativeaccounts.ClientsAccount || c.Served || c.Case || c.Addition {
			t.Errorf("the listener's crossing %+v is no row of a store account into %s", c, nativeaccounts.ClientsAccount)
		}
		if c.Delivered && !covered(c.Subject, subscribe) || !c.Delivered && !covered(c.Subject, publish) {
			t.Errorf("CLIENTS imports %s (delivered %t), which no listener grant uses", c.Subject, c.Delivered)
		}
		if !c.Delivered {
			imported = append(imported, c.Subject)
		}
	}
	var uncarried []string
	for _, subject := range publish {
		if !covered(subject, imported) && !slices.Contains(uncarried, subject) {
			uncarried = append(uncarried, subject)
		}
	}
	unfollow, err := listenerwire.CatchupDispatchUnfollowSubject(bus.ListenerSpelling(dispatch.MachineID))
	if err != nil {
		t.Fatalf("Dispatch's unfollow subject: %v", err)
	}
	follows, err := listenerwire.CatchupDispatchFollowsSubject(bus.ListenerSpelling(dispatch.MachineID))
	if err != nil {
		t.Fatalf("Dispatch's followers subject: %v", err)
	}
	// notifications.> crosses as the listener's stream subjects, each its own import, and the rest of
	// Dispatch's grant reaches no store: catch-up answers its follow reads from the Serving account,
	// and the agent stream's controls and the document rooms are core subjects inside CLIENTS.
	want := []string{bus.NotificationTopicPrefix + ">", contracts.AgentStreamControlSubject("*"), bus.RoomSubjectPrefix + ">", unfollow, follows}
	if !slices.Equal(uncarried, want) {
		t.Errorf("the listener grants' subjects no one import carries are %q, want exactly %q", uncarried, want)
	}
	from := map[string][]string{}
	for _, c := range crossings {
		from[c.Subject] = append(from[c.Subject], c.From)
	}
	for _, subject := range bus.StreamCarriedSubjects() {
		if !natsserver.SubjectMatchesFilter(subject, bus.NotificationTopicPrefix+">") {
			continue
		}
		if got := from[subject]; !slices.Equal(got, []string{nativeaccounts.NotificationsAccount}) {
			t.Errorf("CLIENTS imports the listener's stream subject %s from %v, want from %s alone", subject, got, nativeaccounts.NotificationsAccount)
		}
	}
	if got := from["$KV."+bus.InterestBucket+".>"]; !slices.Equal(got, []string{nativeaccounts.StoreAccount}) {
		t.Errorf("CLIENTS imports the interest bucket's keys from %v, want from %s alone", got, nativeaccounts.StoreAccount)
	}
	if got := from["_INBOX.>"]; !slices.Equal(slices.Sorted(slices.Values(got)), []string{nativeaccounts.NotificationsAccount, nativeaccounts.StoreAccount}) {
		t.Errorf("CLIENTS takes the push deliveries on _INBOX.> from %v, want from each account that holds a store the listener reads", got)
	}

	var clients []nativeaccounts.Crossing
	for _, c := range append(nativeaccounts.Crossings(nativeaccounts.FanoutAccount, nil, 0, nil), crossings...) {
		if c.Into == nativeaccounts.ClientsAccount && !c.Delivered {
			clients = append(clients, c)
		}
	}
	for i, a := range clients {
		for _, b := range clients[i+1:] {
			if natsserver.SubjectsCollide(a.Subject, b.Subject) {
				t.Errorf("CLIENTS imports %s from %s and %s from %s, which reach one subject", a.Subject, a.From, b.Subject, b.From)
			}
		}
	}
}

// A layout whose listener entry names a machine id Cipher refuses in BROKER_NATS_SERVICES
// (natsgrant.ServiceMachineID) renders nothing, since no listener of such an entry is admitted;
// one of a machine id Cipher takes renders.
func TestALayoutRefusesAListenerEntryOfAMachineIDCipherRefuses(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"", "has space", "a.b*", "a/b"} {
		l := layout(t, nativeaccounts.FanoutAccount)
		l.Listeners = []nativeaccounts.ListenerEntry{{MachineID: id}}
		if accounts, err := nativeaccounts.Accounts(l); err == nil {
			t.Errorf("a listener entry of machine id %q rendered a layout of %d bytes, want it refused", id, len(accounts))
		}
	}
	l := layout(t, nativeaccounts.FanoutAccount)
	l.Listeners = []nativeaccounts.ListenerEntry{{MachineID: "host.example.internal"}, {MachineID: "rows-dispatch", Dispatch: true}}
	if _, err := nativeaccounts.Accounts(l); err != nil {
		t.Fatalf("a layout of a listener entry and Dispatch's: %v", err)
	}
}

// Each listener entry of the rig (fanouttest.RigListener, fanouttest.RigDispatchListener) dials in
// as a production listener does, user service with its projected token, and the rig's callout
// admits it into CLIENTS under its entry's name. Across CLIENTS' imports it reads
// ENVOY_NOTIFICATIONS' information in NOTIFICATIONS, writes and watches a key of its interest bucket
// in STORE, and the rig listener stores a notification, takes it through its durable's push
// delivery and acknowledges it, and pulls it through a session consumer. Each holds its own grant
// and no more: the rig listener is refused Dispatch's lane, which its grant denies, and the
// document rooms, which Dispatch's alone holds, and the listener on Dispatch's grant a session
// consumer's pull.
func TestTheRigsListenerEntriesDialIntoClientsAndReachTheirStores(t *testing.T) {
	t.Parallel()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	if err := bustest.Provision(ops.AccountConn(nativeaccounts.StoreAccount), 3); err != nil {
		t.Fatalf("provision the listener's buckets in %s: %v", nativeaccounts.StoreAccount, err)
	}
	ctx := testnats.Context(t)

	for _, entry := range []nativeaccounts.ListenerEntry{fanouttest.RigListener, fanouttest.RigDispatchListener} {
		conn := rig.ConnectListener(t, 1, entry)
		account, user := admitted(t, rig.Servers[1], conn.Opts.Name)
		if account != nativeaccounts.ClientsAccount || user != entry.Name() {
			t.Fatalf("%s's connection sits in %q as %q, want %s as its entry's name", entry.Name(), account, user, nativeaccounts.ClientsAccount)
		}

		info, err := conn.Request("$JS.API.STREAM.INFO."+bus.Stream, nil, 10*time.Second)
		if err != nil {
			t.Fatalf("%s reads %s's information: %v", entry.Name(), bus.Stream, err)
		}
		var stream struct {
			Config struct{ Name string } `json:"config"`
		}
		if err := json.Unmarshal(info.Data, &stream); err != nil || stream.Config.Name != bus.Stream {
			t.Fatalf("%s's read of %s's information answered %s, %v", entry.Name(), bus.Stream, info.Data, err)
		}

		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open %s's JetStream: %v", entry.Name(), err)
		}
		interests, err := js.KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("%s opens %s: %v", entry.Name(), bus.InterestBucket, err)
		}
		key := "listener-row." + entry.MachineID
		watch, err := interests.Watch(key)
		if err != nil {
			t.Fatalf("%s watches %s's key %s: %v", entry.Name(), bus.InterestBucket, key, err)
		}
		t.Cleanup(func() { _ = watch.Stop() })
		if _, err := interests.Put(key, []byte(entry.Name())); err != nil {
			t.Fatalf("%s puts %s's key %s: %v", entry.Name(), bus.InterestBucket, key, err)
		}
		watched(t, watch, entry.Name())
	}

	listener := rig.ConnectListener(t, 1, fanouttest.RigListener)
	js, err := listener.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the rig listener's JetStream: %v", err)
	}
	const sid = "ses_listener_row"
	subject := "notifications.agent." + sid
	durable := bus.ListenerDurable(fanouttest.RigListener.MachineID)
	pushed := make(chan *natsgo.Msg, 1)
	sub, err := js.Subscribe(subject, func(msg *natsgo.Msg) { pushed <- msg }, natsgo.Durable(durable), natsgo.ManualAck(), natsgo.DeliverNew(), natsgo.BindStream(bus.Stream))
	if err != nil {
		t.Fatalf("the rig listener binds its durable %s: %v", durable, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	pull, err := js.PullSubscribe(subject, sid, natsgo.BindStream(bus.Stream))
	if err != nil {
		t.Fatalf("the rig listener makes the session consumer %s: %v", sid, err)
	}
	ack := stored(t, listener, subject, msgID("listener-row"), []byte(`{"listener":"row"}`))
	select {
	case msg := <-pushed:
		if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
			t.Fatalf("the rig listener acknowledges its durable's delivery: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("the rig listener's durable %s delivered nothing of the notification at %d", durable, ack.Sequence)
	}
	fetched, err := pull.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(fetched) != 1 {
		t.Fatalf("the rig listener pulls the session consumer %s: %d messages, %v", sid, len(fetched), err)
	}
	if err := fetched[0].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatalf("the rig listener acknowledges the session consumer's message: %v", err)
	}
	for _, consumer := range []string{durable, sid} {
		info, err := js.ConsumerInfo(bus.Stream, consumer)
		if err != nil || info.AckFloor.Stream != ack.Sequence {
			t.Fatalf("%s's ack floor after the rig listener's acknowledgement: %+v, %v; want %d", consumer, info, err, ack.Sequence)
		}
	}
	refused(t, listener, bus.DispatchTopicPrefix+"listener-row")
	refused(t, listener, bus.RoomSubjectPrefix+"listener-row")
	refused(t, rig.ConnectListener(t, 1, fanouttest.RigDispatchListener), "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+sid)
}

// watched waits for watch's first value of the key put as value.
func watched(t *testing.T, watch natsgo.KeyWatcher, value string) {
	t.Helper()
	ctx := testnats.Context(t)
	for {
		select {
		case entry := <-watch.Updates():
			if entry != nil && string(entry.Value()) == value {
				return
			}
		case <-ctx.Done():
			t.Fatalf("the watch of %s delivered no put of %q", value, value)
		}
	}
}

// admitted are the account and the user server's monitor names for its client connection named
// name, as /connz?auth=true reports them: for a client its auth callout admitted, the name the
// callout gave it.
func admitted(t *testing.T, server *testnats.Server, name string) (account, user string) {
	t.Helper()
	ctx := testnats.Context(t)
	found := testwait.Until(t, "the monitor of "+server.Name()+" to list the connection "+name, func() ([2]string, bool) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.MonitorURL()+"/connz?auth=true&limit=1024", nil)
		if err != nil {
			t.Fatalf("build the /connz request: %v", err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return [2]string{err.Error()}, false
		}
		defer response.Body.Close()
		var connz struct {
			Connections []struct {
				Name    string `json:"name"`
				User    string `json:"authorized_user"`
				Account string `json:"account"`
			} `json:"connections"`
		}
		if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
			return [2]string{err.Error()}, false
		}
		for _, c := range connz.Connections {
			if c.Name == name {
				return [2]string{c.Account, c.User}, true
			}
		}
		return [2]string{"no such connection"}, false
	})
	return found[0], found[1]
}
