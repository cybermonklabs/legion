package outbox

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// batchingPublisher takes each fast batch, and calls stored once it has a message.
type batchingPublisher struct {
	*recordingPublisher
	stored func(contracts.Envelope)
}

func (p batchingPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	defer p.stored(item)
	return p.recordingPublisher.PublishAsync(item)
}

func (p batchingPublisher) PublishBatchAsync(_ context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	for _, item := range items {
		_ = p.Publish(item.Item)
		p.stored(item.Item)
	}
	outcome := make(chan envoybustest.BatchOutcome, 1)
	outcome <- envoybustest.BatchOutcome{Sent: len(items)}
	return envoybustest.FanOutBatch(len(items), outcome)
}

func (p batchingPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

type askedCopy struct{ session, project string }

// standInEnvoy answers whether a session may have a private copy: why not, by session.
type standInEnvoy struct {
	refusals map[string]string
	wait     func(ctx context.Context) error

	mu    sync.Mutex
	asked []askedCopy
}

func (e *standInEnvoy) refusal(ctx context.Context, session, project string) (string, error) {
	e.mu.Lock()
	e.asked = append(e.asked, askedCopy{session, project})
	refusal := e.refusals[session]
	e.mu.Unlock()
	if e.wait != nil {
		if err := e.wait(ctx); err != nil {
			return "", err
		}
	}
	return refusal, nil
}

func refusedDestinationsOf(t *testing.T, database *store.Store, id int64) map[string]string {
	t.Helper()
	var refused map[string]string
	if err := database.Pool.QueryRow(t.Context(), `select refused_destinations from events where id = $1`, id).Scan(&refused); err != nil {
		t.Fatal(err)
	}
	return refused
}

func TestAPrivateCopyAsksBeforeItIsSent(t *testing.T) {
	t.Parallel()
	const claimant, outside, unknown, gone = "holds-the-project", "holds-no-project", "nobody-knows", "is-gone"
	refusals := map[string]string{outside: "outside_projects", unknown: "unknown", gone: "gone"}
	everybody := []string{claimant, outside, gone, unknown}
	slices.Sort(everybody)
	alice := model.Actor{Kind: "user", ID: "alice"}

	type rig struct {
		database  *store.Store
		replies   []int64
		publisher *recordingPublisher
		scan      func()
	}
	// Three replies of one thread are long enough for one fast batch to each session.
	start := func(t *testing.T, envoy *standInEnvoy, stored func(contracts.Envelope), after ...string) rig {
		t.Helper()
		database, broker := storetest.Open(t), events.NewBroker()
		seedIssue(t, database, "T-1", nil)
		placeSessions(t, database, map[string][]string{claimant: {tieToMember}, outside: {tieToMember}, unknown: {tieToMember}, gone: {tieToMember}})
		claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: claimant})
		root := seedThreadComment(t, database, "T-1", "", alice, nil)
		for session := range refusals {
			chooseThread(t, database, root, session, true)
		}
		var replies []int64
		for range minLaneBatch {
			reply := seedThreadComment(t, database, "T-1", "", alice, &root)
			replies = append(replies, appendCommentEvent(t, database, broker, "comment.created", alice, model.Comment{ID: reply, ReplyTo: &root}).ID)
		}
		execAll(t, database, `insert into projects (key, name, default_assignee, owner, visibility) values ('OTHER', 'Other', 'alice', 'alice', 'private')`)
		execAll(t, database, after...)
		publisher := &recordingPublisher{}
		deps := Deps{Store: database, Publisher: batchingPublisher{publisher, stored}, PrivateCopyRefusal: envoy.refusal}
		holder := holding(t, deps).instance
		return rig{database: database, replies: replies, publisher: publisher, scan: func() {
			t.Helper()
			if _, err := scanBatch(t.Context(), deps, unfenced{}, holder); err != nil {
				t.Fatalf("scan the batch: %v", err)
			}
		}}
	}
	quiet := func(contracts.Envelope) {}

	t.Run("each session is asked about, and its answer decides its copy", func(t *testing.T) {
		t.Parallel()
		envoy := &standInEnvoy{refusals: refusals}
		r := start(t, envoy, quiet, projectClosed)
		r.scan()
		asked := map[askedCopy]int{}
		for _, one := range envoy.asked {
			asked[one]++
		}
		want := map[askedCopy]int{}
		for _, session := range everybody {
			want[askedCopy{session, "TT"}] = len(r.replies)
		}
		if !maps.Equal(asked, want) {
			t.Errorf("Envoy was asked %v, want %v", asked, want)
		}
		ended := map[string]string{}
		for session, word := range refusals {
			ended[contracts.LegacyAgentSubject(session)] = word
		}
		for _, reply := range r.replies {
			if reached := sessionsReached(r.publisher, reply); !slices.Equal(reached, []string{claimant}) {
				t.Errorf("reply %d reached %q, want %q alone", reply, reached, claimant)
			}
			if refused := refusedDestinationsOf(t, r.database, reply); !maps.Equal(refused, ended) {
				t.Errorf("reply %d ended at %v, want %v", reply, refused, ended)
			}
			if row := readEventRow(t, r.database, reply); row.publishedAt == nil || row.attempts != 0 {
				t.Errorf("reply %d is published at %v after %d failed tries, want it published", reply, row.publishedAt, row.attempts)
			}
		}
	})

	t.Run("no answer holds the event back", func(t *testing.T) {
		t.Parallel()
		outage := errors.New("no endpoint answers")
		envoy := &standInEnvoy{refusals: refusals, wait: func(context.Context) error { return outage }}
		r := start(t, envoy, quiet, projectClosed)
		r.scan()
		first := r.replies[0]
		if row := readEventRow(t, r.database, first); row.publishedAt != nil || row.nextAttempt == nil {
			t.Errorf("the reply is published at %v and tried again at %v, want it to wait for another try", row.publishedAt, row.nextAttempt)
		}
		if reached, refused := sessionsReached(r.publisher, r.replies...), refusedDestinationsOf(t, r.database, first); len(reached) != 0 || len(refused) != 0 {
			t.Errorf("the replies reached %q and ended at %v, though Envoy said nothing", reached, refused)
		}
		envoy.wait = nil
		execAll(t, r.database, `update events set next_attempt_at = now() where published_at is null`)
		r.scan()
		if reached := sessionsReached(r.publisher, r.replies...); !slices.Equal(reached, []string{claimant}) || readEventRow(t, r.database, first).publishedAt == nil {
			t.Errorf("once Envoy answered the replies reached %q, want %q", reached, claimant)
		}
	})

	t.Run("a slow answer holds back no other owner's event", func(t *testing.T) {
		t.Parallel()
		elsewhere := make(chan struct{})
		var once sync.Once
		envoy := &standInEnvoy{refusals: refusals, wait: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			select {
			case <-elsewhere:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		r := start(t, envoy, func(item contracts.Envelope) {
			if item.Topic == contracts.LegacyAgentSubject("elsewhere") {
				once.Do(func() { close(elsewhere) })
			}
		}, projectClosed, `insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice')`,
			`insert into issues (key, project_key, number, title, route, created_by, rank)
				values ('OPEN-1', 'OPEN', 1, 'A public issue', 'session:elsewhere', '{"kind":"user","id":"alice"}', 'U')`)
		public := appendIssueCommentEvent(t, r.database, events.NewBroker(), "OPEN-1", "comment.created", alice,
			model.Comment{ID: seedThreadComment(t, r.database, "OPEN-1", "", alice, nil)})
		r.scan()
		if reached := sessionsReached(r.publisher, public.ID); !slices.Equal(reached, []string{"elsewhere"}) {
			t.Errorf("the public comment reached %q, want its route", reached)
		}
		if reached := sessionsReached(r.publisher, r.replies...); !slices.Equal(reached, []string{claimant}) {
			t.Errorf("the private replies reached %q, want %q: the public comment waited for their answers", reached, claimant)
		}
	})

	t.Run("a public item asks nothing", func(t *testing.T) {
		t.Parallel()
		envoy := &standInEnvoy{refusals: refusals}
		r := start(t, envoy, quiet)
		r.scan()
		if len(envoy.asked) != 0 {
			t.Errorf("Envoy was asked %v about a public project", envoy.asked)
		}
		if reached := sessionsReached(r.publisher, r.replies...); !slices.Equal(reached, everybody) {
			t.Errorf("the replies reached %q, want %q", reached, everybody)
		}
	})
}
