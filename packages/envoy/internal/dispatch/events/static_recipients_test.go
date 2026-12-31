package events

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type staticIntent struct {
	kind, addressee, reason string
	place                   int64
	personWords, atCommit   bool
	eventAt                 time.Time
}

type staticIntentReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func readStaticIntents(t *testing.T, reader staticIntentReader, id int64, when string) ([]staticIntent, bool) {
	t.Helper()
	ctx := context.Background()
	rows, err := reader.Query(ctx, `
		select addressee_kind, addressee, reason, place, person_words, at_commit, event_at
		from event_recipients where event_id = $1 order by place`, id)
	if err != nil {
		t.Fatalf("read the rows of event %d %s: %v", id, when, err)
	}
	intents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (staticIntent, error) {
		var intent staticIntent
		err := row.Scan(&intent.kind, &intent.addressee, &intent.reason, &intent.place, &intent.personWords, &intent.atCommit, &intent.eventAt)
		return intent, err
	})
	if err != nil {
		t.Fatalf("read the rows of event %d %s: %v", id, when, err)
	}
	var marked bool
	if err := reader.QueryRow(ctx, `select exists (select 1 from event_recipients_written where event_id = $1)`, id).Scan(&marked); err != nil {
		t.Fatalf("read the mark of event %d %s: %v", id, when, err)
	}
	return intents, marked
}

func requireStaticIntents(t *testing.T, when string, got []staticIntent, gotMarked bool, want []staticIntent, marked bool) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b staticIntent) bool {
		return a.kind == b.kind && a.addressee == b.addressee && a.reason == b.reason && a.place == b.place &&
			a.personWords == b.personWords && a.atCommit == b.atCommit && a.eventAt.Equal(b.eventAt)
	}) {
		t.Errorf("%s the event's rows are %+v, want %+v", when, got, want)
	}
	if gotMarked != marked {
		t.Errorf("%s the event is marked: %t, want %t", when, gotMarked, marked)
	}
}

func TestTheStaticIntentsCommitAndRollBackWithTheirEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	const routed = "session-static-route"
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'PP-1'`, "session:"+routed); err != nil {
		t.Fatalf("route PP-1 to %s: %v", routed, err)
	}
	broker := NewBroker().RecordRecipients()
	comment := func(id string) model.Event {
		return model.Event{
			IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, Body: "The route reads this."}},
		}
	}
	routeRow := func(event model.Event) []staticIntent {
		return []staticIntent{{kind: "session", addressee: routed, reason: "route", place: 1, personWords: true, atCommit: true, eventAt: event.CreatedAt}}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	committed, err := broker.Append(ctx, tx, comment("00000000-0000-4000-8000-000000007341"))
	if err != nil {
		t.Fatalf("append the comment: %v", err)
	}
	intents, marked := readStaticIntents(t, tx, committed.ID, "inside its transaction")
	requireStaticIntents(t, "inside its transaction,", intents, marked, routeRow(committed), true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	intents, marked = readStaticIntents(t, database.Pool, committed.ID, "after its commit")
	requireStaticIntents(t, "after its commit,", intents, marked, routeRow(committed), true)

	rolledBack, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write it rolls back: %v", err)
	}
	defer rolledBack.Rollback(ctx)
	abandoned, err := broker.Append(ctx, rolledBack, comment("00000000-0000-4000-8000-000000007342"))
	if err != nil {
		t.Fatalf("append the comment it rolls back: %v", err)
	}
	intents, marked = readStaticIntents(t, rolledBack, abandoned.ID, "inside the transaction it rolls back")
	requireStaticIntents(t, "inside the transaction it rolls back,", intents, marked, routeRow(abandoned), true)
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	intents, marked = readStaticIntents(t, database.Pool, abandoned.ID, "after its rollback")
	requireStaticIntents(t, "after its rollback,", intents, marked, nil, false)
}

func TestTheFeedThatTheDatabaseWritesIsRecordedAsTheBrokerRecordsOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, recording := range []bool{true, false} {
		t.Run("recording "+strconv.FormatBool(recording), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedEventOwners(t, database)
			if _, err := database.Pool.Exec(ctx, `
				insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
				values ('PP', null, now(), 1, null)`); err != nil {
				t.Fatalf("publish PP's controller record: %v", err)
			}
			broker := NewBroker()
			if recording {
				broker.RecordRecipients()
			}
			commit := func(event model.Event) {
				t.Helper()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the %s: %v", event.Type, err)
				}
				defer tx.Rollback(ctx)
				if _, err := broker.Append(ctx, tx, event); err != nil {
					t.Fatalf("append the %s: %v", event.Type, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the %s: %v", event.Type, err)
				}
			}
			newestFeed := func() (id int64, createdAt time.Time) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `
					select id, created_at from events where type = $1 order by id desc limit 1`, model.ControllerFeedEventType).Scan(&id, &createdAt); err != nil {
					t.Fatalf("read the newest feed: %v", err)
				}
				return id, createdAt
			}
			commit(model.Event{
				IssueKey: new("PP-1"), Type: "issue.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: "PP-1", Project: "PP", Title: "One"}},
			})
			triggered, triggeredAt := newestFeed()
			commit(model.Event{
				ProjectKey: new("PP"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
				Payload: model.ControllerFeedEventPayload{Project: "PP", Text: "Created PP-1: One"},
			})
			appended, appendedAt := newestFeed()
			if appended == triggered {
				t.Fatalf("the create wrote no feed: %d is the broker's own", appended)
			}

			want, wantMarked := readStaticIntents(t, database.Pool, appended, "that the broker appended")
			if wantMarked != recording || (len(want) == 1) != recording {
				t.Fatalf("the broker's feed is marked: %t, with the rows %+v, want both exactly where it records", wantMarked, want)
			}
			for i := range want {
				if !want[i].eventAt.Equal(appendedAt) {
					t.Fatalf("the broker's row is of %s, want its event's %s", want[i].eventAt, appendedAt)
				}
				want[i].eventAt = triggeredAt
			}
			got, marked := readStaticIntents(t, database.Pool, triggered, "that the database wrote")
			requireStaticIntents(t, "written by the database,", got, marked, want, wantMarked)
		})
	}
}

func TestARecordingBrokerWritesARunsEventsAsQueueDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := seedEventOwners(t, database)
	const routed = "session-run-route"
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'PP-1'`, "session:"+routed); err != nil {
		t.Fatalf("route PP-1 to %s: %v", routed, err)
	}
	broker := NewBroker().RecordRecipients()
	alice := model.Actor{Kind: "user", ID: "alice"}
	comment := func(owner model.Event, id string) model.Event {
		owner.Type, owner.Actor = "comment.created", alice
		owner.Payload = model.CommentEventPayload{Comment: model.Comment{ID: id, Body: "The route reads this."}}
		return owner
	}
	issue, document := model.Event{IssueKey: new("PP-1")}, model.Event{ArtifactID: new(artifactID)}
	events := []model.Event{
		comment(issue, "00000000-0000-4000-8000-000000007343"), comment(issue, "00000000-0000-4000-8000-000000007344"),
		comment(issue, "00000000-0000-4000-8000-000000007345"),
		comment(document, "00000000-0000-4000-8000-000000007346"), comment(document, "00000000-0000-4000-8000-000000007347"),
		model.ProjectUpdated.New(model.Event{ProjectKey: new("PP")}, alice, model.ProjectUpdatedEventPayload{}),
		{ProjectKey: new("PP"), Type: "settings.spec_source.updated", Actor: alice, Payload: model.SpecSourceEventPayload{}},
	}
	for _, by := range []string{"Queue", "QueueRun"} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write by %s: %v", by, err)
		}
		defer tx.Rollback(ctx)
		var written []model.Event
		sink := func(event model.Event) { written = append(written, event) }
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			appends := broker.OwnerAppends(batch)
			if by == "QueueRun" {
				return appends.QueueRun(events, sink)
			}
			for _, event := range events {
				if err := appends.Queue(event, sink); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("append the events by %s: %v", by, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the write by %s: %v", by, err)
		}
		if len(written) != len(events) {
			t.Fatalf("%s wrote %d events, want %d", by, len(written), len(events))
		}
		for index, event := range written {
			when := "event " + strconv.Itoa(index+1) + " by " + by
			var want []staticIntent
			if event.IssueKey != nil {
				want = []staticIntent{{kind: "session", addressee: routed, reason: "route", place: 1, personWords: true, atCommit: true, eventAt: event.CreatedAt}}
			}
			intents, marked := readStaticIntents(t, database.Pool, event.ID, when)
			requireStaticIntents(t, when+",", intents, marked, want, true)
		}
	}
}

func TestAnEventOnAnIssueWhoseRouteDoesNotParseWarnsAtItsWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	const unparsed = "garbage"
	if _, err := database.Pool.Exec(ctx, `
		update issues set route = case key when 'PP-1' then $1 else 'session:session-parsed' end`, unparsed); err != nil {
		t.Fatalf("route PP-1 to %q and PP-2 to a session: %v", unparsed, err)
	}
	logged := &storetest.LockedLog{}
	broker := NewBroker().RecordRecipients()
	broker.logger = slog.New(slog.NewTextHandler(logged, nil))

	var unrouted model.Event
	for index, issue := range []string{"PP-1", "PP-2"} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write on %s: %v", issue, err)
		}
		appended, err := broker.Append(ctx, tx, model.Event{
			IssueKey: new(issue), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-00000000735" + strconv.Itoa(index), Body: "Who reads this?"}},
		})
		if err != nil {
			tx.Rollback(ctx)
			t.Fatalf("append the comment on %s: %v", issue, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the write on %s: %v", issue, err)
		}
		if issue == "PP-1" {
			unrouted = appended
		}
	}

	warnings := logged.Lines("level=WARN")
	if strings.Count(warnings, "\n") != 1 {
		t.Fatalf("the two writes logged the warnings %q, want one, for PP-1's comment", warnings)
	}
	for _, attribute := range []string{"event_id=" + strconv.FormatInt(unrouted.ID, 10), "issue=PP-1", "route=" + unparsed} {
		if !strings.Contains(warnings, attribute) {
			t.Errorf("the warning %q does not hold %s", warnings, attribute)
		}
	}
}
