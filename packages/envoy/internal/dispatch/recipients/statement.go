package recipients

import (
	"slices"
	"strconv"
	"strings"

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
// A kept row says that its session follows the comment's thread (follows_thread) where any arm says
// so, since an earlier arm can credit the same session, and where neither the route's arm nor the
// claimant's names it. Only the statement of an event with such an arm asks.
//
// A session that no arm names but one that answers it undecided is recorded at the negative of its place, which says
// that a mention that has not reached it alone brings it the edit. The outbox decides that copy at its turn, by every
// attempt of the mention: it skips the copy where one reached the session, holds it while one can still reach it, and
// sends it where none did. A build that does not read the sign sends the copy either way.
//
// Each arm's session rows are held to native.NativeSessionIDMaxBytes, Envoy's bound on a session
// id, and so is every other writer's row of a session, the outbox's lookup path's and the catch-up
// pass's: event_recipients_session keys a session's addressee, a btree entry holds at most 2,704
// bytes on an 8 KiB page, and the API bounds no session id, so each writer leaves a longer session
// out rather than fail the statement it is part of. A session left out gets no row, and so no
// copy. A role's row is held to no length: no index keys a role's name.
//
// The rows are inserted in (event_id, addressee_kind, addressee) order, as every writer of
// event_recipients inserts them, so two writers of one event's keys cannot deadlock.
//
// The statement answers a row for each recipient it leaves out, for the caller to name: the event's
// id, its issue ("" for an event of none), the reason, the addressee's length in bytes, and the
// route. A session past the bound is one, with the reason of the first arm that names it and the
// route "". An issue's route that does not parse is the other, with the reason route, the length 0
// and the route itself: the API refuses to store one, and only a write in SQL can. The route's arm
// names the issue's route at rank 0 and a take-back's answer's routes after it, which do not stand
// for the issue's own, so only a row at rank 0 says the route parsed. Every event's statement has
// this one shape, since its insert is a data-modifying CTE, which runs whether or not the outer
// select reads it. It refuses rules that leave a rule out, as Arms does.
func Statement(event Event, rules Rules, latestEventID string, bind func(value any) string) (sql string, ok bool, err error) {
	arms, err := Arms(event, rules, bind)
	if err != nil || len(arms) == 0 {
		return "", false, err
	}
	sessionBound := strconv.Itoa(native.NativeSessionIDMaxBytes)
	personWords := rules.PersonWords("e")
	armColumns, recordedColumns, recordedValues := "", "", ""
	place := "row_number() over (order by kept.arm, kept.rank)"
	threaded := slices.ContainsFunc(arms, func(arm Arm) bool { return arm.Follows })
	if threaded {
		armColumns = ", follows"
		recordedColumns = ", follows_thread"
		recordedValues = ", kept.arm > " + strconv.Itoa(claimantOrder) +
			" and (kept.kind, kept.addressee) in (select kind, addressee from arms where follows)"
	}
	undecided := slices.ContainsFunc(arms, func(arm Arm) bool { return arm.Undecided })
	if undecided {
		armColumns += ", undecided"
		place += ` * case when exists (select from arms decided
		           where decided.kind = kept.kind and decided.addressee = kept.addressee and not decided.undecided) then 1 else -1 end`
	}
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
	arms (arm, rank, reason, kind, addressee, fits` + armColumns + `) as (`)
	for index, arm := range arms {
		if index > 0 {
			statement.WriteString("\n\tunion all")
		}
		statement.WriteString("\n\tselect " + strconv.Itoa(arm.Order) + ", chosen.rank, chosen.reason, chosen.kind, chosen.addressee, " +
			"chosen.kind <> 'session' or octet_length(chosen.addressee) <= " + sessionBound)
		switch {
		case arm.Follows:
			statement.WriteString(", chosen.follows")
		case threaded:
			statement.WriteString(", false")
		}
		switch {
		case arm.Undecided:
			statement.WriteString(", chosen.undecided")
		case undecided:
			statement.WriteString(", false")
		}
		statement.WriteString(" from (" + arm.Select + "\n\t) as chosen")
	}
	routed := slices.ContainsFunc(arms, func(arm Arm) bool { return arm.Order == routeOrder })
	statement.WriteString(`
	),
	kept as (
		select distinct on (kind, addressee) * from arms where fits order by kind, addressee, arm, rank
	),
	left_out as (
		select distinct on (addressee) reason, octet_length(addressee) as bytes from arms where not fits order by addressee, arm, rank
	),
	recorded as (
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, first_try_unknown` + recordedColumns + `)
		select e.id, kept.kind, kept.addressee, kept.reason, ` + place + `,
		       ` + personWords + `, true, e.created_at, false` + recordedValues + `
		from kept, e
		order by e.id, kept.kind, kept.addressee
	)
	select e.id, coalesce(owner.issue, ''), left_out.reason, left_out.bytes, ''
	from e, owner, left_out
	union all
	select e.id, owner.issue, 'route', 0, owner.route
	from e, owner
	where ` + strconv.FormatBool(routed) + ` and owner.route <> '' and not exists (select 1 from arms where arm = ` + strconv.Itoa(routeOrder) + ` and rank = 0)
`)
	return statement.String(), true, nil
}
