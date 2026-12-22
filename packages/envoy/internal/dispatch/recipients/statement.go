package recipients

import (
	"strconv"
	"strings"
)

// Statement is the write's statement of event's static recipients: it reads the event that
// latestEventID names (e) and the routing of its issue, or of its document's issue, at the commit
// (owner), runs every arm Arms admits for it in the statement's own snapshot, keeps each addressee
// once, with the reason of the first arm that names it, and inserts the kept rows into
// event_recipients, each at its place in the arms' order and written at the commit. ok is false
// where the event admits no arm, which writes no row.
//
// The rows are inserted in the order of their key, as every writer of event_recipients inserts
// them, so two writers of one event's keys cannot deadlock.
//
// The statement answers one row, the event's id, its issue and its route, where the event admits
// the route arm and its route is set but names nobody, and no row otherwise. Routes are checked
// when they are written, so only a row written before that holds such a route; the row lets the
// caller name it.
func Statement(event Event, rules Rules, latestEventID string, bind func(value any) string) (sql string, ok bool) {
	arms := Arms(event, rules, bind)
	if len(arms) == 0 {
		return "", false
	}
	var statement strings.Builder
	statement.WriteString(`
	with e as (
		select id, created_at, type, actor, issue_key, artifact_id from events where id = ` + latestEventID + `
	),
	owner as (
		select coalesce(i.route, ai.route) as route, coalesce(i.key, ai.key) as issue, ` + IssueSessionClaimantSQL + ` as claimant
		from e
		left join issues i on i.key = e.issue_key
		left join artifacts ar on ar.id = e.artifact_id
		left join issues ai on ai.key = ar.issue_key
	),
	arms (arm, rank, reason, kind, addressee) as (`)
	for index, arm := range arms {
		if index > 0 {
			statement.WriteString("\n\tunion all")
		}
		statement.WriteString("\n\tselect " + strconv.Itoa(arm.Order) + ", chosen.rank, chosen.reason, chosen.kind, chosen.addressee from (" +
			arm.Select + "\n\t) as chosen")
	}
	statement.WriteString(`
	),
	kept as (
		select distinct on (kind, addressee) * from arms order by kind, addressee, arm, rank
	)`)
	insert := `
	insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
	select e.id, kept.kind, kept.addressee, kept.reason, row_number() over (order by kept.arm, kept.rank),
	       e.actor->>'kind' = 'user' and e.type in ` + rules.PersonWordsTypes + `, true, e.created_at
	from kept, e
	order by e.id, kept.kind, kept.addressee`
	if arms[0].Route != "1" {
		statement.WriteString(insert + "\n")
		return statement.String(), true
	}
	statement.WriteString(`,
	recorded as (` + insert + `
	)
	select e.id, owner.issue, owner.route
	from e, owner
	where owner.route <> '' and not exists (select 1 from arms where arm = 1)
`)
	return statement.String(), true
}
