//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheDeliveryViewsReadTheEventLogByItsRule reads the events behind each view of the deliveries as a request does. No
// policy judges the ids, owners and times that event_delivery_outstanding and event_delivery_published give, so a request
// takes an event of theirs from event_delivery, where the policy of events hides it.
func TestTheDeliveryViewsReadTheEventLogByItsRule(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `with written as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, n, 'ask.resolved', '{"kind":"user","id":"carol"}', '{}', false
			from issues cross join generate_series(1, 2) n returning id, seq
		)
		insert into event_delivery_state (id, published_at) select id, case when seq = 2 then now() end from written`)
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
			want := readNames(t, database.Pool, `select e.id::text from event_delivery e join issues i on i.key = e.issue_key
				where `+of+` and i.project_key in ('`+strings.Join(sees, "', '")+`')`)
			readAsTextSearcher(t, database, Viewer{Person: "dave", Sees: sees, Open: true}, func(tx pgx.Tx) {
				if got := readNames(t, tx, "select e.id::text from "+view+" join event_delivery e using (id)"); len(want) == 0 || !slices.Equal(got, want) {
					t.Errorf("%s reads the events %q in %s, want %q", who, got, view, want)
				}
			})
		}
	}
}
