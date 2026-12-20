package outbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// issueCopies follows the project-keyed owner subjects of the test project's issue events
// (contracts.DispatchIssueSubject), the owner copy each such event gets beside its legacy subject,
// from evidence of the test's own: the sends a core subscription sees there and the copies the
// stream stores there. No test holds or drops a reply on those subjects, so every send is answered:
// one that stored its copy is a record, and one answered with that copy already stored, or refused,
// a retry.
type issueCopies struct {
	client *bus.Client
	conn   *natsgo.Conn
	wire   *natsgo.Subscription
	sends  map[string]int
}

// watchIssueCopies follows rig's project-keyed issue subjects from now on.
func watchIssueCopies(t *testing.T, rig *roleRig) *issueCopies {
	t.Helper()
	wire, err := rig.conn.SubscribeSync("notifications.dispatch.issue.TT.>")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = wire.Unsubscribe() })
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return &issueCopies{client: rig.client, conn: rig.conn, wire: wire, sends: make(map[string]int)}
}

// count reads the records and retries the project-keyed copies made since the watch began.
func (c *issueCopies) count(t *testing.T) (records, retries int) {
	t.Helper()
	if err := c.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	pending, _, err := c.wire.Pending()
	if err != nil {
		t.Fatal(err)
	}
	for range pending {
		msg, err := c.wire.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		c.sends[msg.Subject]++
	}
	sends := 0
	for subject, n := range c.sends {
		sends += n
		records += int(storedCopies(t, c.client, subject))
	}
	return records, sends - records
}

// requireOutboxPublishes requires the outbox's publication series: logical, records and retries of
// the copies the test faults or names, plus the records and retries of the project-keyed copies.
func requireOutboxPublishes(t *testing.T, met *metrics.Registry, copies *issueCopies, transport string, logical, records, retries int) {
	t.Helper()
	copyRecords, copyRetries := copies.count(t)
	records, retries = records+copyRecords, retries+copyRetries
	rr := httptest.NewRecorder()
	met.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for cell, want := range map[string]int{
		fmt.Sprintf(`envoy_logical_publishes_total{producer="dispatch_outbox",transport=%q}`, transport): logical,
		`envoy_logical_publish_records_total{producer="dispatch_outbox"}`:                                records,
		`envoy_logical_publish_retries_total{producer="dispatch_outbox"}`:                                retries,
	} {
		if !strings.Contains(rr.Body.String(), fmt.Sprintf("%s %d\n", cell, want)) {
			t.Errorf("%s must equal %d; scrape:\n%s", cell, want, rr.Body.String())
		}
	}
	for _, other := range []string{"core", "jetstream", "other", "unobserved"} {
		if other == transport {
			continue
		}
		cell := fmt.Sprintf(`envoy_logical_publishes_total{producer="dispatch_outbox",transport=%q} 0`, other)
		if !strings.Contains(rr.Body.String(), cell+"\n") {
			t.Errorf("unexpected logical publication on %s; scrape:\n%s", other, rr.Body.String())
		}
	}
}

// awaitOutboxRecords waits until met counts at least a record for each stored project-keyed copy,
// at least one: the outbox sends an event's destinations together, so a copy's acknowledgement can
// still be on its way when the test cuts the connection, and the cut would lose it beside the one
// it means to.
func awaitOutboxRecords(t *testing.T, met *metrics.Registry, copies *issueCopies) {
	t.Helper()
	const cell = `envoy_logical_publish_records_total{producer="dispatch_outbox"} `
	testwait.Until(t, "the outbox counted the record of each stored project-keyed copy", func() (string, bool) {
		want, _ := copies.count(t)
		rr := httptest.NewRecorder()
		met.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		var got int
		for line := range strings.Lines(rr.Body.String()) {
			if value, ok := strings.CutPrefix(line, cell); ok {
				got, _ = strconv.Atoi(strings.TrimSpace(value))
			}
		}
		return fmt.Sprintf("%d records counted, %d copies stored", got, want), want > 0 && got >= want
	})
}

func logicalEvent(t *testing.T, rig *roleRig, route *string) model.Event {
	t.Helper()
	seedIssue(t, rig.database, "T-1", route)
	return appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "ea06f575-1875-48bc-9734-065ab65f5463", IssueKey: new("T-1"), Body: "publish once"},
	})
}

func logicalOutbox(t *testing.T, rig *roleRig) (*Outbox, *metrics.Registry) {
	t.Helper()
	met := metrics.New()
	deps := rig.deps()
	deps.Publishes = bus.NewPublishes(met)
	return holding(t, deps), met
}

// The cancellation is staged after a real native topic acknowledgement, before the next
// destination is issued. The stored record is the bus's, not an inferred successful mock send.
type cancelAfterTopic struct {
	*bus.Client
	cancel context.CancelFunc
}

func (p cancelAfterTopic) WindowUntil(deadline func() time.Time) bus.Sender {
	return cancelAfterTopicWindow{Sender: p.Client.WindowUntil(deadline), cancel: p.cancel}
}

type cancelAfterTopicWindow struct {
	bus.Sender
	cancel context.CancelFunc
}

func (w cancelAfterTopicWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
	if strings.HasPrefix(item.Topic, dispatchTopicPrefix) {
		err := <-answer
		w.cancel()
		return answered(err)
	}
	return answer
}

// refuseSubject is the client with each of its windows refusing one subject before anything is
// sent, so the event's other destinations reach the stream and the event backs off with them
// recorded.
type refuseSubject struct {
	*bus.Client
	subject string
}

func (p refuseSubject) WindowUntil(deadline func() time.Time) bus.Sender {
	return refuseSubjectWindow{Sender: p.Client.WindowUntil(deadline), subject: p.subject}
}

type refuseSubjectWindow struct {
	bus.Sender
	subject string
}

func (w refuseSubjectWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if item.Topic == w.subject {
		return answered(errors.New("the test refuses this subject before sending it"))
	}
	return w.Sender.PublishAsync(item)
}

func TestEachProducerCountsItsLogicalPublishOnceWithItsRecordsAndRetries(t *testing.T) {
	t.Parallel()
	t.Run("owner topic and session", func(t *testing.T) {
		rig := newRoleRig(t)
		copies := watchIssueCopies(t, rig)
		event := logicalEvent(t, rig, new("session:s1"))
		o, met := logicalOutbox(t, rig)
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("event was not committed published")
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 2, 0)
		for _, subject := range []string{"notifications.dispatch.issue.T-1.message.created", contracts.LegacyAgentSubject("s1")} {
			if got := storedCopies(t, rig.client, subject); got != 1 {
				t.Fatalf("%s holds %d records, want 1", subject, got)
			}
		}
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 2, 0)
	})
	t.Run("full refusal then two stored copies", func(t *testing.T) {
		_, url := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithStreamMaxBytes(16<<10))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
		copies := watchIssueCopies(t, rig)
		event := logicalEvent(t, rig, nil)
		o, met := logicalOutbox(t, rig)
		bustest.FillStream(t, client)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, copies, "jetstream", 0, 0, 1)
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("first send published a refused event")
		}
		if err := client.JS().PurgeStream(bus.Stream); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.database.Pool.Exec(context.Background(), `update issues set route = 'session:s1' where key = 'T-1'`); err != nil {
			t.Fatal(err)
		}
		dueNow(t, rig.database, event.ID)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 2, 1)
	})
	t.Run("partial storage survives release", func(t *testing.T) {
		rig := newRoleRig(t)
		copies := watchIssueCopies(t, rig)
		event := logicalEvent(t, rig, new("session:s1"))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		met := metrics.New()
		deps := rig.deps()
		deps.Publishes, deps.Publisher = bus.NewPublishes(met), cancelAfterTopic{rig.client, cancel}
		o := holding(t, deps)
		o.scan(ctx, unfenced{})
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("released event was published")
		}
		if got := storedCopies(t, rig.client, "notifications.dispatch.issue.T-1.message.created"); got != 1 {
			t.Fatalf("native topic records = %d, want 1", got)
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 0, 1, 0)
	})
	t.Run("failed database record then replay", func(t *testing.T) {
		rig := newRoleRig(t)
		copies := watchIssueCopies(t, rig)
		event := logicalEvent(t, rig, new("session:s1"))
		o, met := logicalOutbox(t, rig)
		if _, err := rig.database.Pool.Exec(context.Background(), `
			create function refuse_logical_record() returns trigger language plpgsql as $$
			begin raise exception 'recording destinations is failing'; end $$;
			create trigger refuse_logical_record before update of published_destinations on events
			for each row execute function refuse_logical_record();`); err != nil {
			t.Fatal(err)
		}
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("failed transaction published the event")
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 0, 2, 0)
		if _, err := rig.database.Pool.Exec(context.Background(), `drop trigger refuse_logical_record on events`); err != nil {
			t.Fatal(err)
		}
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("replay did not commit publication")
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 2, 2)
	})
	t.Run("ten answered refusals continue until publication", func(t *testing.T) {
		_, url := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithStreamMaxBytes(16<<10))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
		copies := watchIssueCopies(t, rig)
		event := logicalEvent(t, rig, nil)
		o, met := logicalOutbox(t, rig)
		bustest.FillStream(t, client)
		for attempt := 1; attempt <= 10; attempt++ {
			dueNow(t, rig.database, event.ID)
			o.scan(context.Background(), unfenced{})
			requireOutboxPublishes(t, met, copies, "jetstream", 0, 0, attempt)
		}
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("threshold exhaustion was counted as publication")
		}
		if err := client.JS().PurgeStream(bus.Stream); err != nil {
			t.Fatal(err)
		}
		dueNow(t, rig.database, event.ID)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 1, 10)
	})
	t.Run("mixed transports count once", func(t *testing.T) {
		rig := newRoleRig(t)
		copies := watchIssueCopies(t, rig)
		rig.claim(t, "reviewer", "ses_logical_role", session.SessionEntry{SelfSubscribed: true})
		event := rig.routedEvent(t, "T-1", "reviewer", model.Actor{Kind: "user", ID: "alice"})
		o, met := logicalOutbox(t, rig)
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("mixed event was not published")
		}
		requireOutboxPublishes(t, met, copies, "other", 1, 2, 0)
	})
	t.Run("no-send holder backoff is no retry", func(t *testing.T) {
		rig := newRoleRig(t)
		copies := watchIssueCopies(t, rig)
		rig.claimRegisteredAt(t, "reviewer", "ses_logical_stalled", session.LiveWindow+time.Minute)
		event := rig.routedEvent(t, "T-1", "reviewer", model.Actor{Kind: "user", ID: "alice"})
		o, met := logicalOutbox(t, rig)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, copies, "jetstream", 0, 1, 0)
		dueNow(t, rig.database, event.ID)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, copies, "jetstream", 0, 1, 0)
	})
	t.Run("fallback copy stores a record and is no logical publish", func(t *testing.T) {
		rig := newRoleRig(t)
		copies := watchIssueCopies(t, rig)
		met := metrics.New()
		deps := rig.deps()
		deps.Publishes = bus.NewPublishes(met)
		ctx := poolguard.WithTransactionTracking(context.Background())
		commentID := seedHeldFallbackCopy(ctx, t, deps)
		s1 := contracts.LegacyAgentSubject("s1")
		if got := storedCopies(t, rig.client, s1); got != 0 {
			t.Fatalf("the comment's scan stored %d records on %s, want none: the fallback row holds that copy", got, s1)
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 1, 0)
		if _, err := rig.database.Pool.Exec(ctx, `
			create function refuse_fallback_record() returns trigger language plpgsql as $$
			begin raise exception 'recording the fallback copy is failing'; end $$;
			create trigger refuse_fallback_record before update of settled_at on comment_fallback_copies
			for each row execute function refuse_fallback_record();`); err != nil {
			t.Fatal(err)
		}
		holding(t, deps).publishFallbackCopies(ctx, unfenced{})
		if row := readHeldCopy(t, rig.database, commentID, s1); row.settled || row.published {
			t.Fatalf("the failed record left settled=%v published=%v, want neither", row.settled, row.published)
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 2, 0)
		if _, err := rig.database.Pool.Exec(ctx, `drop trigger refuse_fallback_record on comment_fallback_copies`); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.database.Pool.Exec(ctx, `update comment_fallback_copies set next_attempt_at = null where comment_id = $1`, commentID); err != nil {
			t.Fatal(err)
		}
		holding(t, deps).publishFallbackCopies(ctx, unfenced{})
		if row := readHeldCopy(t, rig.database, commentID, s1); !row.settled || !row.published {
			t.Fatalf("the held copy is settled=%v published=%v, want published", row.settled, row.published)
		}
		if got := storedCopies(t, rig.client, s1); got != 1 {
			t.Fatalf("%s holds %d records, want the fallback copy's 1", s1, got)
		}
		requireOutboxPublishes(t, met, copies, "jetstream", 1, 2, 1)
	})
}

// A later hold counts the transports of its own sends, jetstream for each topic or session
// destination an earlier hold recorded, and unobserved for each role destination an earlier hold
// recorded, whether that hold forwarded, kept or skipped it. A hold that recorded a role
// destination itself still knows its transport.
func TestOutboxPublicationCountsTheTransportsOfDestinationsAnEarlierHoldRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, route, transport            string
		forward, anotherProcess, sameHold bool
		// refusedCopy blocks the first hold by refusing the author's copy before it is sent, in
		// place of a mention still being sent: a copy kept for an unheld role waits for any live
		// mention of the comment (roleCopyWaitsForAMention), so the first hold would keep nothing.
		// The later hold then sends that copy.
		refusedCopy bool
		// records counts the first hold's native records, the project-keyed owner copy aside.
		records int
	}{
		{name: "topic", transport: "jetstream", records: 1},
		{name: "topic and core forward", route: "role:reviewer", transport: "unobserved", forward: true, records: 2},
		{name: "topic and kept role", route: "role:reviewer", transport: "unobserved", refusedCopy: true, records: 2},
		{name: "topic and skipped role", route: "role:-reviewer", transport: "unobserved", records: 1},
		{name: "same hold observes the core forward", route: "role:reviewer", transport: "other", forward: true, sameHold: true, records: 2},
		{name: "same hold observes the kept role", route: "role:reviewer", transport: "jetstream", refusedCopy: true, sameHold: true, records: 2},
		{name: "another process commits the topic", transport: "jetstream", anotherProcess: true, records: 1},
		{name: "another process commits the core forward", route: "role:reviewer", transport: "unobserved", forward: true, anotherProcess: true, records: 2},
		{name: "another process commits the kept role", route: "role:reviewer", transport: "unobserved", refusedCopy: true, anotherProcess: true, records: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRoleRig(t)
			rig.database, _ = frozenDatabaseClock(t, rig.database)
			if row.forward {
				rig.claim(t, "reviewer", "ses_cross_hold", session.SessionEntry{SelfSubscribed: true})
			}
			copies := watchIssueCopies(t, rig)
			var route *string
			if row.route != "" {
				route = &row.route
			}
			seedIssue(t, rig.database, "T-1", route)
			author := contracts.LegacyAgentSubject("s1")
			root := seedComment(t, rig.database, "T-1", model.Actor{Kind: "session", ID: "s1"}, "A draft", nil)
			alice := model.Actor{Kind: "user", ID: "alice"}
			comment := model.Comment{IssueKey: new("T-1"), Body: "@s1 review this", ReplyTo: &root}
			if !row.refusedCopy {
				comment.Mentions = mentionOf("s1")
			}
			comment.ID = seedComment(t, rig.database, "T-1", alice, comment.Body, &root)
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: comment},
			})
			if !row.refusedCopy {
				seedMentionDelivery(t, rig.database, comment.ID, "s1", "pending")
			}
			o, met := logicalOutbox(t, rig)
			if row.refusedCopy {
				o.deps.Publisher = refuseSubject{Client: rig.client, subject: author}
			}
			ctx := poolguard.WithTransactionTracking(testwait.Context(t))
			o.scan(ctx, unfenced{})
			if publishedAt(t, rig.database, event.ID) != nil {
				t.Fatal("the first hold published an event it was blocked from completing")
			}
			_, _, recorded := eventState(t, rig.database, event.ID)
			if !slices.Contains(recorded, "notifications.dispatch.issue.T-1.comment.created") || slices.Contains(recorded, author) {
				t.Fatalf("the first hold recorded %v, want the owner topic and not %s", recorded, author)
			}
			if roleTopic := contracts.RoleTopicPrefix + strings.TrimPrefix(row.route, "role:"); row.route != "" && !slices.Contains(recorded, roleTopic) {
				t.Fatalf("the first hold recorded %v, want its role destination %s", recorded, roleTopic)
			}
			requireOutboxPublishes(t, met, copies, row.transport, 0, row.records, 0)
			before, err := rig.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if !row.sameHold {
				o.deps.publications.endHold()
			}
			if row.anotherProcess {
				o = holding(t, o.deps)
			}
			o.deps.Publisher = rig.client
			if !row.refusedCopy {
				if _, err := rig.database.Pool.Exec(ctx, `update comment_deliveries set state = 'sent' where comment_id = $1`, comment.ID); err != nil {
					t.Fatal(err)
				}
			}
			dueNow(t, rig.database, event.ID)
			o.scan(ctx, unfenced{})
			if publishedAt(t, rig.database, event.ID) == nil {
				t.Fatal("the later hold did not commit the event")
			}
			after, err := rig.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			sends, records := uint64(0), row.records
			if row.refusedCopy {
				sends, records = 1, records+1
			}
			if got := after.State.LastSeq - before.State.LastSeq; got != sends {
				t.Fatalf("the later hold stored %d messages, want %d", got, sends)
			}
			if got := storedCopies(t, rig.client, author); got != sends {
				t.Fatalf("%s holds %d copies, want the later hold's %d", author, got, sends)
			}
			requireOutboxPublishes(t, met, copies, row.transport, 1, records, 0)
		})
	}
}

func TestOutboxAnOwnerlessEventCountsAnUnobservedLogicalPublication(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	copies := watchIssueCopies(t, rig)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		Type: "priority.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityCreated},
	})
	o, met := logicalOutbox(t, rig)
	o.scan(testwait.Context(t), unfenced{})
	if publishedAt(t, rig.database, event.ID) == nil {
		t.Fatal("the ownerless event did not commit published")
	}
	requireOutboxPublishes(t, met, copies, "unobserved", 1, 0, 0)
}
