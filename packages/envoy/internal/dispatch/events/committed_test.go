package events

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func committedCounts(t *testing.T, registry *metrics.Registry) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(CommittedMetric)), "\n") {
		label, rest, found := strings.Cut(line, CommittedMetric+`{type="`)
		if !found || label != "" {
			continue
		}
		eventType, value, found := strings.Cut(rest, `"} `)
		if !found {
			t.Fatalf("the line %q", line)
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the line %q: %v", line, err)
		}
		counts[eventType] = count
	}
	return counts
}

// A type Dispatch writes is counted under its own label when the broker is handed an event of it,
// and a type Dispatch does not write under other, so no type can add a series of its own that no
// release names. Whether each writer hands its committed events to the broker is the writers' own
// tests' (api's TestCommittedEventCountsMatchTheEventsTable, delivery's
// TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate).
func TestACommittedEventCountsUnderItsTypeOrOther(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, eventType, label string
	}{
		{"a type Dispatch writes", "comment.created", "comment.created"},
		{"a type Dispatch does not write", "issue.renamed_by_a_later_release", otherEventType},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			broker := NewBroker()
			broker.Count(registry, nil)
			broker.Committed(model.Event{ID: 1, Type: row.eventType})
			if counts := committedCounts(t, registry); counts[row.label] != 1 || len(counts) != 1 {
				t.Fatalf("one committed %s counted %v, want 1 under %q alone", row.eventType, counts, row.label)
			}
		})
	}
}

// The events that the process looks up feeds of are the ones that the database's trigger runs for:
// every type Dispatch writes is held against the trigger's own condition, with each kind of change.
func TestTheEventsThatCanCauseAFeedAreTheTriggersOwn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `
		select pg_get_triggerdef(oid) from pg_trigger where tgname = 'events_controller_feed'`).Scan(&definition); err != nil {
		t.Fatalf("read the feed's trigger: %v", err)
	}
	_, condition, found := strings.Cut(definition, " WHEN ")
	condition, _, ended := strings.Cut(condition, " EXECUTE FUNCTION ")
	if !found || !ended {
		t.Fatalf("the feed's trigger has no condition to read: %s", definition)
	}
	causes := map[bool]int{}
	for _, eventType := range contracts.DispatchEventTypes {
		for _, changed := range [][]string{
			nil, {"title"}, {"priority"}, {"advances"}, {"resolved_priority"}, {"resolved_priority", "priority_from"},
			{"parent", "resolved_priority", "priority_from"}, {"title", "priority_from"},
		} {
			event := model.Event{ID: 1, Type: eventType}
			if eventType == model.IssueUpdated.Type() {
				event.Payload = model.IssueEventPayload{Changed: changed}
			}
			payload, err := json.Marshal(map[string]any{"changed": changed})
			if err != nil {
				t.Fatal(err)
			}
			var want bool
			if err := database.Pool.QueryRow(t.Context(), `
				select coalesce(`+condition+`, false) from (select $1::text as type, $2::jsonb as payload) new`, eventType, payload).Scan(&want); err != nil {
				t.Fatalf("ask the trigger's condition of %s with the changes %q: %v", eventType, changed, err)
			}
			if got := mayCauseFeed(event); got != want {
				t.Errorf("%s with the changes %q can cause a feed = %t, and the trigger's condition says %t", eventType, changed, got, want)
			}
			causes[want]++
		}
	}
	if causes[true] == 0 || causes[false] == 0 {
		t.Fatalf("the trigger's condition answered true %d times and false %d times, so the comparison shows nothing", causes[true], causes[false])
	}
}

// A feed is counted once by the process that committed its cause, however often the lookup fails
// first, and the commit's caller waits for none of it. A feed stored for a write that this process
// did not commit is not counted, and neither is one that names an event no lookup is due for.
func TestTheFeedsOfACommittedWriteAreCountedOnceThoughTheirLookupFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker, registry := NewBroker(), metrics.New()
	broker.Count(registry, database.Pool)
	edit, priority, closed := issueUpdated("PP-1"), issueUpdated("PP-1"), issueUpdated("PP-2")
	edit.Payload = model.IssueEventPayload{Changed: []string{"title"}}
	priority.Payload = model.IssueEventPayload{Changed: []string{"priority"}}
	closed.Type = model.IssueClosed.Type()
	edit, priority, closed = appendEvent(t, database, broker, edit), appendEvent(t, database, broker, priority), appendEvent(t, database, broker, closed)
	for seq, cause := range []int64{edit.ID, priority.ID, closed.ID, closed.ID, closed.ID + 1_000} {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into events (project_key, seq, type, actor, payload, notify)
			values ('PP', $1, 'controller.feed', '{"kind":"system","id":"controller-feed"}', jsonb_build_object('write', jsonb_build_object('event_id', $2::bigint)), false)`,
			seq+1, cause); err != nil {
			t.Fatalf("store a feed of event %d: %v", cause, err)
		}
	}

	rename(t, database, "events", "events_away")
	tried := database.Pool.Stat().AcquireCount()
	broker.Committed(edit, priority)
	testwait.Until(t, "the lookup to fail and be tried again", func() (int64, bool) {
		tries := database.Pool.Stat().AcquireCount() - tried
		return tries, tries >= 2
	})
	rename(t, database, "events_away", "events")
	awaitCounts(t, registry, map[string]int64{"issue.updated": 2, model.ControllerFeedEventType: 1})

	broker.Committed(closed)
	awaitCounts(t, registry, map[string]int64{"issue.updated": 2, "issue.closed": 1, model.ControllerFeedEventType: 3})
}

func rename(t *testing.T, database *store.Store, from, to string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}

func awaitCounts(t *testing.T, registry *metrics.Registry, want map[string]int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the committed events to count %v", want), func() (map[string]int64, bool) {
		counts := committedCounts(t, registry)
		return counts, maps.Equal(counts, want)
	})
}

func TestTheLookupOfFeedsEndsWithItsPool(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := NewBroker()
	broker.Count(metrics.New(), database.Pool)
	database.Pool.Close()
	broker.Committed(model.Event{ID: 1, Type: model.IssueClosed.Type()})
	testwait.Until(t, "the lookup to end", func() (string, bool) {
		count := broker.committed.Load()
		count.mu.Lock()
		defer count.mu.Unlock()
		return fmt.Sprintf("waiting %v, looking %t", count.causes, count.looking), len(count.causes) == 1 && !count.looking
	})
}

// The process that commits an event counts it, and a writer cannot hand over an event that a
// function of the database stored. A new function here needs a count of its events too, as
// append_controller_feed's have one (committedCount), and a comparison of the stored with the
// counted ones, as TestCommittedEventCountsMatchTheEventsTable makes.
func TestEveryDatabaseFunctionThatStoresEventsHasACount(t *testing.T) {
	t.Parallel()
	counted := []string{"append_controller_feed(text,bigint,text,jsonb,jsonb,text)"}
	storing := func(t *testing.T, db store.Queryer) []string {
		t.Helper()
		rows, err := db.Query(t.Context(), `
			select p.oid::regprocedure::text from pg_proc p
			where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
				and pg_get_functiondef(p.oid) ~* '\m(insert|merge)\s+into\s+(only\s+)?("?public"?\s*\.\s*)?"?events"?(\s|\()'
			order by 1`)
		if err != nil {
			t.Fatalf("read the functions that store events: %v", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the functions that store events: %v", err)
		}
		return names
	}
	database := storetest.Open(t)
	if got := storing(t, database.Pool); !slices.Equal(got, counted) {
		t.Fatalf("the functions %q store events, and the process counts the events of %q", got, counted)
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `create function public.a_new_writer() returns void language sql
		begin atomic insert into events (seq, type, actor, payload, notify) values (0, 'test', '{}', '{}', false); end`); err != nil {
		t.Fatalf("plant a function that stores an event: %v", err)
	}
	if got := storing(t, tx); !slices.Contains(got, "a_new_writer()") {
		t.Errorf("control: the functions that store events are %q, without the planted one", got)
	}
}
