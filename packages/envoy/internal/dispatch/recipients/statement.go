package recipients

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Statement is the write's statement of event's static recipients: it reads the event that
// latestEventID names (e) and, at the commit, the routing of its issue, or of its document's
// issue, and its project, as the outbox reads an event's project (owner), runs every arm Arms
// admits for it in the statement's own snapshot, keeps each addressee once, with the reason of
// the first arm that names it, and inserts the kept rows into event_recipients, each at its place
// in the arms' order and written at the commit. ok is false where the event admits no arm, which
// writes no row.
//
// Each arm's session rows are held to native.NativeSessionIDMaxBytes, Envoy's bound on a session
// id, and so is every other writer's row of a session, the outbox's lookup path's and the catch-up
// pass's: event_recipients_session keys a session's addressee, a btree entry holds at most 2,704
// bytes on an 8 KiB page, and the API bounds no session id, so each writer leaves a longer session
// out rather than fail the statement it is part of. Each arm's role rows are held to
// rules.MaxRoleSubjectBytes, for the events rules.PersonWords holds, as model.MaxRoleSubjectBytes
// says. An addressee left out gets no row, and so no copy.
//
// The rows are inserted in (event_id, addressee_kind, addressee) order, as every writer of
// event_recipients inserts them, so two writers of one event's keys cannot deadlock.
//
// The statement answers one row, the event's id, its issue and its route, where the event admits
// the route arm and its route is set but names nobody, and no row otherwise. Such a route does not
// parse, or names an addressee past its bound, which the route's check at its write lets through;
// the row lets the caller name it. Every event's statement has this one shape, since its insert is
// a data-modifying CTE, which runs whether or not the outer select reads it. It refuses rules
// that leave a rule out, as Arms does.
func Statement(event Event, rules Rules, latestEventID string, bind func(value any) string) (sql string, ok bool, err error) {
	arms, err := Arms(event, rules, bind)
	if err != nil || len(arms) == 0 {
		return "", false, err
	}
	sessionBound := strconv.Itoa(native.NativeSessionIDMaxBytes)
	roleSubjectPrefix, roleSubjectCap := bind(contracts.RoleTopicPrefix), strconv.Itoa(rules.MaxRoleSubjectBytes)
	personWords := rules.PersonWords("e")
	var statement strings.Builder
	statement.WriteString(`
	with e as (
		select id, created_at, type, actor, issue_key, artifact_id, project_key from events where id = ` + latestEventID + `
	),
	owner as (
		select coalesce(i.route, ai.route) as route, coalesce(i.key, ai.key) as issue, ` + IssueSessionClaimantSQL + ` as claimant,
		       coalesce(e.project_key, i.project_key, ar.project_key, '') as project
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
			arm.Select + "\n\t) as chosen where case chosen.kind when 'session' then octet_length(chosen.addressee) <= " + sessionBound +
			" else octet_length(" + roleSubjectPrefix + "::text || chosen.addressee) <= " + roleSubjectCap +
			" or not exists (select from e where " + personWords + ") end")
	}
	routed := slices.ContainsFunc(arms, func(arm Arm) bool { return arm.Order == routeOrder })
	statement.WriteString(`
	),
	kept as (
		select distinct on (kind, addressee) * from arms order by kind, addressee, arm, rank
	),
	recorded as (
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select e.id, kept.kind, kept.addressee, kept.reason, row_number() over (order by kept.arm, kept.rank),
		       ` + personWords + `, true, e.created_at
		from kept, e
		order by e.id, kept.kind, kept.addressee
	)
	select e.id, owner.issue, owner.route
	from e, owner
	where ` + strconv.FormatBool(routed) + ` and owner.route <> '' and not exists (select 1 from arms where arm = ` + strconv.Itoa(routeOrder) + `)
`)
	return statement.String(), true, nil
}
