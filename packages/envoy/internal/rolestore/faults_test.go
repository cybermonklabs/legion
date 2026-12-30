package rolestore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var errNobodyKnows = errors.New("nobody can say what the record holds")

func public(ctx context.Context, stores roleservice.Stores, project string) error {
	if stores.Projects.Public(ctx, project) == rolelease.Unknown {
		return errNobodyKnows
	}
	return nil
}

func isHeld(ctx context.Context, stores roleservice.Stores, key string) error {
	record, err := stores.Leases.Read(ctx, key)
	if err == nil && !bytes.Equal(record.Value, storetest.Record("held")) {
		err = fmt.Errorf("the lease is read as %+v", record)
	}
	return err
}

type again struct {
	stream string
	act    func(ctx context.Context, stores roleservice.Stores) error
}

func heard(result, want string) error {
	switch result {
	case want:
		return nil
	case rolelease.SendUnavailable:
		return errNobodyKnows
	}
	return fmt.Errorf("it is answered %q, want %q", result, want)
}

func writeOnce(t *testing.T, stores roleservice.Stores) map[string]again {
	t.Helper()
	const topic = "notifications.role.ACME.planner"
	planner := rolelease.Role{Project: "ACME", Name: "planner"}
	world := func() *storetest.World {
		w := storetest.NewWorldOn(time.Now)
		w.Private("ACME", rolelease.Yes)
		w.Seen("ses_old", "p1")
		w.Seen("ses_new", "p1")
		return w
	}
	by := func(session string) rolelease.Caller {
		return rolelease.Caller{Kind: rolelease.CallerSession, Principal: "ann", Session: session, Projects: []string{"ACME"}}
	}
	claims := func(ctx context.Context, e *roleservice.Engine, session, role string) (uint64, error) {
		ask := native.RoleClaimRequest{Role: role, Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeHard}
		if session == "ses_new" {
			ask.PreviousSessionID = "ses_old"
		}
		got := e.Claim(ctx, by(session), ask)
		return got.HolderEpoch, heard(got.Result, native.RoleClaimResultHeld)
	}
	sends := func(ctx context.Context, e *roleservice.Engine, id, want string) error {
		body, err := json.Marshal(contracts.Envelope{
			EventID: id, Source: "agent", SourceEventID: id, TraceID: id, SourceSession: "ses_sender", IssuedAt: 1, Topic: topic, DedupeKey: id, PayloadSummary: "waits",
		})
		if err != nil {
			return err
		}
		got, err := e.Send(ctx, by("ses_sender"), roleservice.SendRequest{Role: planner.Name, Project: planner.Project, ID: id, Origin: topic, Mode: native.RoleDeliveryOrdinary, Envelope: body})
		if err != nil {
			return err
		}
		return heard(got.Result, want)
	}
	must := func(step string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	ctx := testwait.Context(t)

	links := world()
	linking := func(stores roleservice.Stores) *roleservice.Engine {
		mine := links.Stores()
		mine.Links = stores.Links
		return links.EngineOn(mine)
	}
	for _, claim := range [][2]string{{"ses_old", "planner"}, {"ses_old", "critic"}, {"ses_new", "planner"}} {
		_, err := claims(ctx, linking(stores), claim[0], claim[1])
		must("the claim of "+claim[1]+" by "+claim[0], err)
	}

	ended := world()
	ending := func(stores roleservice.Stores) *roleservice.Engine {
		mine := ended.Stores()
		mine.Outcomes = stores.Outcomes
		return ended.EngineOn(mine)
	}
	epoch, err := claims(ctx, ending(stores), "ses_new", "planner")
	must("the claim before the end", err)
	must("the send that ends", sends(ctx, ending(stores), "ended", rolelease.SendDelivered))
	held := native.HeldRole{Role: planner.Name, Project: planner.Project, HolderEpoch: epoch}
	page := ending(stores).Page(ctx, by("ses_new"), native.RoleCatchupRequest{HeldRole: held})
	if len(page.Copies) != 1 {
		t.Fatalf("the holder reads %+v, want one message", page)
	}
	refused := ending(stores).Refuse(ctx, by("ses_new"), native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq}, Reason: native.DeadLetterReason{Kind: "unreadable"},
	})
	must("the end", heard(refused.Result, native.RoleEndResultDone))

	first, lost := world(), world()
	storing := func(w *storetest.World, stores roleservice.Stores) *roleservice.Engine {
		mine := w.Stores()
		mine.Mail = stores.Mail
		return w.EngineOn(mine)
	}
	for _, w := range []*storetest.World{first, lost} {
		_, err := claims(ctx, storing(w, stores), "ses_new", "planner")
		must("the claim before the copy", err)
	}
	must("the send whose copy stays", sends(ctx, storing(first, stores), "waiting", rolelease.SendDelivered))

	return map[string]again{
		"a claim that writes a link": {linksStream, func(ctx context.Context, stores roleservice.Stores) error {
			_, err := claims(ctx, linking(stores), "ses_new", "critic")
			return err
		}},
		"a send whose message has ended": {outcomesStream, func(ctx context.Context, stores roleservice.Stores) error {
			return sends(ctx, ending(stores), "ended", rolelease.SendEnded)
		}},
		"a send whose copy is stored": {topology.RoleMailStreamOf(planner.Project, planner.Name).Name(), func(ctx context.Context, stores roleservice.Stores) error {
			return sends(ctx, storing(lost, stores), "waiting", rolelease.SendDelivered)
		}},
	}
}

// The server says "not found" for a record in a block that it cannot open. A role whose lease is read that
// way has a holder, and the same holds for each other record: none is written over, and no message is stored a
// second time. The byte limit gives small blocks, so that four fillers close the one with the records.
func TestARecordThatCannotBeReadIsNotAbsent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	const broken = 2
	r := start(t)
	mail := topology.RoleMailStreamOf("ACME", "planner")
	streams := []string{leasesStream, groupsStream, presenceStream, projectsStream, marksStream, linksStream, outcomesStream, mail.Name()}
	for _, stream := range streams {
		small := rolestoretest.Configs()[stream]
		small.MaxBytes = 100_000
		rolestoretest.Delete(t, r.conn, stream)
		rolestoretest.Make(t, r.cluster, r.conn, small)
	}
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", storetest.Record("held"))
	r.put(t, bus.RoleLeasesBucket, "ACME.architect", storetest.Record("held"))
	r.serve(t, roleservice.Groups{Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideService}})
	r.seen(t, "ses_1", "p1")
	r.put(t, bus.PrivateProjectsBucket, "ACME", []byte("private"))
	suspended := rolelease.MarkName{Owner: storetest.MarkOwner, Session: "ses_1"}
	rolestoretest.MarksOver(t, r.conn).Suspend(suspended, strings.Repeat("a", 32), time.Now())

	before := map[string]uint64{}
	for _, stream := range streams {
		before[stream] = r.last(t, stream)
	}
	acts := writeOnce(t, r.open(t, r.client(t, r.cluster.URL())))
	for name, again := range acts {
		if r.last(t, again.stream) == before[again.stream] {
			t.Fatalf("%s: the first one stored nothing in %s", name, again.stream)
		}
	}

	var blocks []string
	for _, stream := range streams {
		bucket, kv := strings.CutPrefix(stream, "KV_")
		for n := range 4 {
			if kv {
				r.put(t, bucket, "filler", make([]byte, 10_000))
			} else if _, err := r.cluster.JetStream(t).Publish(fmt.Sprintf("%sACME.filler.%d", mail.Prefix(), n), make([]byte, 10_000)); err != nil {
				t.Fatal(err)
			}
		}
		if stream == projectsStream {
			r.put(t, bucket, bus.PrivateProjectsSyncedKey, nil)
		}
		blocks = append(blocks, filepath.Join(r.cluster.Servers[broken].StoreDir(), "jetstream", "$G", "streams", stream, "msgs", "1.blk"))
	}
	r.spoil(t, leasesStream, "ACME.architect", "an error")
	stored := func() {
		js := r.cluster.JetStream(t)
		for _, stream := range streams {
			info, err := js.StreamInfo(stream)
			if err != nil {
				t.Fatal(err)
			}
			r.cluster.AwaitStreamStored(t, "$G", stream, 3, info.State.LastSeq)
		}
	}
	chmod := func(mode os.FileMode) {
		for _, block := range blocks {
			if err := os.Chmod(block, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	stored()
	r.cluster.Servers[broken].Stop(t)
	chmod(0)
	r.cluster.Servers[broken].Start(t)
	r.cluster.AwaitReady(t)
	stored()
	for _, stream := range streams {
		r.cluster.MoveStreamLeader(t, stream, broken)
	}

	stores := r.open(t, r.client(t, r.cluster.URL()))
	reads := map[string]func(ctx context.Context) error{
		"the lease":                 func(ctx context.Context) error { return isHeld(ctx, stores, "ACME.reviewer") },
		"the lease under an answer": func(ctx context.Context) error { return isHeld(ctx, stores, "ACME.architect") },
		"the groups":                func(ctx context.Context) error { _, err := stores.Groups.Read(ctx); return err },
		"the presence": func(ctx context.Context) error {
			answer, err := stores.Presence.Read(ctx, "ses_1", "p1")
			if err == nil && answer.Seen.IsZero() {
				t.Errorf("the presence is read as %+v", answer)
			}
			if outage := new(presence.Outage); errors.As(err, &outage) {
				return errNobodyKnows
			}
			return err
		},
		"the project": func(ctx context.Context) error { return public(ctx, stores, "ACME") },
		"the mark": func(ctx context.Context) error {
			mark, err := stores.Marks.Read(ctx, suspended)
			if err == nil && mark == (rolelease.Mark{Spoiled: true}) {
				return errNobodyKnows
			}
			return err
		},
	}
	if all, err := stores.Marks.All(testwait.Context(t)); err != nil || !maps.Equal(all.Marks, map[rolelease.MarkName]rolelease.Mark{suspended: {Spoiled: true}}) {
		t.Errorf("the marks are listed as %+v (%v), want the one as spoiled", all, err)
	}
	for name, read := range reads {
		if err := read(testwait.Context(t)); !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, errNobodyKnows) {
			t.Errorf("%s in a block that does not open: %v", name, err)
		}
	}
	for name, again := range acts {
		last := r.last(t, again.stream)
		if err := again.act(testwait.Context(t), stores); !errors.Is(err, errNobodyKnows) {
			t.Errorf("%s, with its record in a block that does not open: %v", name, err)
		}
		if after := r.last(t, again.stream); after != last {
			t.Errorf("%s wrote beside the record that nobody can read: %s went from %d to %d", name, again.stream, last, after)
		}
	}
	if record, err := stores.Leases.Read(testwait.Context(t), "nobody"); err != nil || record.Found {
		t.Errorf("a key that nobody wrote is read as %+v (%v), want none", record, err)
	}
	world := storetest.NewWorldOn(time.Now)
	mine := world.Stores()
	mine.Leases = stores.Leases
	last := r.last(t, leasesStream)
	architect := native.RoleClaimRequest{Role: "architect", Project: "ACME", ClientInstanceID: "p1", Mode: native.RoleClaimModeSoft}
	if got := world.EngineOn(mine).Claim(testwait.Context(t), agent("ses_2"), architect); got.Result != native.RoleClaimResultUnavailable {
		t.Errorf("a claim of the role under an answer hears %+v, want unavailable", got)
	}
	if after := r.last(t, leasesStream); after != last {
		t.Errorf("the claim wrote: the stream went from %d to %d", last, after)
	}
	chmod(0o640)
	for name, read := range reads {
		if err := read(testwait.Context(t)); err != nil {
			t.Errorf("%s once its block opens again: %v", name, err)
		}
	}
	for name, again := range acts {
		if err := again.act(testwait.Context(t), stores); err != nil {
			t.Errorf("%s once its block opens again: %v", name, err)
		}
	}
}

// The list of a session's presences comes empty from another store, while the record of the session stands.
func TestAPresenceThatSeemsMissingIsLookedUpAgain(t *testing.T) {
	r := start(t)
	r.seen(t, "ses_1", "p1")
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+presenceStream)
	stores := r.openWith(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), nil, slog.New(slog.DiscardHandler))
	runs := func(when string) {
		t.Helper()
		if got, err := stores.Presence.Read(testwait.Context(t), "ses_1", "p1"); err != nil || got.Seen.IsZero() {
			t.Errorf("%s the wrong list the presence is %+v (%v)", when, got, err)
		}
	}
	runs("before")
	relay.Misdirect(0, 1, "$JS.API.STREAM.INFO."+outcomesStream)
	if got, err := stores.Presence.Read(testwait.Context(t), "ses_1", "p1"); err == nil && got.Seen.IsZero() {
		t.Errorf("a session at work counts as gone: %+v", got)
	}
	if relay.Sent() == 0 {
		t.Fatal("nobody asked for the list")
	}
	runs("after")
}

type result struct {
	what string
	took time.Duration
	err  error
}

// Without a leader each call ends within its limit, and it works again once there is one. The leader stops
// last: with another follower still there it could hand its lead to the server that is left, which would
// lead on until it notices that it is alone.
func TestAStreamWithoutALeader(t *testing.T) {
	r := start(t)
	rolestoretest.Private(t, r.conn)
	var opened []roleservice.Stores
	for _, server := range r.cluster.Servers {
		opened = append(opened, r.open(t, r.client(t, server.URL())))
	}
	info := testnats.AwaitStreamCopies(t, r.js, leasesStream, 3)
	stopped := []int{r.cluster.Member(info.Cluster.Replicas[0].Name), r.cluster.Member(info.Cluster.Leader)}
	kept := r.cluster.Member(info.Cluster.Replicas[1].Name)
	left, stores := r.cluster.MemberJetStream(t, kept), opened[kept]
	for _, member := range stopped {
		r.cluster.Servers[member].Stop(t)
	}
	testwait.Until(t, "the server that is left to have no leader", func() (string, bool) {
		info, err := left.StreamInfo(leasesStream, nats.MaxWait(200*time.Millisecond))
		if err != nil {
			return err.Error(), true
		}
		return info.Cluster.Leader, info.Cluster.Leader == ""
	})

	calls := map[string]func(ctx context.Context) error{
		"read a lease":  func(ctx context.Context) error { _, err := stores.Leases.Read(ctx, "ACME.reviewer"); return err },
		"list the keys": func(ctx context.Context) error { _, err := stores.Leases.Keys(ctx, ">"); return err },
		"write a lease": func(ctx context.Context) error {
			_, err := stores.Leases.Write(ctx, "ACME.architect", storetest.Record("held"), 0)
			return err
		},
		"read the copy": func(ctx context.Context) error { _, err := stores.Held.All(ctx); return err },
		"store a notice": func(ctx context.Context) error {
			return stores.Notices.Store(ctx, storetest.NoticeSubject, "notice.role.1", nil)
		},
	}
	others := map[string]func(ctx context.Context) error{
		"read the groups":    func(ctx context.Context) error { _, err := stores.Groups.Read(ctx); return err },
		"read a presence":    func(ctx context.Context) error { _, err := stores.Presence.Read(ctx, "ses_1", "p1"); return err },
		"list the presences": func(ctx context.Context) error { _, err := stores.Presence.Known(ctx); return err },
		"read a mark": func(ctx context.Context) error {
			_, err := stores.Marks.Read(ctx, rolelease.MarkName{Owner: storetest.MarkOwner, Session: "ses_1"})
			return err
		},
		"list the marks":  func(ctx context.Context) error { _, err := stores.Marks.All(ctx); return err },
		"judge a project": func(ctx context.Context) error { return public(ctx, stores, "ACME") },
	}
	all, ended := maps.Clone(calls), make(chan result, len(calls)+len(others))
	maps.Copy(all, others)
	for name, call := range all {
		go func() {
			started := time.Now()
			err := call(testwait.Context(t))
			ended <- result{name, time.Since(started), err}
		}()
	}
	for range all {
		got := testwait.Receive(t, "a call without a leader to end", ended)
		if _, fails := calls[got.what]; fails && got.err == nil {
			t.Errorf("%s: it worked without a leader", got.what)
		}
		if got.took > 6*time.Second {
			t.Errorf("%s: without a leader it took %s", got.what, got.took)
		}
	}
	for _, member := range stopped {
		r.cluster.Servers[member].Start(t)
	}
	r.cluster.AwaitReady(t)
	for name, call := range all {
		testwait.Until(t, name+": to work once there is a leader", func() (error, bool) {
			err := call(testwait.Context(t))
			return err, err == nil
		})
	}
	testwait.Until(t, "the copy to be whole again", func() (error, bool) {
		all, err := stores.Held.All(testwait.Context(t))
		if _, there := all["ACME.architect"]; err == nil && !there {
			t.Fatalf("the copy says that it is whole, and has %q", all)
		}
		return err, err == nil
	})
}

// Deletes can make a stream stand still for seconds, and an answer can be lost. A read asks again, and a
// write is sent once and waits.
func TestAStreamThatStandsStill(t *testing.T) {
	const still = 3 * time.Second
	r := start(t)
	info, err := r.js.StreamInfo(leasesStream)
	if err != nil {
		t.Fatal(err)
	}
	away := r.cluster.Servers[(r.cluster.Member(info.Cluster.Leader)+1)%3]
	stores := r.open(t, r.client(t, away.URL()))
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", storetest.Record("held"))

	ended := make(chan result, 2)
	started := time.Now()
	thaw := r.cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	go func() {
		err := isHeld(testwait.Context(t), stores, "ACME.reviewer")
		ended <- result{"the read", time.Since(started), err}
	}()
	go func() {
		landed, err := stores.Leases.Write(testwait.Context(t), "ACME.architect", storetest.Record("held"), 0)
		if err == nil && !landed {
			err = errors.New("another write came first")
		}
		ended <- result{"the write", time.Since(started), err}
	}()
	testwait.Span(t, still, "no server hears another one for so long")
	thaw()
	for range 2 {
		if got := testwait.Receive(t, "a call that met the standstill to end", ended); got.err != nil || got.took < still {
			t.Errorf("%s ended after %s: %v", got.what, got.took, got.err)
		}
	}
	if after, err := r.js.StreamInfo(leasesStream); err != nil || after.State.LastSeq != 2 {
		t.Errorf("the stream has taken %+v (%v), want one lease of each write", after, err)
	}

	lost := func(subject string, requests int) (*testnats.UnansweredRelay, roleservice.Bucket) {
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), subject)
		leases := r.open(t, r.client(t, relay.URL())).Leases
		relay.Arm(requests)
		return relay, leases
	}
	relay, leases := lost("$JS.API.STREAM.MSG.GET."+leasesStream, 1)
	if record, err := leases.Read(testwait.Context(t), "ACME.reviewer"); err != nil || !record.Found || relay.Sent() != 2 {
		t.Errorf("a read whose first request was lost is %+v (%v) after %d requests", record, err, relay.Sent())
	}
	relay, leases = lost("$JS.API.STREAM.MSG.GET."+leasesStream, 1000)
	started = time.Now()
	if _, err := leases.Read(testwait.Context(t), "ACME.reviewer"); err == nil || time.Since(started) > 10*time.Second {
		t.Errorf("a read that nobody answers ended after %s and %d requests: %v", time.Since(started), relay.Sent(), err)
	}
	relay, leases = lost("$KV."+bus.RoleLeasesBucket+".ACME.tester", 1)
	if landed, err := leases.Write(testwait.Context(t), "ACME.tester", storetest.Record("held"), 0); err == nil || landed || relay.Sent() != 1 {
		t.Errorf("a write that was lost is %t (%v) after it was sent %d times", landed, err, relay.Sent())
	}
}

// The key moved on before the write, so its own answer is a refusal. An acknowledgement that is older than
// the record that the write had read says nothing about this write.
func TestAnOlderAcknowledgementIsNoAnswer(t *testing.T) {
	const key = "ACME.reviewer"
	r := start(t)
	for bucket, of := range map[string]func(roleservice.Stores) roleservice.Bucket{
		bus.RoleLeasesBucket:     func(s roleservice.Stores) roleservice.Bucket { return s.Leases },
		bus.RoleSuccessionBucket: func(s roleservice.Stores) roleservice.Bucket { return s.Links },
		bus.RoleOutcomesBucket:   func(s roleservice.Stores) roleservice.Bucket { return s.Outcomes },
	} {
		t.Run(bucket, func(t *testing.T) {
			answers, err := r.conn.Subscribe(storetest.PushSubject, func(m *nats.Msg) { _ = m.Respond(fmt.Appendf(nil, `{"stream":"KV_%s","seq":1}`, bucket)) })
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = answers.Unsubscribe() }()
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$KV."+bucket+"."+key)
			store := of(r.open(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1))))
			r.put(t, bucket, "filler", storetest.Record("filler"))
			r.put(t, bucket, key, storetest.Record("read"))
			read, err := store.Read(testwait.Context(t), key)
			if err != nil {
				t.Fatal(err)
			}
			r.put(t, bucket, key, storetest.Record("newer"))
			if landed, err := store.Write(testwait.Context(t), key, storetest.Record("ours"), read.Revision); landed || err != nil {
				t.Fatalf("the write with its own answer: %t, %v, want refused", landed, err)
			}
			relay.Misdirect(0, 1, storetest.PushSubject)
			landed, err := store.Write(testwait.Context(t), key, storetest.Record("ours"), read.Revision)
			if relay.Sent() != 1 {
				t.Fatalf("the write went out %d times", relay.Sent())
			}
			if landed || !errors.Is(err, bus.ErrOtherWrite) {
				t.Errorf("the write is %t, %v, want %v: nobody knows whether it landed", landed, err, bus.ErrOtherWrite)
			}
		})
	}
}

func TestANoticeIsNotStoredByTheAcknowledgementOfAnotherStream(t *testing.T) {
	r := start(t)
	testnats.RespondOn(t, r.conn, "other.stream", `{"stream":"OTHER","seq":9}`)
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), storetest.NoticeSubject)
	stores := r.openWith(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), nil, slog.New(slog.DiscardHandler))
	relay.Misdirect(0, 1, "other.stream")
	if err := stores.Notices.Store(testwait.Context(t), storetest.NoticeSubject, "notice.role.1", nil); !errors.Is(err, bus.ErrOtherWrite) || relay.Sent() != 1 {
		t.Errorf("a notice that hears of another stream: %v after %d sends", err, relay.Sent())
	}
}

// One wrong answer ends the read of the copy, and leaves no error behind.
func TestTheCopyOfTheLeasesIsReadAgain(t *testing.T) {
	r := start(t)
	r.put(t, bus.RoleLeasesBucket, "ACME.reviewer", storetest.Record("held"))
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.Servers[0].URL(), "$JS.API.STREAM.INFO."+leasesStream)
	var logs logtest.Buffer
	stores := r.openWith(t, testnats.Connect(t, relay.URL(), nats.ReconnectBufSize(-1)), nil, slog.New(slog.NewTextHandler(&logs, nil)))
	whole := func() {
		t.Helper()
		started := time.Now()
		if err := testwait.Until(t, "the copy to be whole", func() (error, bool) {
			all, err := stores.Held.All(testwait.Context(t))
			if err == nil && all["ACME.reviewer"] == nil {
				t.Fatalf("the copy says that it is whole, and has %q", all)
			}
			return err, err == nil || time.Since(started) > time.Minute
		}); err != nil {
			t.Fatalf("after a minute: %v", err)
		}
	}
	whole()
	relay.Misdirect(0, 1, "$JS.API.STREAM.INFO.nothing")
	logtest.AwaitLogged(t, &logs, "the watch to hear that its bucket is gone", "bucket was deleted under its watcher")
	whole()
}
