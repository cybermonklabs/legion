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

func TestTheSessionsThatACommentReachedAreReadWithTheComment(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const openCopy, openAttempt = "7292d000-0000-4000-8000-000000000001", "7292d000-0000-4000-8000-000000000002"
	const hiddenCopy, hiddenAttempt = "7292d000-0000-4000-8000-000000000003", "7292d000-0000-4000-8000-000000000004"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		select c.id::uuid, i.key, '{"kind":"user","id":"carol"}', 'To a session'
		from (values ('`+openCopy+`', 'SEEDA'), ('`+openAttempt+`', 'SEEDA'), ('`+hiddenCopy+`', 'SEEDB'), ('`+hiddenAttempt+`', 'SEEDB')) c(id, project)
		join issues i on i.project_key = c.project`)
	for _, reaches := range []string{
		copyReaches(openCopy, "ses_reached"), attemptReaches(openAttempt, "ses_reached"),
		copyReaches(hiddenCopy, "ses_reached"), attemptReaches(hiddenAttempt, "ses_reached"),
	} {
		changeRow(t, database, reaches)
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	for _, test := range []struct {
		who            string
		sees           []string
		want, attempts []string
	}{
		{"a member of the private project", []string{"SEEDA", "SEEDB"},
			[]string{openCopy, openAttempt, hiddenCopy, hiddenAttempt}, []string{openAttempt, hiddenAttempt}},
		{"a full member outside", []string{"SEEDA"}, []string{openCopy, openAttempt}, []string{openAttempt}},
	} {
		readAsTextSearcher(t, database, Viewer{Person: "dave", Sees: test.sees, Open: true}, func(tx pgx.Tx) {
			const reached = `select r.comment_id::text from comment_reached_sessions r`
			if got := readNames(t, tx, reached+` join comments c on c.id = r.comment_id where r.session_id = 'ses_reached'`); !slices.Equal(got, test.want) {
				t.Errorf("%s reads the comments %q with their sessions, want %q", test.who, got, test.want)
			}
			if got := readNames(t, tx, reached+` where r.comment_id in ('`+openAttempt+`', '`+hiddenAttempt+`')`); !slices.Equal(got, test.attempts) {
				t.Errorf("%s reads the attempts of %q without their comments, want %q", test.who, got, test.attempts)
			}
		})
	}
}
