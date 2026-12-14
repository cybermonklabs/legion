package outbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
)

func requireOutboxPublishes(t *testing.T, met *metrics.Registry, transport string, logical, records, retries int) {
	t.Helper()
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
	for _, other := range []string{"core", "jetstream", "other"} {
		if other == transport {
			continue
		}
		cell := fmt.Sprintf(`envoy_logical_publishes_total{producer="dispatch_outbox",transport=%q} 0`, other)
		if !strings.Contains(rr.Body.String(), cell+"\n") {
			t.Errorf("unexpected logical publication on %s; scrape:\n%s", other, rr.Body.String())
		}
	}
}

func requireOutboxStoredCopies(t *testing.T, client *bus.Client, want map[string]uint64) {
	t.Helper()
	for subject, copies := range want {
		if got := storedCopies(t, client, subject); got != copies {
			t.Errorf("%s holds %d records, want %d", subject, got, copies)
		}
	}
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

func TestEachProducerCountsItsLogicalPublishOnceWithItsRecordsAndRetries(t *testing.T) {
	t.Parallel()
	owner := contracts.LegacyDispatchIssueSubject("T-1", "message.created")
	projectOwner := contracts.DispatchIssueSubject("TT", "T-1", "message.created")
	s1 := contracts.LegacyAgentSubject("s1")
	t.Run("owner topic and session", func(t *testing.T) {
		rig := newRoleRig(t)
		event := logicalEvent(t, rig, new("session:s1"))
		o, met := logicalOutbox(t, rig)
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("event was not committed published")
		}
		requireOutboxPublishes(t, met, "jetstream", 1, 3, 0)
		copies := map[string]uint64{owner: 1, projectOwner: 1, s1: 1}
		requireOutboxStoredCopies(t, rig.client, copies)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, "jetstream", 1, 3, 0)
		requireOutboxStoredCopies(t, rig.client, copies)
	})
	t.Run("full refusal then three stored copies", func(t *testing.T) {
		_, url := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithStreamMaxBytes(16<<10))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
		event := logicalEvent(t, rig, nil)
		o, met := logicalOutbox(t, rig)
		bustest.FillStream(t, client)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, "jetstream", 0, 0, 1)
		requireOutboxStoredCopies(t, client, map[string]uint64{owner: 0, projectOwner: 0, s1: 0})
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
		requireOutboxPublishes(t, met, "jetstream", 1, 3, 1)
		requireOutboxStoredCopies(t, client, map[string]uint64{owner: 1, projectOwner: 1, s1: 1})
	})
	t.Run("partial storage survives release", func(t *testing.T) {
		rig := newRoleRig(t)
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
		requireOutboxStoredCopies(t, rig.client, map[string]uint64{owner: 1, projectOwner: 0, s1: 0})
		requireOutboxPublishes(t, met, "jetstream", 0, 1, 0)
	})
	t.Run("failed database record then replay", func(t *testing.T) {
		rig := newRoleRig(t)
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
		requireOutboxPublishes(t, met, "jetstream", 0, 3, 0)
		copies := map[string]uint64{owner: 1, projectOwner: 1, s1: 1}
		requireOutboxStoredCopies(t, rig.client, copies)
		if _, err := rig.database.Pool.Exec(context.Background(), `drop trigger refuse_logical_record on events`); err != nil {
			t.Fatal(err)
		}
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("replay did not commit publication")
		}
		requireOutboxPublishes(t, met, "jetstream", 1, 3, 3)
		requireOutboxStoredCopies(t, rig.client, copies)
	})
	t.Run("ten answered refusals continue until publication", func(t *testing.T) {
		_, url := testnats.Start(t)
		client, err := bus.ConnectOwningStream([]string{url}, bus.WithStreamMaxBytes(16<<10))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		rig := newRoleRigOn(t, url, client, testnats.Connect(t, url))
		event := logicalEvent(t, rig, nil)
		o, met := logicalOutbox(t, rig)
		bustest.FillStream(t, client)
		for attempt := 1; attempt <= 10; attempt++ {
			dueNow(t, rig.database, event.ID)
			o.scan(context.Background(), unfenced{})
			requireOutboxPublishes(t, met, "jetstream", 0, 0, attempt)
			requireOutboxStoredCopies(t, client, map[string]uint64{owner: 0, projectOwner: 0})
		}
		if publishedAt(t, rig.database, event.ID) != nil {
			t.Fatal("threshold exhaustion was counted as publication")
		}
		if err := client.JS().PurgeStream(bus.Stream); err != nil {
			t.Fatal(err)
		}
		dueNow(t, rig.database, event.ID)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, "jetstream", 1, 2, 10)
		requireOutboxStoredCopies(t, client, map[string]uint64{owner: 1, projectOwner: 1})
	})
	t.Run("mixed transports count once", func(t *testing.T) {
		rig := newRoleRig(t)
		rig.claim(t, "reviewer", "ses_logical_role", session.SessionEntry{SelfSubscribed: true})
		event := rig.routedEvent(t, "T-1", "reviewer", model.Actor{Kind: "user", ID: "alice"})
		o, met := logicalOutbox(t, rig)
		o.scan(context.Background(), unfenced{})
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Fatal("mixed event was not published")
		}
		requireOutboxPublishes(t, met, "other", 1, 3, 0)
		requireOutboxStoredCopies(t, rig.client, map[string]uint64{
			owner: 1, projectOwner: 1, contracts.LegacyAgentSubject("ses_logical_role"): 1,
			contracts.RoleTopicPrefix + "reviewer": 0,
		})
	})
	t.Run("no-send holder backoff is no retry", func(t *testing.T) {
		rig := newRoleRig(t)
		rig.claimRegisteredAt(t, "reviewer", "ses_logical_stalled", session.LiveWindow+time.Minute)
		event := rig.routedEvent(t, "T-1", "reviewer", model.Actor{Kind: "user", ID: "alice"})
		o, met := logicalOutbox(t, rig)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, "jetstream", 0, 2, 0)
		copies := map[string]uint64{
			owner: 1, projectOwner: 1, contracts.LegacyAgentSubject("ses_logical_stalled"): 0,
			contracts.RoleTopicPrefix + "reviewer": 0,
		}
		requireOutboxStoredCopies(t, rig.client, copies)
		dueNow(t, rig.database, event.ID)
		o.scan(context.Background(), unfenced{})
		requireOutboxPublishes(t, met, "jetstream", 0, 2, 0)
		requireOutboxStoredCopies(t, rig.client, copies)
	})
	t.Run("fallback copy stores a record and is no logical publish", func(t *testing.T) {
		rig := newRoleRig(t)
		met := metrics.New()
		deps := rig.deps()
		deps.Publishes = bus.NewPublishes(met)
		ctx := store.WithTransactionTracking(context.Background())
		commentID := seedHeldFallbackCopy(ctx, t, deps)
		copies := map[string]uint64{
			contracts.LegacyDispatchIssueSubject("T-1", "comment.created"): 1,
			contracts.DispatchIssueSubject("TT", "T-1", "comment.created"): 1,
			s1: 0,
		}
		requireOutboxStoredCopies(t, rig.client, copies)
		requireOutboxPublishes(t, met, "jetstream", 1, 2, 0)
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
		copies[s1] = 1
		requireOutboxStoredCopies(t, rig.client, copies)
		requireOutboxPublishes(t, met, "jetstream", 1, 3, 0)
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
		requireOutboxStoredCopies(t, rig.client, copies)
		requireOutboxPublishes(t, met, "jetstream", 1, 3, 1)
	})
}
