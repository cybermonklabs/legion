package asof

import (
	"slices"
	"strings"
)

// The shadows of an issue and of the tables its own write keeps beside it: issue_links
// (blocked_by), issue_external_links and issue_components (its own attachment). Each reads the
// issue's state from its newest issue.created, issue.updated or issue.closed payload at the cut,
// by seq: the payload holds the issue row as that write left it (model.IssueEventPayload, built
// from the issue the write read back). An issue whose first such event is later than the cut did
// not exist at the cut and is in no shadow.
//
// Each shadow reads the issue's present row under the viewer's row security and finds the row's
// events at the cut through an owner-run function given the issue's key alone (form F2,
// migration 20261129182417): the events of an issue the viewer reads are that issue's own, so the
// key reveals nothing hidden, and the read of the event log meets no policy of its own, which
// would run the events rule for each event it read.

// issueStateTypes are the events whose payload is the whole issue. The predicate of the partial
// index events_issue_state (migration 20261120004315) names exactly these types, in this order,
// so that the planner can prove that the index serves the shadow's read, and so do the predicates
// of events_issue_parent and events_issue_blocked_by (20261205233000, 20261205233001), which
// serve the candidate reads IssuesNamingParent and IssuesNamingBlocker; the predicate of
// events_issue_activity names every other type as not these (dispatch_issue_changed_at and
// dispatch_issue_activity_seq_at): a change here needs new indexes and new owner lookups.
var issueStateTypes = []string{"issue.created", "issue.updated", "issue.closed"}

// IssueStateTypes are the event types the issues shadow reads an issue's state from, in the order
// of the predicates of events_issue_state, events_issue_parent, events_issue_blocked_by and
// events_issue_activity.
func IssueStateTypes() []string { return slices.Clone(issueStateTypes) }

// issueClaimTypes are the events whose payload is the issue's claim alone
// (model.IssueClaimEventPayload). The predicate of the partial index events_issue_claim names
// exactly these types, in this order, so that the planner can prove that the index serves the
// claim's read (dispatch_issue_claim_at): a change here needs a new index.
var issueClaimTypes = []string{"issue.claimed", "issue.released"}

// IssueClaimTypes are the event types the issues shadow reads an issue's claim from, in the order
// of the predicate of events_issue_claim.
func IssueClaimTypes() []string { return slices.Clone(issueClaimTypes) }

// IssueStateList is the literal SQL list named in the partial index events_issue_state's predicate.
func IssueStateList() string {
	quoted := make([]string, len(issueStateTypes))
	for index, value := range issueStateTypes {
		quoted[index] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return "(" + strings.Join(quoted, ", ") + ")"
}

// issueStateAt is the newest whole-issue event of the issue aliased issue at the cut, by seq:
// its seq, its created_at and its payload, read by dispatch_issue_state_at. One owner's seq is its
// events' commit order, which created_at, each transaction's start, is not.
//
// The function finds the seq first from events_issue_state alone, which includes created_at, and
// reads only the one event that holds it from the table (an issue's seq is unique,
// events_issue_key_seq_key). A read that compared each event's created_at from the table fetched
// every event of an issue made after the cut and found none: at an early cut most issues are such
// issues, and an issue read, whose children's progress reads every issue, spent 1.2 to 1.6 s in
// those fetches on a copy of production's event log. The function is declared at rows 1, which
// keeps the planner from counting a fraction of a row for each issue and planning the issue
// listing as if it held a few dozen issues (87 s on the copy, when the read was a subquery the
// planner flattened into the statement).
func issueStateAt(issue, cut string) string {
	return `select s.seq, s.created_at, s.payload from public.dispatch_issue_state_at(` + issue + `.key, ` + cut + `) s`
}

// issueClaimAt is the claim of the issue aliased issue at the cut, its newest state at the cut
// being state: the claim of whichever is newer by seq, that state's payload or the issue's newest
// issue.claimed or issue.released at the cut (dispatch_issue_claim_at), which carries the claim
// alone; SQL null for no claim. It is a scalar subquery of the shadow's select list, one for each
// claim column, so a statement that reads neither column reads no claim: PostgreSQL drops a
// select-list column of an inlined WITH member that the statement does not read, and a lateral
// join it cannot drop.
func issueClaimAt(issue, state, cut string) string {
	return `(select ` + jsonValue("x.claim") + ` from (
			select ` + state + `.seq, ` + state + `.payload->'claim' as claim
			union all
			select c.seq, c.claim from public.dispatch_issue_claim_at(` + issue + `.key, ` + cut + `) c
		) x order by x.seq desc limit 1)`
}

// issuesShadow is decision 2's issues. Columns that no write changes after the insert (key,
// project_key, number, created_by, created_at) are the row's. Every other column is the newest
// payload's, a key a payload of an older shape lacks reading as the column's default (repo before
// event 3,946), with these exceptions:
//
//   - claimed_by and claimed_at: the claim of whichever is newer by seq, that payload or the
//     newest issue.claimed or issue.released, which carries the claim alone (issueClaimAt).
//
//   - last_seq: the newest seq of the issue's events at the cut, as the append sets it
//     (events.Broker.QueueAppend).
//
//   - updated_at: the latest created_at of the issue's events at the cut, which the append keeps
//     with greatest(), or the payload's own updated_at when that is later.
//
//     Each of the two is the greater of what the issue's whole-issue events at the cut give, read
//     from events_issue_state (the newest of them is the state's own seq), and what its other
//     events at the cut give, read from events_issue_activity (dispatch_issue_changed_at and
//     dispatch_issue_activity_seq_at), each from the index alone. One index of every event of the
//     issue would serve the newest state's read too, and the planner, which takes an issue to hold
//     a few events at an early cut, then read the state of a busy issue from it and sorted its
//     events.
//
//   - closed_at: the newest payload's alone, never the row's. The payload is the record of the
//     close: a close's issue.closed carries the stamp that the row keeps, which the close takes
//     after its asks' document writes (clock_timestamp(), api/issue_patch.go), and a later write
//     of the issue, a reopen included, appends a payload of its own and changes no earlier one.
//     A close written before INFRA-4620 holds the first stamp, the start of its transaction.
//     That is earlier than the row's stamp by at most the length of the close's own transaction.
//     Every read at a cut has that error already, since an event's created_at is the start of its
//     transaction (a write that commits after the cut can read as made before it), so closed_at
//     is not named absent. At a cut inside a close's own transaction, after its start and before
//     its stamp, closed_at can be later than the cut.
//
//   - rank: the payload's, in the column's collation "C" (migration 0049): rank compares its
//     base-62 digits as bytes, and a text read from a payload takes the database's default
//     collation, which orders the ranks U, Z and a as a, U, Z.
//
//   - search and title_lexemes: what the issues_search trigger computes, from the title at the
//     cut and the primary document's newest version at the cut (issue_search_vector, title_lexemes),
//     never the present text.
//
//   - tasks_done, tasks_total and tasks_version: the row's present values. Progress at a cut is
//     counted in Go from the primary document's version at the cut (decision 9).
//
//   - last_event_at and last_event_at_seq: SQL null, as a row holds the pair before
//     20261125144002 fills it. A reader takes a null pair for unknown and probes the event of
//     last_seq instead (api's priorityReadQuery), here the shadow's last_seq at the cut, so it
//     reads the issue's newest event at the cut. The row's present pair names the issue's newest
//     event now, which can be later than the cut, and the pair at the cut is that same probe; so
//     the shadow reads neither, and a statement pays nothing for the two columns.
func issuesShadow(cut string) string {
	title := `coalesce(s.payload->>'title', '')`
	return `select i.key as key,
		i.project_key as project_key,
		i.number as number,
		` + title + ` as title,
		coalesce(s.payload->>'status', 'triage') as status,
		` + textArray(`s.payload->'labels'`) + ` as labels,
		s.payload->>'parent' as parent_key,
		s.payload->>'route' as route,
		i.created_by as created_by,
		i.created_at as created_at,
		greatest(
			(select c.changed_at from public.dispatch_issue_changed_at(i.key, ` + cut + `) c),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, (select a.seq from public.dispatch_issue_activity_seq_at(i.key, ` + cut + `) a)) as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select v.markdown from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		` + issueClaimAt("i", "s", cut) + `->'actor' as claimed_by,
		(` + issueClaimAt("i", "s", cut) + `->>'at')::timestamptz as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		s.payload->>'repo' as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		(s.payload->>'due_date')::date as due_date
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s`
}

// IssueUnchangedAfter is the SQL test that no event of the issue whose present row the alias
// issue names began after the cut cut (a timestamptz literal), read off that row alone: its
// updated_at is at or before the cut. It reads no event. Every event the issues shadow reads of
// an issue - its whole-issue events, its claims and the rest of its activity - names the issue as
// its owner, and the append of each keeps the row's updated_at at or past the event's created_at
// in the event's own statement (events.Broker.QueueAppend, greatest(issues.updated_at,
// appended.created_at)); and no write moves updated_at back (api's issueUpdatedNow and
// issueClaimedNow take the greatest too). So an issue whose updated_at is at or before the cut
// has no event after the cut. An issue whose updated_at passed the cut with no event after it, a
// patch whose clock_timestamp() is later than its event's start, is read from the shadow, which
// answers it the same. Before release 21.0.0 a claim or a release could move an issue's
// updated_at back (CHANGELOG.md: those writes "now" keep the later value), so a row written then
// could hold an updated_at before its newest event.
//
// No event after the cut is not an issue at the cut: the shadow holds an issue only where a
// whole-issue event of it is at or before the cut (issueStateAt), and the test is exact on an
// issue whose row came with such an event. The create writes each row so: api's createIssueFrom
// (issue_create.go) inserts the row and appends its issue.created in one transaction, and the
// row's created_at and updated_at and the event's created_at are each that transaction's now().
// Two writers leave a row with no whole-issue event: cmd/dispatch-seed, whose writeIssues
// (write_core.go) records no event of an issue, and a reset of the event log that keeps the issue
// rows, whose issues textversions' seedIssue reads from their rows. The browser suite's fixtures
// insert such rows too (e2e/delivery-seed.ts). On such a row the
// test holds at every cut at or after its updated_at, and the shadow holds no issue at any cut:
// a reader that takes the present row in place of the shadow's then answers an issue the shadow
// does not, as api's message arm keeps a message whose issue the shadow's inner join drops, and
// the other arms give a title, a status and a project where the shadow gives none.
//
// Where it holds, the newest whole-issue event at the cut (s) is the issue's newest of all, and
// it carries the issue as its write read the row back (model.IssueEventPayload), so the shadow's
// title and status are the row's; its updated_at, the greatest of its events' times and that
// payload's own, is the row's, which is the greatest of the same writes. The shadow reads one
// input more, the primary document's version at the cut, for search and title_lexemes alone; a
// reader that takes columns of the present row in place of the shadow's takes neither of those
// (api's searchAsOfIssueThen).
func IssueUnchangedAfter(issue, cut string) string {
	return `(` + issue + `.updated_at <= ` + cut + `)`
}

// IssueAtCut tests whether searchAsOfIssueThen gives the issue a row at cut:
// a whole-issue event exists at or before cut, or the present row is unchanged.
// Events is unqualified so Bind reads its shadow at cut, under the viewer's row security.
// The event types imply events_issue_state's predicate; its included created_at answers the cut.
// The key is computed behind offset 0 before either lookup, keeping both comparisons leakproof
// even when the caller passes a JSON member of a post window's map entry (form F1).
func IssueAtCut(key, cut string) string {
	return `(select
                    exists (select 1 from events state_event
                            where state_event.issue_key = issue_address.key and state_event.type in ` + IssueStateList() + `)
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = issue_address.key and ` + IssueUnchangedAfter("present_issue", cut) + `)
                  from (select ` + key + ` as key offset 0) issue_address)`
}

// IssuesNamingParent is the select of the key of each issue that a whole-issue event at or before
// the cut names under parent, the payload's parent: one row for each such event, so an issue that
// several of them name reads once for each. parent is a SQL expression, such as $1 or a column of
// the statement around it (i.key, s.key), and cut one of the cut, such as a parameter
// ($2::timestamptz). It reads them through dispatch_issues_naming_parent (migration
// 20261206113010, form F3), which reads events_issue_parent (migration 20261205233000) as
// the owner, keyed by the parent and by created_at at or before the cut: the payload's ->> is not
// leakproof, so under row security the request role would read no index for it. The function
// applies events' own policy to each event and answers keys alone, which the statement reads under
// row security. It is for a statement at a cut alone: a present read by parent_key keeps the
// table's own index, issues_parent_key.
//
// At a cut parent_key is a value the issues shadow takes from a payload, and PostgreSQL pushes no
// filter on it into the shadow, a NOT MATERIALIZED member (Shadows), so a read by parent_key
// builds the state of every issue to keep the few under the parent. A reader takes each candidate
// key from this select once, through a distinct (api's issueCandidates), and the shadow then
// builds the state of those issues alone; api's issueChildrenStatementAtCut and
// issueProgressLateralAtCut read it.
//
// The issues it names are a superset of the issues whose state at the cut has that parent. That
// state is the payload of the issue's newest whole-issue event at or before the cut
// (issueStateAt), and the shadow's parent_key is the same expression of it, s.payload->>'parent',
// so that event names the parent here. An issue moved away from the parent before the cut is
// named too, by its earlier events, so a reader keeps its own filter on parent_key beside this
// one, and that filter decides the answer.
func IssuesNamingParent(parent, cut string) string {
	return `select f.issue_key from public.dispatch_issues_naming_parent(` + parent + `, ` + cut + `) f`
}

// IssuesNamingBlocker is the select of the key of each issue that a whole-issue event at or before
// the cut names as blocked by target, an element of the payload's blocked_by array: one row for
// each such event, so an issue that several of them name reads once for each. target is a SQL
// expression, such as $1, which the select casts to text, and cut one of the cut, as
// IssuesNamingParent takes it. It reads them through dispatch_issues_naming_blocker (migration
// 20261206113010, form F3), which reads the GIN index events_issue_blocked_by (migration
// 20261205233001) as the owner by the containment test, since the payload's -> is not leakproof,
// applies events' own policy to each event and answers keys alone, which the statement reads
// under row security. The function's type test is the index's whole predicate, so it tests the
// payload by containment alone, and a bitmap heap scan's recheck of each match reads the payload
// once: a test of the payload that the predicate needed repeated there would be rechecked as well,
// and would read a payload out of its row once more for each match (the index migration's header
// gives the measurement). A GIN index has no order by time, so that read takes every whole-issue
// event that names target and drops those after the cut by created_at. It is for a statement at a
// cut alone: a present read by target_key keeps the table's own index, issue_links_target.
//
// At a cut target_key is a value the issue_links shadow takes from a payload, and PostgreSQL
// pushes no filter on it into the shadow, so a read by target_key builds the state of every
// issue to keep the few that name the target. A reader takes each candidate key from this select
// once, through a distinct (api's issueCandidates), and the shadow then builds the state of those
// issues alone; api's issueBlocksStatementAtCut reads it.
//
// The issues it names are a superset of the issues whose links at the cut name target. The
// shadow's targets are the text elements of the blocked_by array in the payload of the issue's
// newest whole-issue event at or before the cut (issueLinksShadow), and model.Issue.BlockedBy
// writes each element as a JSON string, so for each target that array holds the string target,
// and so contains the one-string array this select tests it with. An issue that dropped target
// before the cut is named too, by its earlier events, so a reader keeps its own filter on
// target_key beside this one, and that filter decides the answer.
func IssuesNamingBlocker(target, cut string) string {
	return `select f.issue_key from public.dispatch_issues_naming_blocker((` + target + `)::text, ` + cut + `) f`
}

// issueLinksShadow is each blocked_by link the issue's newest payload at the cut names (the
// table's one kind, issue_links_kind_check). A write of blocked_by deletes the issue's links and
// inserts the new set (writeBlockedBy, api/issue_parent.go), each with the write's now(); so a
// present row whose created_at is at or before the cut is the row as it stood, and a link whose
// row was written again since takes the time of the payload's own event, at which it stood. As
// the table's policy reads a link through both its issues, the shadow reads the target's present
// row too, under the viewer's row security: a link to an issue the viewer does not see is no
// link of the shadow, as it is no row of the table. Every target a payload names is an issue,
// which a write refuses otherwise, so the owner reads every link the payload names.
func issueLinksShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at,
		null::text as rule_project,
		null::text as target_rule_project
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as b(target_key)
	join public.issues target on target.key = b.target_key
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut
}

// issueExternalLinksShadow is each external link the issue's newest payload at the cut names. A
// link the request gave no kind is stored as 'url' (api/issue_patch.go), and the payload, read
// back from the table, carries the stored kind.
func issueExternalLinksShadow(cut string) string {
	return `select i.key as issue_key,
		x.link->>'url' as url,
		coalesce(nullif(x.link->>'kind', ''), 'url') as kind,
		null::text as rule_project
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements(` + jsonArray(`s.payload->'external_links'`) + `) as x(link)
	where jsonb_typeof(x.link) = 'object' and x.link->>'url' is not null`
}

// issueComponentsShadow is the issue's own attachment at the cut, read from the effective
// attachment its newest payload carries (model.IssueComponents): the issue has a row of its own
// exactly when that attachment is its own, mode explicit or none with no inherited_from. A write
// leaves the row stamped with the write's now(), created_at and updated_at both, whether it inserts
// the row or updates it in place (writeIssueComponents, api/issue_components.go); a present row
// last written at or before the cut gives its times, and one written again since takes the time
// of the payload's own event. The members of an explicit attachment are issue_component_members,
// which no shadow holds: the component split is left out at a cut (reason M).
func issueComponentsShadow(cut string) string {
	return `select i.key as issue_key,
		s.payload->'components'->>'mode' as mode,
		s.payload->'components'->>'reason' as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at,
		null::text as rule_project
	from public.issues i
	cross join lateral (` + issueStateAt("i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	where jsonb_typeof(s.payload->'components') = 'object'
		and s.payload->'components'->>'mode' in ('explicit', 'none')
		and s.payload->'components'->>'inherited_from' is null`
}
