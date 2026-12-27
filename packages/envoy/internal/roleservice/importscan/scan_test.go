package importscan

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	testStreamID   = "0123456789abcdef0123456789abcdef"
	testRole       = "EXAMPLE.reviewer"
	keptSubject    = "notifications.envoy.kept.role.EXAMPLE.reviewer"
	formerRecord   = "notifications.envoy.takeover.EXAMPLE.reviewer.ses_former.attempt1"
	formerBody     = `{"role":"EXAMPLE.reviewer","previous":"ses_former","claimed_at":1795191371979}`
	unrelated      = "notifications.github.example.repository.push"
	messageRequest = "$JS.API.STREAM.MSG.GET." + bus.Stream
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

type notifications struct {
	uri    string
	js     jetstream.JetStream
	stream jetstream.Stream
}

func openNotifications(t *testing.T) notifications {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: jetstream.MemoryStorage,
		Metadata: map[string]string{bus.StreamIDMetadataKey: testStreamID},
	})
	if err != nil {
		t.Fatal(err)
	}
	return notifications{uri: uri, js: js, stream: stream}
}

func (n notifications) store(t *testing.T, subject, body string) uint64 {
	t.Helper()
	ack, err := n.js.Publish(t.Context(), subject, []byte(body))
	if err != nil {
		t.Fatalf("store %s: %v", subject, err)
	}
	return ack.Sequence
}

func (n notifications) remove(t *testing.T, sequence uint64) {
	t.Helper()
	if err := n.stream.DeleteMsg(t.Context(), sequence); err != nil {
		t.Fatalf("delete sequence %d: %v", sequence, err)
	}
}

func (n notifications) tail(t *testing.T) uint64 {
	t.Helper()
	info, err := n.stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}

func openMailbox(t *testing.T, uri string) *jsstore.Mailbox {
	t.Helper()
	conn := testnats.Connect(t, uri, nats.ReconnectBufSize(-1))
	t.Cleanup(conn.Close)
	mailbox, err := jsstore.NewMailbox(t.Context(), conn, bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	return mailbox
}

func at(sequence uint64) rolelease.StreamPosition {
	return rolelease.StreamPosition{StreamID: testStreamID, Sequence: sequence}
}

func (n notifications) collect(t *testing.T, role string, holders ...string) Census {
	t.Helper()
	census, err := Collect(testwait.Context(t), openMailbox(t, n.uri), role, at(n.tail(t)), holders...)
	if err != nil {
		t.Fatalf("collect %s: %v", role, err)
	}
	return census
}

func (n notifications) collectDuring(t *testing.T, through, read uint64, change func(), holders ...string) (Census, error) {
	t.Helper()
	type answer struct {
		census Census
		err    error
	}
	proxy := testnats.StartProxy(t, n.uri)
	mailbox := openMailbox(t, proxy.URL())
	held := proxy.Withhold(messageRequest, fmt.Sprintf(`{"seq":%d}`, read))
	t.Cleanup(held.Release)
	ctx := testwait.Context(t)
	answered := make(chan answer, 1)
	go func() {
		census, err := Collect(ctx, mailbox, testRole, at(through), holders...)
		answered <- answer{census, err}
	}()
	select {
	case <-held.Held():
	case got := <-answered:
		t.Fatalf("the census ended without reading sequence %d: %+v, %v", read, got.census, got.err)
	case <-ctx.Done():
		t.Fatalf("the census never read sequence %d", read)
	}
	change()
	held.Release()
	got := testwait.Receive(t, "the census to end after its held read", answered)
	return got.census, got.err
}

func sequences(copies []rolelease.MailboxCopy) []uint64 {
	var stored []uint64
	for _, copy := range copies {
		stored = append(stored, copy.Sequence)
	}
	return stored
}

func requireCopies(t *testing.T, collection string, got []rolelease.MailboxCopy, want ...uint64) {
	t.Helper()
	if !slices.Equal(sequences(got), want) {
		t.Errorf("%s holds sequences %v, want %v", collection, sequences(got), want)
	}
}

func requireNoCensus(t *testing.T, got Census, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("the census succeeded on evidence it cannot certify")
	}
	if !reflect.DeepEqual(got, Census{}) {
		t.Errorf("a refused census returned evidence: %+v", got)
	}
}

func TestCollectKeepsEveryCopyOnTheRolesLanes(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	want := []uint64{
		n.store(t, keptSubject, `{"event_id":"evt-default"}`),
		n.store(t, "notifications.envoy.kept.for.5.role.EXAMPLE.reviewer", `{"event_id":"evt-five"}`),
		n.store(t, "notifications.envoy.kept.for.180.role.EXAMPLE.reviewer", `{"event_id":"evt-longest"}`),
		n.store(t, "notifications.envoy.kept.for.999.role.EXAMPLE.reviewer", `{"event_id":"evt-unknown-lane"}`),
		n.store(t, keptSubject, `{"event_id":`),
	}
	n.store(t, "notifications.envoy.kept.role.reviewer", `{"event_id":"evt-no-project"}`)
	n.store(t, "notifications.envoy.kept.role.OTHER.reviewer", `{"event_id":"evt-other"}`)
	n.store(t, "notifications.envoy.kept.for.5.role.EXAMPLE.planner", `{"event_id":"evt-planner"}`)

	got := n.collect(t, testRole)

	requireCopies(t, "Kept", got.Kept, want...)
	if got.Sources != SourcesPresent {
		t.Errorf("sources = %q, want present", got.Sources)
	}
}

func TestCollectReadsBothSpellingsOfARole(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	kept := []uint64{
		n.store(t, "notifications.envoy.kept.role.legion-infra-41-tester", `{}`),
		n.store(t, "notifications.envoy.kept.role.INFRA.legion-infra-41-tester", `{}`),
		n.store(t, "notifications.envoy.kept.for.30.role.INFRA.legion-infra-41-tester", `{}`),
	}
	agent := n.store(t, "notifications.agent.ses_former", `{}`)
	n.store(t, "notifications.envoy.takeover.INFRA.legion-infra-41-tester.ses_former.attempt1",
		`{"role":"legion-infra-41-tester","previous":"ses_former","claimed_at":1}`)
	fence := n.store(t, "notifications.envoy.kept.fence.INFRA.legion-infra-41-tester", `{}`)

	got := n.collect(t, "legion-infra-41-tester")

	requireCopies(t, "Kept", got.Kept, kept...)
	requireCopies(t, "Agent", got.Agent, agent)
	requireCopies(t, "Control", got.Control, fence)
}

func TestCollectReadsBothAgentFormsOfEveryCurrentAndFormerHolder(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	client, err := bus.Connect([]string{n.uri})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)

	agent := []uint64{
		n.store(t, "notifications.agent.ses_former", `{"event_id":"evt-1"}`),
		n.store(t, "notifications.agent.OTHER.ses_former", `{"event_id":"evt-2"}`),
		n.store(t, "notifications.agent.ses_replaced", `{"event_id":"evt-3"}`),
		n.store(t, "notifications.agent.EXAMPLE.ses_replaced", `{"event_id":"evt-4"}`),
	}
	n.store(t, "notifications.agent.ses_stranger", `{"event_id":"evt-5","role":"EXAMPLE.reviewer"}`)

	attempt := bus.NewTakeoverAttempt(testRole, "ses_former", "attempt1")
	record := bus.TakeoverRecord{Role: testRole, Previous: "ses_former", ClaimedAt: 1795191371979}
	if err := client.WriteTakeoverRecord(ctx, attempt, record); err != nil {
		t.Fatal(err)
	}
	first := n.tail(t)
	finished := record
	finished.Finished = true
	second, err := client.WriteTakeoverRecordAt(ctx, bus.StoredTakeoverRecord{Subject: attempt.Subject(), Sequence: first, Record: record}, finished)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.WriteHandoverRecord(ctx, bus.HandoverSubject(testRole, "ses_replaced", "ses_successor"),
		bus.TakeoverRecord{Role: testRole, Previous: "ses_replaced", ClaimedAt: 1795191371980}); err != nil {
		t.Fatal(err)
	}
	third := n.tail(t)

	agent = append(agent,
		n.store(t, "notifications.agent.ses_successor", `{"event_id":"evt-6"}`),
		n.store(t, "notifications.agent.EXAMPLE.ses_successor", `{"event_id":"evt-7"}`),
		n.store(t, "notifications.agent.ses_previous", `{"event_id":"evt-8"}`),
		n.store(t, "notifications.agent.OTHER.ses_previous", `{"event_id":"evt-9"}`),
		n.store(t, "notifications.agent.ses_current", `{"event_id":"evt-10"}`),
		n.store(t, "notifications.agent._.ses_current", `{"event_id":"evt-11"}`),
	)
	n.store(t, "notifications.agent.EXAMPLE.ses_stranger", `{"event_id":"evt-12"}`)

	got := n.collect(t, testRole, "ses_current", "ses_previous")

	requireCopies(t, "Agent", got.Agent, agent...)
	requireCopies(t, "Takeovers", got.Takeovers, first, second, third)
	if want := []string{"ses_current", "ses_former", "ses_previous", "ses_replaced", "ses_successor"}; !slices.Equal(got.Sessions, want) {
		t.Errorf("sessions = %v, want %v", got.Sessions, want)
	}
	if got.Sources != SourcesPresent {
		t.Errorf("sources = %q, want present", got.Sources)
	}
}

func TestCollectFollowsHandoversThatReachAHolder(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	agent := []uint64{
		n.store(t, "notifications.agent.ses_oldest", `{"event_id":"evt-1"}`),
		n.store(t, "notifications.agent.EXAMPLE.ses_older", `{"event_id":"evt-2"}`),
	}
	n.store(t, "notifications.agent.ses_apart", `{"event_id":"evt-3"}`)
	records := []uint64{
		n.store(t, "notifications.envoy.takeover.OTHER.planner.ses_oldest.handover-ses_older", `{"claimed_at":1}`),
		n.store(t, "notifications.envoy.takeover.planner.ses_older.handover-ses_former", `{"claimed_at":2}`),
	}
	n.store(t, "notifications.envoy.takeover.planner.ses_apart.handover-ses_beyond", `{"claimed_at":3}`)
	records = append(records, n.store(t, formerRecord, formerBody))

	got := n.collect(t, testRole)

	requireCopies(t, "Agent", got.Agent, agent...)
	requireCopies(t, "Takeovers", got.Takeovers, records...)
	if want := []string{"ses_former", "ses_older", "ses_oldest"}; !slices.Equal(got.Sessions, want) {
		t.Errorf("sessions = %v, want %v", got.Sessions, want)
	}
}

func TestCollectLeavesOtherRolesFormerHoldersOut(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	planner := n.store(t, "notifications.agent.ses_planner", `{}`)
	n.store(t, "notifications.envoy.takeover.EXAMPLE.planner.ses_planner.attempt1", `{"role":"EXAMPLE.planner","previous":"ses_planner","claimed_at":1}`)
	n.store(t, "notifications.envoy.takeover.reviewer.ses_planner.attempt1", `{"role":`)
	apart := n.store(t, "notifications.agent.ses_apart", `{}`)
	n.store(t, "notifications.envoy.takeover.EXAMPLE.planner.ses_apart.handover-ses_beyond", `{"claimed_at":`)

	got := n.collect(t, testRole)

	if got.Sources != SourcesPresent || len(got.Sessions) != 0 || len(got.Takeovers) != 0 || len(got.Agent) != 0 {
		t.Errorf("another role's takeovers changed known membership: %+v", got)
	}
	requireCopies(t, "Unassigned", got.Unassigned, planner, apart)
}

func TestCollectRefusesMembershipItCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject, body string }{
		{"undecodable takeover", formerRecord, `{"role":`},
		{"takeover naming no role or session", formerRecord, `{"claimed_at":1}`},
		{"body naming another former holder", formerRecord, `{"role":"EXAMPLE.reviewer","previous":"ses_other","claimed_at":1}`},
		{"body naming another role", formerRecord, `{"role":"OTHER.reviewer","previous":"ses_former","claimed_at":1}`},
		{"this role under another role's subject", "notifications.envoy.takeover.OTHER.reviewer.ses_former.attempt1", formerBody},
		{"takeover with no attempt", "notifications.envoy.takeover.EXAMPLE.reviewer.ses_former", formerBody},
		{"former holder no session can have", "notifications.envoy.takeover.EXAMPLE.reviewer.ses/former.attempt1", `{"role":"EXAMPLE.reviewer","previous":"ses/former","claimed_at":1}`},
		{"successor no session can have", "notifications.envoy.takeover.EXAMPLE.reviewer.ses_former.handover-ses/next", `{"claimed_at":1}`},
		{"undecodable handover", "notifications.envoy.takeover.EXAMPLE.reviewer.ses_replaced.handover-ses_next", `{"claimed_at":`},
		{"undecodable handover from a holder under another role", "notifications.envoy.takeover.OTHER.planner.ses_current.handover-ses_next", `{"claimed_at":`},
		{"undecodable handover to a holder under another role", "notifications.envoy.takeover.OTHER.planner.ses_older.handover-ses_current", `{"claimed_at":`},
		{"connected handover body naming another former holder", "notifications.envoy.takeover.OTHER.planner.ses_current.handover-ses_next", `{"previous":"ses_other","claimed_at":1}`},
		{"connected handover body naming another role", "notifications.envoy.takeover.OTHER.planner.ses_current.handover-ses_next", `{"role":"EXAMPLE.reviewer","claimed_at":1}`},
		{"connected handover to a successor no session can have", "notifications.envoy.takeover.OTHER.planner.ses_current.handover-ses/next", `{"claimed_at":1}`},
		{"connected handover from a session none can be", "notifications.envoy.takeover.OTHER.planner.ses/older.handover-ses_current", `{"claimed_at":1}`},
		{"record naming no role", "notifications.envoy.takeover.unknown", `{}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			n := openNotifications(t)
			n.store(t, keptSubject, `{"event_id":"evt-1"}`)
			n.store(t, row.subject, row.body)
			got, err := Collect(testwait.Context(t), openMailbox(t, n.uri), testRole, at(n.tail(t)), "ses_current")
			requireNoCensus(t, got, err)
		})
	}
}

func TestCollectKeepsMalformedMessagesAsStored(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	bodies := map[uint64]string{}
	for _, message := range []struct{ subject, body string }{
		{keptSubject, "\xff\x00 not an envelope"},
		{"notifications.agent.ses_current", `{"event_id":`},
		{"notifications.agent.EXAMPLE.ses_current", ""},
	} {
		ack, err := n.js.PublishMsg(t.Context(), &nats.Msg{
			Subject: message.subject, Data: []byte(message.body),
			Header: nats.Header{"Nats-Msg-Id": {message.subject}, "X-Trace": {"first", "second"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		bodies[ack.Sequence] = message.body
	}

	got := n.collect(t, testRole, "ses_current")

	copies := slices.Concat(got.Kept, got.Agent)
	requireCopies(t, "Kept and Agent", copies, 1, 2, 3)
	for _, copy := range copies {
		raw, err := n.stream.GetMsg(t.Context(), copy.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if string(copy.Body) != bodies[copy.Sequence] || copy.Subject != raw.Subject || copy.MsgID != raw.Subject ||
			copy.StreamID != testStreamID || !copy.StoredAt.Equal(raw.Time) ||
			!reflect.DeepEqual(copy.Headers.Map(), map[string][]string(raw.Header)) {
			t.Errorf("sequence %d = %+v, stored %+v", copy.Sequence, copy, raw)
		}
	}
}

func TestCollectSeparatesControlRecordsFromMessages(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	want := []uint64{
		n.store(t, "notifications.envoy.kept.fence.EXAMPLE.reviewer", `not a turn`),
		n.store(t, "notifications.envoy.kept.cursor.EXAMPLE.reviewer", `{"kept":1}`),
		n.store(t, "notifications.envoy.kept.for.5.cursor.EXAMPLE.reviewer", `{"kept":1}`),
		n.store(t, "notifications.envoy.kept.expired.EXAMPLE.reviewer", `{"sequence":1}`),
	}
	n.store(t, "notifications.envoy.kept.fence.OTHER.reviewer", `{}`)
	n.store(t, "notifications.envoy.kept.expired.reviewer", `{}`)

	got := n.collect(t, testRole)

	requireCopies(t, "Control", got.Control, want...)
	requireCopies(t, "Kept", got.Kept)
	if got.Sources != SourcesAbsent {
		t.Errorf("sources = %q with control records alone, want absent", got.Sources)
	}
}

func TestCollectReportsCompleteAbsence(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	n.remove(t, n.store(t, keptSubject, `{"event_id":"evt-expired"}`))
	first := n.store(t, unrelated, `{}`)
	n.remove(t, n.store(t, "notifications.agent.ses_former", `{"event_id":"evt-expired"}`))
	record := n.store(t, formerRecord, formerBody)
	n.store(t, unrelated, `{}`)
	boundary := n.tail(t)

	got := n.collect(t, testRole, "ses_current")

	if got.Sources != SourcesAbsent || len(got.Kept) != 0 || len(got.Agent) != 0 || len(got.Unassigned) != 0 {
		t.Errorf("census over removed and unrelated copies = %+v, want complete absence", got)
	}
	requireCopies(t, "Takeovers", got.Takeovers, record)
	if got.Boundary != at(boundary) || got.FirstSequence != first || got.Created.IsZero() {
		t.Errorf("absence is certified from %d through %+v of the stream created %s, want %d through %+v",
			got.FirstSequence, got.Boundary, got.Created, first, at(boundary))
	}
}

func TestCollectKeepsAgentCandidatesWithoutMembership(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	var want []uint64
	for _, message := range []struct{ subject, body string }{
		{"notifications.agent.ses_reaped", `{"event_id":"evt-reaped","topic":"notifications.role.EXAMPLE.reviewer","payload":"unread original"}`},
		{"notifications.agent.OTHER.ses_released", `{"event_id":"evt-released","topic":"notifications.agent.OTHER.ses_released","role":"EXAMPLE.reviewer","payload":"unread forward"}`},
	} {
		ack, err := n.js.PublishMsg(t.Context(), &nats.Msg{
			Subject: message.subject, Data: []byte(message.body),
			Header: nats.Header{"Nats-Msg-Id": {message.subject}, "X-Trace": {"first", "second"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, ack.Sequence)
	}

	got := n.collect(t, testRole, "ses_current")

	requireCopies(t, "Unassigned", got.Unassigned, want...)
	requireCopies(t, "Agent", got.Agent)
	requireCopies(t, "Kept", got.Kept)
	requireCopies(t, "Takeovers", got.Takeovers)
	if got.Sources != SourcesPresent || !slices.Equal(got.Sessions, []string{"ses_current"}) {
		t.Errorf("unrecorded sessions' candidates became absence or membership: %+v", got)
	}
	for _, copy := range got.Unassigned {
		raw, err := n.stream.GetMsg(t.Context(), copy.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(copy.Body, raw.Data) || copy.Subject != raw.Subject || copy.MsgID != raw.Subject ||
			copy.StreamID != testStreamID || !copy.StoredAt.Equal(raw.Time) ||
			!reflect.DeepEqual(copy.Headers.Map(), map[string][]string(raw.Header)) {
			t.Errorf("unassigned sequence %d = %+v, stored %+v", copy.Sequence, copy, raw)
		}
	}
}

func TestCollectKeepsMalformedUnassignedAgentCandidates(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject, body string }{
		{"legacy unreadable role", "notifications.agent.ses_unknown", `{"role":`},
		{"qualified non-string role", "notifications.agent.OTHER.ses_unknown", `{"role":42,"payload":"unattributed"}`},
		{"legacy binary body", "notifications.agent.ses_unknown", "\xff\x00 unreadable"},
		{"qualified empty body", "notifications.agent._.ses_unknown", ""},
		{"subject of no known form", "notifications.agent.OTHER.ses_unknown.extra", `{"role":"EXAMPLE.reviewer"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			n := openNotifications(t)
			sequence := n.store(t, row.subject, row.body)

			got := n.collect(t, testRole)

			requireCopies(t, "Unassigned", got.Unassigned, sequence)
			requireCopies(t, "Agent", got.Agent)
			if got.Sources != SourcesPresent || len(got.Sessions) != 0 {
				t.Errorf("undecidable candidate became absence or membership: %+v", got)
			}
			if len(got.Unassigned) == 1 && (got.Unassigned[0].Subject != row.subject || string(got.Unassigned[0].Body) != row.body) {
				t.Errorf("undecidable raw candidate changed: %+v", got.Unassigned[0])
			}
		})
	}
}

func TestCollectProvesNoCandidatesAfterAgentCopiesAreDeleted(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	first := n.store(t, unrelated, `{}`)
	n.remove(t, n.store(t, "notifications.agent.ses_reaped", `{"role":"EXAMPLE.reviewer","payload":"removed"}`))
	n.remove(t, n.store(t, "notifications.agent.OTHER.ses_unknown", `{"role":`))
	n.remove(t, n.store(t, keptSubject, `{"payload":"removed"}`))
	fence := n.store(t, "notifications.envoy.kept.fence.EXAMPLE.reviewer", `{}`)
	boundary := n.tail(t)
	n.store(t, "notifications.agent.ses_unknown", `{"role":`)

	got, err := Collect(testwait.Context(t), openMailbox(t, n.uri), testRole, at(boundary))
	if err != nil {
		t.Fatal(err)
	}

	requireCopies(t, "Kept", got.Kept)
	requireCopies(t, "Agent", got.Agent)
	requireCopies(t, "Unassigned", got.Unassigned)
	requireCopies(t, "Control", got.Control, fence)
	if got.Sources != SourcesAbsent || got.Boundary != at(boundary) || got.FirstSequence != first || got.Created.IsZero() {
		t.Errorf("certified range with no retained candidate = %+v, want complete absence", got)
	}
}

func TestCollectCertifiesAnEmptyInterval(t *testing.T) {
	t.Parallel()
	requireEmpty := func(t *testing.T, got Census, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("an empty interval of the boundary's own stream refused: %v", err)
		}
		want := Census{
			Sources: SourcesAbsent, Boundary: at(0), Created: got.Created, FirstSequence: got.FirstSequence,
			Sessions: []string{"ses_current"},
		}
		if got.Created.IsZero() || !reflect.DeepEqual(got, want) {
			t.Errorf("empty interval = %+v, want certified absence", got)
		}
	}
	t.Run("stream that has stored nothing", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		got, err := Collect(testwait.Context(t), openMailbox(t, n.uri), testRole, at(0), "ses_current")
		requireEmpty(t, got, err)
	})
	t.Run("interval before the first candidate", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		kept := n.store(t, keptSubject, `{"event_id":"evt-1"}`)
		agent := n.store(t, "notifications.agent.ses_current", `{"event_id":"evt-2"}`)
		unassigned := n.store(t, "notifications.agent.ses_unknown", `{"event_id":"evt-3"}`)
		n.store(t, formerRecord, formerBody)
		n.store(t, "notifications.envoy.kept.fence.EXAMPLE.reviewer", `{}`)

		got, err := Collect(testwait.Context(t), openMailbox(t, n.uri), testRole, at(0), "ses_current")
		requireEmpty(t, got, err)

		later := n.collect(t, testRole, "ses_current")
		requireCopies(t, "Kept", later.Kept, kept)
		requireCopies(t, "Agent", later.Agent, agent)
		requireCopies(t, "Unassigned", later.Unassigned, unassigned)
	})
	t.Run("missing stream", func(t *testing.T) {
		t.Parallel()
		n := openNotifications(t)
		mailbox := openMailbox(t, n.uri)
		if err := n.js.DeleteStream(t.Context(), bus.Stream); err != nil {
			t.Fatal(err)
		}
		got, err := Collect(testwait.Context(t), mailbox, testRole, at(0), "ses_current")
		requireNoCensus(t, got, err)
	})
}

func TestCollectKeepsItsBoundaryWhileTheStreamGrows(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	kept := n.store(t, keptSubject, `{"event_id":"evt-1"}`)
	agent := n.store(t, "notifications.agent.ses_current", `{"event_id":"evt-2"}`)

	got, err := n.collectDuring(t, agent, agent, func() {
		n.store(t, unrelated, `{}`)
		n.store(t, keptSubject, `{"event_id":"evt-3"}`)
		n.store(t, "notifications.agent.EXAMPLE.ses_current", `{"event_id":"evt-4"}`)
		n.store(t, formerRecord, formerBody)
		n.remove(t, n.store(t, unrelated, `{}`))
	}, "ses_current")
	if err != nil {
		t.Fatalf("growth above the boundary ended the census: %v", err)
	}

	requireCopies(t, "Kept", got.Kept, kept)
	requireCopies(t, "Agent", got.Agent, agent)
	requireCopies(t, "Takeovers", got.Takeovers)
	if want := []string{"ses_current"}; !slices.Equal(got.Sessions, want) {
		t.Errorf("sessions = %v, want %v", got.Sessions, want)
	}
}

func TestCollectRefusesIncompleteStorageEvidence(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T) (n notifications, source, last uint64) {
		n = openNotifications(t)
		source = n.store(t, "notifications.agent.EXAMPLE.ses_former", `{"event_id":"evt-1"}`)
		n.store(t, formerRecord, formerBody)
		return n, source, n.store(t, unrelated, `{}`)
	}
	t.Run("boundary past the tail", func(t *testing.T) {
		t.Parallel()
		n, _, last := seed(t)
		got, err := Collect(testwait.Context(t), openMailbox(t, n.uri), testRole, at(last+1))
		requireNoCensus(t, got, err)
	})
	t.Run("source removed before its read", func(t *testing.T) {
		t.Parallel()
		n, source, last := seed(t)
		got, err := n.collectDuring(t, last, source, func() { n.remove(t, source) })
		requireNoCensus(t, got, err)
	})
	t.Run("source removed after its read", func(t *testing.T) {
		t.Parallel()
		n, source, last := seed(t)
		got, err := n.collectDuring(t, last, last, func() { n.remove(t, source) })
		requireNoCensus(t, got, err)
	})
	t.Run("retained source the leader does not return", func(t *testing.T) {
		t.Parallel()
		n, source, last := seed(t)
		relay := testnats.StartPublishRewriteRelayOn(t, n.uri, messageRequest, func(request []byte) ([]byte, error) {
			if string(request) == fmt.Sprintf(`{"seq":%d}`, source) {
				return []byte(`{"seq":1000}`), nil
			}
			return request, nil
		})
		got, err := Collect(testwait.Context(t), openMailbox(t, relay.URL()), testRole, at(last))
		requireNoCensus(t, got, err)
		if _, err := n.stream.GetMsg(t.Context(), source); err != nil {
			t.Fatalf("the source is no longer retained: %v", err)
		}
	})
}

func TestCollectRefusesABoundaryOfAnotherHistory(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	sequence := n.store(t, unrelated, `{}`)
	mailbox := openMailbox(t, n.uri)
	for _, boundary := range []rolelease.StreamPosition{
		{StreamID: "fedcba9876543210fedcba9876543210", Sequence: sequence},
		{Sequence: sequence},
		{StreamID: "fedcba9876543210fedcba9876543210"},
		{},
	} {
		got, err := Collect(testwait.Context(t), mailbox, testRole, boundary)
		if err == nil || !reflect.DeepEqual(got, Census{}) {
			t.Errorf("boundary %+v = %+v, %v; want a refusal", boundary, got, err)
		}
	}
}

func TestCollectRefusesNamesThatMatchNoStoredSubject(t *testing.T) {
	t.Parallel()
	n := openNotifications(t)
	boundary := at(n.store(t, keptSubject, `{"event_id":"evt-1"}`))
	mailbox := openMailbox(t, n.uri)
	for _, row := range []struct{ role, holder string }{
		{"", "ses_current"},
		{"EXAMPLE.*", "ses_current"},
		{"example.reviewer", "ses_current"},
		{"_.reviewer", "ses_current"},
		{"OTHER.legion-infra-41-tester", "ses_current"},
		{testRole, ""},
		{testRole, "*"},
		{testRole, "EXAMPLE.ses_current"},
		{testRole, "ses current"},
	} {
		got, err := Collect(testwait.Context(t), mailbox, row.role, boundary, row.holder)
		if err == nil || !reflect.DeepEqual(got, Census{}) {
			t.Errorf("role %q held by %q = %+v, %v; want a refusal", row.role, row.holder, got, err)
		}
	}
}
