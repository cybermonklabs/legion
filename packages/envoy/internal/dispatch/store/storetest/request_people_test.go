package storetest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
)

// TestTheCheckNamesEachStatementThatReadsOtherPeople: the rules of access stand in the statements as the server writes them.
func TestTheCheckNamesEachStatementThatReadsOtherPeople(t *testing.T) {
	t.Parallel()
	const sender = "internal/dispatch/api/core.(*Server).read (read.go:7)"
	for _, statement := range []struct {
		name, place, sql string
		others           bool
	}{
		{"the caller's projects", sender, access.VisibleProjectsSQL, false},
		{"what the caller sees", sender, `with visibility as materialized (select ` + access.ResolveArgumentSQL("$1") + ` as arg) select arg from visibility`, false},
		{"no word of people", sender, `select key from issues`, false},
		{"people in a text and a comment alone", sender, "select key -- of some people\n from issues where title = 'people'", false},
		{"another table named after people", sender, `select issue_key from workflow_people_waits`, false},
		{"who else is limited", sender, `with ` + access.LimitedPeopleCTE + ` select email from limited_people`, true},
		{"who else is limited, beside the caller's own kind", sender, `with ` + access.LimitedPeopleCTE + `, visibility as (select ` + access.ResolveArgumentSQL("$1") + ` as arg) select arg from visibility, limited_people`, true},
		{"whether a person sees a project", sender, `select ` + access.PersonClause("i.assignee", "$1") + ` from issues i`, true},
		{"what the person of a stored login sees", sender, `select ` + access.RecordedPersonSQL("lower(m.author->>'id')") + ` from messages m`, true},
		{"the projects of a recorded person", recordedViewer + " (access.go:789)", access.VisibleProjectsSQL, true},
		{"the kind of each person in a thread", sender, `select u.login from user_threads u left join people person on person.email = u.login where person.member_kind = 'full'`, true},
		{"the kind of each owner of an agent", sender, `select tied.login from public.session_owners tied left join public.people person on person.email = tied.login`, true},
	} {
		sent := requestStatement{sql: statement.sql, place: statement.place}
		if others, err := sent.readsOtherPeople(); err != nil || others != statement.others {
			t.Errorf("%s: reads other people = %t (%v), want %t", statement.name, others, err, statement.others)
		}
	}
}

func TestAReasonHoldsUntilARouteSendsTheStatement(t *testing.T) {
	t.Parallel()
	const sql = `with ` + access.LimitedPeopleCTE + ` select email from limited_people`
	sent := requestStatement{sql: sql, place: "internal/dispatch/sessionanswers.list (answer_queries.go:12)"}
	routed := sent
	routed.routes = []string{"GET /api/v2/agents/{session_id}/answers"}
	reasons := map[string]string{"internal/dispatch/sessionanswers.list": "a test alone sends it"}
	for _, check := range []struct {
		name      string
		statement requestStatement
		reasons   map[string]string
		says      []string
	}{
		{"with no reason", sent, nil, []string{"internal/dispatch/sessionanswers.list (answer_queries.go:12)", "it can GROW"}},
		{"with a reason", sent, reasons, nil},
		{"with a reason, from a route", routed, reasons, []string{"for GET /api/v2/agents/{session_id}/answers", "it can GROW"}},
		{"a statement that cannot be read", requestStatement{sql: "select from from people", place: "here (x.go:1)"}, nil, []string{"it is not known whether here (x.go:1)"}},
	} {
		faults := peopleReadFaults([]requestStatement{check.statement}, check.reasons)
		if len(faults) != min(1, len(check.says)) {
			t.Errorf("%s: the check finds %q, want %d faults", check.name, faults, min(1, len(check.says)))
			continue
		}
		for _, words := range check.says {
			if !strings.Contains(faults[0], words) {
				t.Errorf("%s: the refusal %q does not say %q", check.name, faults[0], words)
			}
		}
	}
}
