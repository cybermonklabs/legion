//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheDeliveryViewsReadTheEventLogByItsRule reads each view of the deliveries as a request does, before the events of an
// earlier release have a delivery of their own: the views read those from the log.
func TestTheDeliveryViewsReadTheEventLogByItsRule(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify, published_at)
		select key, n, 'ask.resolved', '{"kind":"user","id":"carol"}', '{}', false, case when n = 2 then now() end
		from issues cross join generate_series(1, 2) n`)
	for _, table := range []string{"event_delivery_queue", "event_delivery_publications", "event_delivery_state"} {
		changeRow(t, database, "delete from "+table)
	}
	changeRow(t, database, `update event_delivery_rollout set seeded = false`)
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	views := map[string]string{
		"event_delivery":             "true",
		"event_delivery_outstanding": "published_at is null",
		"event_delivery_published":   "published_at is not null",
	}
	for who, sees := range map[string][]string{
		"a member of the private project": {"SEEDA", "SEEDB"},
		"a full member outside":           {"SEEDA"},
	} {
		for view, of := range views {
			want := readNames(t, database.Pool, `select e.id::text from events e join issues i on i.key = e.issue_key
				where `+of+` and i.project_key in ('`+strings.Join(sees, "', '")+`')`)
			readAsTextSearcher(t, database, Viewer{Person: "dave", Sees: sees, Open: true}, func(tx pgx.Tx) {
				if got := readNames(t, tx, "select id::text from "+view); len(want) == 0 || !slices.Equal(got, want) {
					t.Errorf("%s reads the events %q in %s, want %q", who, got, view, want)
				}
			})
		}
	}
}
