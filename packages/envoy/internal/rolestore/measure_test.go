package rolestore_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
)

var measure = flag.Bool("measure", false, "run TestMeasureThePass, which takes some minutes and prints its times")

func late(to, from net.Conn, by time.Duration) {
	type piece struct {
		at   time.Time
		data []byte
	}
	line := make(chan piece, 1<<16)
	go func() {
		defer to.Close()
		for p := range line {
			<-time.NewTimer(time.Until(p.at)).C
			if _, err := to.Write(p.data); err != nil {
				return
			}
		}
	}()
	defer close(line)
	for {
		data := make([]byte, 64<<10)
		n, err := from.Read(data)
		if n > 0 {
			line <- piece{time.Now().Add(by), data[:n]}
		}
		if err != nil {
			return
		}
	}
}

func farther(t *testing.T, server string, by time.Duration) string {
	t.Helper()
	at, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	target := at.Host
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			hub, err := net.Dial("tcp", target)
			if err != nil {
				client.Close()
				continue
			}
			go late(hub, client, by/2)
			go late(client, hub, by/2)
		}
	}()
	at.Host = listener.Addr().String()
	return at.String()
}

// TestMeasureThePass prints how long a minute pass takes over 1,000 held roles with 60,000 waiting messages,
// where 100 of the holders are suspended, and when a lost push comes after three replicas have connected
// together. The first pass of a connection reads all waiting mail, and each has to end within 55 seconds.
func TestMeasureThePass(t *testing.T) {
	if !*measure {
		t.Skip("it runs with -measure alone")
	}
	const holders, suspended, each, limit = 1000, 100, 60, 55 * time.Second
	cluster, ctx := testnats.StartCluster(t, 3), t.Context()
	admin := testnats.Connect(t, cluster.Servers[0].URL(), nats.ReconnectBufSize(-1))
	rolestoretest.Provision(t, cluster, admin)
	rolestoretest.Private(t, admin)
	rolestoretest.WriterBack(t, admin, time.Hour)
	rolestoretest.Passed(t, admin, rolelease.Passes{Since: time.Now().Add(-time.Hour), Last: time.Now()})
	rolestoretest.Serve(t, admin, roles.Group{Side: roles.GroupService}, roles.Group{Side: roles.GroupService})
	logger, contextID := slog.New(slog.DiscardHandler), strings.Repeat("7", 64)
	engine := func(server string) (*roleservice.Engine, func()) {
		conn, err := nats.Connect(server, nats.NoReconnect(), nats.ReconnectBufSize(-1))
		if err != nil {
			t.Fatal(err)
		}
		signals := roleservice.NewSignals(metrics.New(), storetest.MarkOwner)
		stores, end, err := rolestore.Open(ctx, conn, conn, rolestore.NewSeen(time.Now), marks.Owners{storetest.MarkOwner: {}}, signals, logger)
		if err != nil {
			t.Fatal(err)
		}
		return roleservice.New(stores, roleservice.Options{Now: time.Now, Logger: logger, Signals: signals}), func() { end(); conn.Close() }
	}
	forEach := func(n int, do func(i int) error) {
		t.Helper()
		var work errgroup.Group
		work.SetLimit(64)
		for i := range n {
			work.Go(func() error { return do(i) })
		}
		if err := work.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	session, role := func(i int) string { return fmt.Sprintf("ses_%d", i) }, func(i int) string { return fmt.Sprintf("role-%d", i) }
	beat := func(i int) error {
		_, err := presence.Write(ctx, admin, session(i), native.Presence{
			SessionID: session(i), ClientInstanceID: "p1", Plugin: "test", PluginVersion: "1", MachineID: "machine", Host: "host", Dir: "/", Title: "agent",
		})
		return err
	}
	caller := func(session string) rolelease.Caller {
		return rolelease.Caller{Kind: rolelease.CallerSession, Session: session, Owner: storetest.MarkOwner, Context: contextID, Projects: []string{"ACME"}}
	}
	send := func(e *roleservice.Engine, i, n int) error {
		messageID, topic := fmt.Sprintf("m.%d.%d", i, n), contracts.RoleTopicPrefix+"ACME."+role(i)
		body, err := json.Marshal(contracts.Envelope{
			EventID: messageID, Source: "agent", SourceEventID: messageID, TraceID: messageID, SourceSession: "ses_sender", IssuedAt: time.Now().UnixMilli(),
			Topic: topic, DedupeKey: messageID, PayloadSummary: "waits", Payload: strings.Repeat("x", 1000),
		})
		if err != nil {
			return err
		}
		got, err := e.Send(ctx, caller("ses_sender"), roleservice.SendRequest{
			Role: role(i), Project: "ACME", ID: messageID, Origin: topic, Mode: native.RoleDeliveryOrdinary, Envelope: body,
		})
		if err == nil && got.EventID == "" {
			err = fmt.Errorf("the send %s hears %+v", messageID, got)
		}
		return err
	}

	filler, end := engine(cluster.Servers[0].URL())
	forEach(holders, func(i int) error {
		if err := beat(i); err != nil {
			return err
		}
		got := filler.Claim(ctx, caller(session(i)), native.RoleClaimRequest{Role: role(i), Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft})
		if got.Result != native.RoleClaimResultHeld {
			return fmt.Errorf("the claim of %s hears %+v", role(i), got)
		}
		return nil
	})
	forEach(holders*each, func(n int) error { return send(filler, n%holders, n/holders) })
	end()
	store := rolestoretest.MarksOver(t, admin)
	store.Complete(storetest.MarkOwner)

	for round, far := range []time.Duration{0, time.Millisecond, 2 * time.Millisecond} {
		forEach(holders, beat)
		for i := range suspended {
			store.Suspend(rolelease.MarkName{Owner: storetest.MarkOwner, Session: session(i)}, id.New(), time.Now())
		}
		one, end := engine(farther(t, cluster.Servers[1].URL(), far))
		for _, which := range []string{"first", "next"} {
			began := time.Now()
			err := one.Pass(ctx)
			took := time.Since(began)
			t.Logf("%v farther: the %s pass of a connection takes %v", far, which, took.Round(time.Millisecond))
			if err != nil || took > limit {
				t.Errorf("%v farther: the %s pass takes %v (%v)", far, which, took, err)
			}
		}
		end()

		forEach(holders, beat)
		sender, endSender := engine(cluster.Servers[0].URL())
		if err := send(sender, holders-1, each+round); err != nil {
			t.Fatal(err)
		}
		endSender()
		subject, err := native.SessionLiveSubject(session(holders-1), contextID)
		if err != nil {
			t.Fatal(err)
		}
		pushes := make(chan *nats.Msg, 100)
		sub, err := admin.ChanSubscribe(subject, pushes)
		if err != nil {
			t.Fatal(err)
		}
		if err := admin.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		var replicas errgroup.Group
		for _, server := range cluster.Servers {
			replica, end := engine(farther(t, server.URL(), far))
			replicas.Go(func() error { defer end(); return replica.Pass(context.WithoutCancel(ctx)) })
		}
		testwait.Receive(t, "the push that was lost", pushes)
		t.Logf("%v farther: three replicas connect together, and the push comes after %v", far, time.Since(began).Round(time.Millisecond))
		if err := replicas.Wait(); err != nil {
			t.Error(err)
		}
		if err := sub.Unsubscribe(); err != nil {
			t.Error(err)
		}
	}
}
