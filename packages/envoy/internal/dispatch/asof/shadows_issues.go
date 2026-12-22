package asof

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The shadows of an issue and of the tables its own write keeps beside it: issue_links
// (blocked_by), issue_external_links and issue_components (its own attachment). Each reads the
// issue's state from its newest issue.created, issue.updated or issue.closed event at the cut, by
// seq, from the event's payload, which holds the issue row as that write left it
// (model.IssueEventPayload, built from the issue the write read back). Each has two definitions
// (shadow): its history reader takes the event as its own typed history holds it
// (public.<table>_history), whose trigger on events (migrations 20261214100001 to 20261214100104)
// and fill write one row for each such event from its payload, and reads no public.events; its
// payload derivation, which a read binds until the history's fill is done, reads the payload in
// public.events (issueEventStateAt). An issue whose first such event is later than the cut did
// not exist at the cut and is in no shadow. The delivery-rank revisions of issues are no picked
// entity and have no history: their shadow reads the issue's newest whole-issue payload from
// public.events.

// issueStateTypes are the events whose payload is the whole issue. The predicates of the partial
// indexes events_issue_state, events_issue_parent and events_issue_blocked_by (migrations
// 20261120004315, 20261205233000, 20261205233001), which serve IssueAtCut, the payload derivations'
// reads (issueEventStateAt) and the candidate reads IssuesNamingParent and IssuesNamingBlocker,
// name exactly these types, in this order, so that the planner can prove that each index serves
// its read, and so do the predicates of the state index of each issue history
// (issues_history_state, issue_links_history_state, issue_external_links_history_state,
// issue_components_history_state), which serve the history readers' reads (issueStateAt); the
// predicates of events_issue_activity and issues_history_activity name every other type as not
// these (issueEventActivityAt, issueActivityAt): a change here needs new indexes.
var issueStateTypes = []string{"issue.created", "issue.updated", "issue.closed"}

// IssueStateTypes are the event types the issues shadow reads an issue's state from, in the order
// of the predicates of events_issue_state, events_issue_parent, events_issue_blocked_by and
// events_issue_activity.
func IssueStateTypes() []string { return slices.Clone(issueStateTypes) }

// issueClaimTypes are the events whose payload is the issue's claim alone
// (model.IssueClaimEventPayload). The predicates of the partial indexes events_issue_claim and
// issues_history_claim name exactly these types, in this order, so that the planner can prove that
// each serves its claim's read (issueEventClaimAt, issueClaimAt): a change here needs new indexes.
var issueClaimTypes = []string{"issue.claimed", "issue.released"}

// IssueClaimTypes are the event types the issues shadow reads an issue's claim from, in the order
// of the predicate of events_issue_claim.
func IssueClaimTypes() []string { return slices.Clone(issueClaimTypes) }

// The type lists of the issues' shadows as SQL lists (sqlList), each quoted once.
var (
	issueStateList = sqlList(issueStateTypes)
	issueClaimList = sqlList(issueClaimTypes)
)

// IssueStateList is the literal SQL list named in the partial index events_issue_state's predicate.
func IssueStateList() string { return issueStateList }

// issuesShadowVersionText is the text of a version of artifact_versions aliased v
// (versions.TextOf), which the search of issuesShadow and of issuesPayloadShadow reads of the
// primary document, built once.
var issuesShadowVersionText = versions.TextOf("v")

// issueStateAt is the row of history, an issue history, of the newest whole-issue event of the
// issue aliased issue at the cut, by seq. One owner's seq is its events' commit order, which
// created_at, each transaction's start, is not.
//
// The event's id is found first from the history's state index alone, which includes created_at
// and event_id, and only the one row that holds it is read from the table, by the history's unique
// key on event_id (<history>_event_id_key), an index narrower than the state index, as
// issueEventStateAt takes the event by events_issue_key_seq_key. That row is the one the inner read
// chose, of the issue and of a type of issueStateTypes, so the outer read tests neither again. A
// read that compared each event's created_at from the table fetched every event of an issue made
// after the cut and found none: at an early cut most issues are such issues, and an issue read,
// whose children's progress reads every issue, spent 1.2 to 1.6 s in those fetches on a copy of
// production's event log. The outer LIMIT keeps the read a subquery of one row; without it the
// planner flattens it into the statement, counts a fraction of a row for each issue, and plans
// the issue listing as if it held a few dozen issues (87 s on the copy).
func issueStateAt(history, issue, cut string) string {
	return `select h.* from public.` + history + ` h
			where h.event_id = (
					select hx.event_id from public.` + history + ` hx
					where hx.issue_key = ` + issue + `.key and hx.kind in ` + issueStateList + `
						and hx.created_at <= ` + cut + `
					order by hx.event_seq desc limit 1)
			limit 1`
}

// issueClaimAt is column, claimed_by or claimed_at, of the claim of the issue aliased issue at
// the cut, its newest state at the cut being state, a row of issues_history: the claim of
// whichever is newer by seq, that state's or the issue's newest issue.claimed or issue.released at
// the cut, which carries the claim alone; SQL null for no claim. It is a scalar subquery of the
// shadow's select list, one for each claim column, so a statement that reads neither column reads
// no claim: PostgreSQL drops a select-list column of an inlined WITH member that the statement
// does not read, and a lateral join it cannot drop.
func issueClaimAt(column, issue, state, cut string) string {
	return `(select x.` + column + ` from (
			select ` + state + `.event_seq, ` + state + `.` + column + `
			union all
			(select h.event_seq, h.` + column + ` from public.issues_history h
				where h.issue_key = ` + issue + `.key and h.kind in ` + issueClaimList + `
					and h.created_at <= ` + cut + `
				order by h.event_seq desc limit 1)
		) x order by x.event_seq desc limit 1)`
}

// issueActivityAt is aggregate, over e, of the events at the cut of the issue aliased i that are
// not whole-issue events, as issues_history holds them, as a scalar subquery. Its predicate names
// the type list of issues_history_activity, so that the read reads that index alone.
func issueActivityAt(aggregate, cut string) string {
	return `(select ` + aggregate + ` from public.issues_history e
				where e.issue_key = i.key and e.kind not in ` + issueStateList + ` and e.created_at <= ` + cut + `)`
}

// issuesShadow is decision 2's issues. Columns that no write changes after the insert (key,
// project_key, number, created_by, created_at) are the row's. Every other column is the newest
// payload's, as issues_history holds it in the column of its own type, a key a payload of an older
// shape lacks reading as the column's default (repo before event 3,946), with these exceptions:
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
//     from issues_history_state (the newest of them is the state's own seq), and what its other
//     events at the cut give, read from issues_history_activity (issueActivityAt), each from the
//     index alone. One index of every event of the issue would serve the newest state's read too,
//     and the planner, which takes an issue to hold a few events at an early cut, then read the
//     state of a busy issue from it and sorted its events.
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
//     cut and the text of the primary document's newest version at the cut (issue_search_vector,
//     versions.TextOf, title_lexemes), never the present text.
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
	title := `coalesce(s.title, '')`
	return `select i.key as key,
		i.project_key as project_key,
		i.number as number,
		` + title + ` as title,
		coalesce(s.status, 'triage') as status,
		s.labels as labels,
		s.parent_key as parent_key,
		s.route as route,
		i.created_by as created_by,
		i.created_at as created_at,
		greatest(
			` + issueActivityAt("max(e.created_at)", cut) + `,
			(select max(e.created_at) from public.issues_history e
				where e.issue_key = i.key and e.kind in ` + issueStateList + ` and e.created_at <= ` + cut + `),
			s.updated_at) as updated_at,
		s.closed_at as closed_at,
		greatest(s.event_seq, ` + issueActivityAt("max(e.event_seq)", cut) + `) as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select ` + issuesShadowVersionText + ` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(coalesce(s.rank, '') collate "C") as rank,
		s.priority as priority,
		s.assignee as assignee,
		` + issueClaimAt("claimed_by", "i", "s", cut) + ` as claimed_by,
		` + issueClaimAt("claimed_at", "i", "s", cut) + ` as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		s.repo as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		s.due_date as due_date
	from public.issues i
	cross join lateral (` + issueStateAt("issues_history", "i", cut) + `) s`
}

// issuesPayloadShadow is issuesShadow by the payload derivation, by the same rules: each column
// that issuesShadow takes from issues_history it takes from the newest whole-issue payload at the
// cut itself (issueEventStateAt), the claim from issueEventClaimAt and the issue's other events
// from issueEventActivityAt, through events_issue_state, events_issue_claim and
// events_issue_activity.
func issuesPayloadShadow(cut string) string {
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
			` + issueEventActivityAt("max(e.created_at)", cut) + `,
			(select max(e.created_at) from public.events e
				where e.issue_key = i.key and e.type in ` + issueStateList + ` and e.created_at <= ` + cut + `),
			(s.payload->>'updated_at')::timestamptz) as updated_at,
		(s.payload->>'closed_at')::timestamptz as closed_at,
		greatest(s.seq, ` + issueEventActivityAt("max(e.seq)", cut) + `) as last_seq,
		public.issue_search_vector(i.key, ` + title + `, (
			select ` + issuesShadowVersionText + ` from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
			where a.issue_key = i.key and a.is_primary and v.created_at <= ` + cut + `
			order by v.number desc limit 1)) as search,
		(coalesce(s.payload->>'rank', '') collate "C") as rank,
		(s.payload->>'priority')::smallint as priority,
		s.payload->>'assignee' as assignee,
		` + issueEventClaimAt("i", "s", cut) + `->'actor' as claimed_by,
		(` + issueEventClaimAt("i", "s", cut) + `->>'at')::timestamptz as claimed_at,
		i.tasks_done as tasks_done,
		i.tasks_total as tasks_total,
		i.tasks_version as tasks_version,
		public.title_lexemes(` + title + `) as title_lexemes,
		s.payload->>'repo' as repo,
		null::timestamptz as last_event_at,
		null::bigint as last_event_at_seq,
		(s.payload->>'due_date')::date as due_date
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s`
}

// deliveryRankIssueRevisionsShadow is delivery_rank_issue_revisions at the cut: each issue at the
// cut whose newest whole-issue payload carries a revision above 0 (issueEventStateAt), with that
// revision, since the table holds a row only for an issue whose revision has advanced. The
// append stores the revision the issue holds at the write into each of the issue's payloads
// (events.Broker.QueueAppend, model.IssueEventPayload.WithRankRevision), and Dispatch's writes of
// a rank input (rank, priority, a status into or out of done, parent and the issue's blocked_by
// set, the triggers of migrations 20261212070505 and 20261212070521) append the issue's
// whole-issue event in the same transaction. Two writes leave the shadow behind the table, and
// only reads at a cut (?as_of=) see it; no daemon reads a revision at a cut:
//   - During the rollout the migrations apply before the new pods start, so an older Dispatch
//     pod's write of a rank input advances the revision through the trigger and appends a payload
//     with no rank_revision. A cut after it reads 0 (no row, store.IssueRankRevisionOf) while the
//     table holds the advanced revision, until the issue's next whole-issue event.
//   - A link removed by the cascade of its target issue's delete advances the revision of the
//     issue it blocked with no event of that issue, which then reads at a later cut with the
//     revision of its last event.
func deliveryRankIssueRevisionsShadow(cut string) string {
	return `select i.key as issue_key,
		(s.payload->>'rank_revision')::bigint as revision
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	where (s.payload->>'rank_revision')::bigint > 0`
}

// issueEventStateAt is the newest whole-issue event of the issue aliased issue at the cut, by seq,
// read from public.events: its seq, its created_at and its payload. One owner's seq is its events'
// commit order, which created_at, each transaction's start, is not. The seq is found first from
// events_issue_state alone, which includes created_at, and only the one event that holds it is
// read from the table (an issue's seq is unique, events_issue_key_seq_key), as issueStateAt finds
// a history's row by its event's id; the outer LIMIT keeps the read a subquery of one row. The
// payload derivations of the issue shadows and the delivery-rank revisions' shadow read it.
func issueEventStateAt(issue, cut string) string {
	return `select e.seq, e.created_at, e.payload from public.events e
			where e.issue_key = ` + issue + `.key and e.type in ` + issueStateList + `
				and e.seq = (
					select sx.seq from public.events sx
					where sx.issue_key = ` + issue + `.key and sx.type in ` + issueStateList + `
						and sx.created_at <= ` + cut + `
					order by sx.seq desc limit 1)
			limit 1`
}

// issueEventClaimAt is issueClaimAt read from public.events, for issuesPayloadShadow: the claim
// of whichever is newer by seq, the payload of state (issueEventStateAt) or the issue's newest
// issue.claimed or issue.released at the cut, through events_issue_claim, as a JSON value; SQL
// null for no claim. It is a scalar subquery of the shadow's select list, one for each claim
// column, as issueClaimAt is.
func issueEventClaimAt(issue, state, cut string) string {
	return `(select ` + jsonValue("x.claim") + ` from (
			select ` + state + `.seq, ` + state + `.payload->'claim' as claim
			union all
			(select e.seq, e.payload->'claim' from public.events e
				where e.issue_key = ` + issue + `.key and e.type in ` + issueClaimList + `
					and e.created_at <= ` + cut + `
				order by e.seq desc limit 1)
		) x order by x.seq desc limit 1)`
}

// issueEventActivityAt is issueActivityAt read from public.events, for issuesPayloadShadow. Its
// predicate names the type list of events_issue_activity, so that the read reads that index alone;
// that index's predicate also holds issue_key is not null, which e.issue_key = i.key implies.
func issueEventActivityAt(aggregate, cut string) string {
	return `(select ` + aggregate + ` from public.events e
				where e.issue_key = i.key and e.type not in ` + issueStateList + ` and e.created_at <= ` + cut + `)`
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

// IssueAtCut is the SQL test that a read at the cut cut (a timestamptz literal) holds the issue
// whose key the text expression key gives, where that read takes the issue's present row while
// IssueUnchangedAfter holds of it and the issues shadow's row where it does not, as api's
// searchAsOfIssueThen does: a whole-issue event of the issue is at or before the cut, or the
// issue's present row is unchanged after the cut. It is false for a key that names no issue, a
// null key included. The test names key twice, so key is an expression that is cheap to read
// again, such as a column or a member of a jsonb value; the second time is inside the read of the
// present row, aliased present_issue as api's reads of a present issue row are, so key names no
// alias present_issue of the statement around it.
//
// The first half is the shadow's own rule. issuesShadow holds an issue of public.issues where
// issueStateAt, the read of the issue's newest event of issueStateTypes at or before the cut in
// issues_history, gives a row, and that read gives one exactly where such an event exists, since
// the history holds a row of each of them. This test reads the events themselves, and names the
// same types, so that the planner can read it from the partial index events_issue_state, whose
// predicate names them, by the issue's key, testing created_at, which the index includes, on the
// index's entries. It names events bare, so in a statement bound to a cut it reads the events
// shadow, the events at or before the cut, which tests created_at as issueStateAt does: it is for a
// statement at a cut alone. The shadow reads the present row beside its history row, and this half
// needs no such read: events.issue_key references issues(key) (0001_init), so the present row
// exists wherever such an event does. The second half is the present row's read: it holds at each
// cut at or after the row's updated_at, of a row with a whole-issue event or without one
// (IssueUnchangedAfter names the writers that leave a row with none). So the test holds exactly
// where searchAsOfIssueThen gives the issue a row. The first half comes first because it holds for
// every issue that a route created before the cut, so such an issue costs one probe of
// events_issue_state and no read of its row.
func IssueAtCut(key, cut string) string {
	return `(exists (select 1 from events state_event
                            where state_event.issue_key = ` + key + ` and state_event.type in ` + issueStateList + `)
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = ` + key + ` and ` + IssueUnchangedAfter("present_issue", cut) + `))`
}

// IssuesNamingParent is the select of the key of each issue that a whole-issue event names under
// parent, the payload's parent: one row for each such event, so an issue that several of them
// name reads once for each. parent is a SQL expression, such as $1 or a column of the statement
// around it (i.key, s.key). It names events bare, so in a statement bound to a cut it reads the
// events shadow, the events at or before the cut, and the planner reads it from
// events_issue_parent (migration 20261205233000), keyed by the parent and by created_at at or
// before the cut. It is for a statement at a cut alone: a present read by parent_key keeps the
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
// state is the issues_history row of the issue's newest whole-issue event at or before the cut
// (issueStateAt), whose parent_key the history's trigger and fill copy from that event's
// payload->>'parent', the expression this select tests, so that event names the parent here. An
// issue moved away from the parent before the cut is named too, by its earlier events, so a reader
// keeps its own filter on parent_key beside this one, and that filter decides the answer.
func IssuesNamingParent(parent string) string {
	return `select e.issue_key from events e where e.type in ` + issueStateList + ` and e.payload->>'parent' = ` + parent
}

// IssuesNamingBlocker is the select of the key of each issue that a whole-issue event names as
// blocked by target, an element of the payload's blocked_by array: one row for each such event,
// so an issue that several of them name reads once for each. target is a SQL expression, such as
// $1, which the select casts to text. It names events bare, so in a statement bound to a cut it
// reads the events shadow, and the planner reads it from the GIN index events_issue_blocked_by
// (migration 20261205233001) by the containment test. Its type test is the index's whole
// predicate, so it tests the payload by containment alone, and a bitmap heap scan's recheck of
// each match reads the payload once: a test of the payload that the predicate needed repeated here
// would be rechecked as well, and would read a payload out of its row once more for each match
// (the migration's header gives the measurement). A GIN index has no order by time, so that read
// takes every whole-issue event that names target and drops those after the cut by created_at. It
// is for a statement at a cut alone: a present read by target_key keeps the table's own index,
// issue_links_target.
//
// At a cut target_key is a value the issue_links shadow takes from a payload, and PostgreSQL
// pushes no filter on it into the shadow, so a read by target_key builds the state of every
// issue to keep the few that name the target. A reader takes each candidate key from this select
// once, through a distinct (api's issueCandidates), and the shadow then builds the state of those
// issues alone; api's issueBlocksStatementAtCut reads it.
//
// The issues it names are a superset of the issues whose links at the cut name target. The
// shadow's targets are the text elements of the blocked_by array in the payload of the issue's
// newest whole-issue event at or before the cut, as issue_links_history keeps them
// (issueLinksShadow), and model.Issue.BlockedBy writes each element as a JSON string, so for each
// target that array holds the string target, and so contains the one-string array this select
// tests it with. An issue that dropped target before the cut is named too, by its earlier events,
// so a reader keeps its own filter on target_key beside this one, and that filter decides the
// answer.
func IssuesNamingBlocker(target string) string {
	return `select e.issue_key from events e where e.type in ` + issueStateList +
		` and e.payload->'blocked_by' @> jsonb_build_array((` + target + `)::text)`
}

// issueLinksShadow is each blocked_by link the issue's newest payload at the cut names (the
// table's one kind, issue_links_kind_check), as issue_links_history keeps its targets, in their
// order. A write of blocked_by deletes the issue's links and inserts the new set (writeBlockedBy,
// api/issue_parent.go), each with the write's now(); so a present row whose created_at is at or
// before the cut is the row as it stood, and a link whose row was written again since takes the
// time of the payload's own event, at which it stood.
func issueLinksShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at
	from public.issues i
	cross join lateral (` + issueStateAt("issue_links_history", "i", cut) + `) s
	cross join lateral unnest(s.target_keys) with ordinality as b(target_key, position)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut
}

// issueLinksPayloadShadow is issueLinksShadow by the payload derivation, which reads the targets
// of blocked_by in the newest payload at the cut itself (issueEventStateAt).
func issueLinksPayloadShadow(cut string) string {
	return `select i.key as issue_key,
		'blocked_by'::text as kind,
		b.target_key as target_key,
		coalesce(l.created_at, s.created_at) as created_at
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements_text(` + jsonArray(`s.payload->'blocked_by'`) + `) as b(target_key)
	left join public.issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		and l.target_key = b.target_key and l.created_at <= ` + cut
}

// issueExternalLinksShadow is each external link the issue's newest payload at the cut names, as
// issue_external_links_history keeps each element's url and kind, in their order. An element that
// is no object or names no url holds a null url and is no link. A link the request gave no kind is
// stored as 'url' (api/issue_patch.go), and the payload, read back from the table, carries the
// stored kind.
func issueExternalLinksShadow(cut string) string {
	return `select i.key as issue_key,
		x.url as url,
		coalesce(nullif(x.kind, ''), 'url') as kind
	from public.issues i
	cross join lateral (` + issueStateAt("issue_external_links_history", "i", cut) + `) s
	cross join lateral unnest(s.urls, s.kinds) with ordinality as x(url, kind, position)
	where x.url is not null`
}

// issueExternalLinksPayloadShadow is issueExternalLinksShadow by the payload derivation, which
// reads each element of external_links in the newest payload at the cut itself
// (issueEventStateAt).
func issueExternalLinksPayloadShadow(cut string) string {
	return `select i.key as issue_key,
		x.link->>'url' as url,
		coalesce(nullif(x.link->>'kind', ''), 'url') as kind
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	cross join lateral jsonb_array_elements(` + jsonArray(`s.payload->'external_links'`) + `) as x(link)
	where jsonb_typeof(x.link) = 'object' and x.link->>'url' is not null`
}

// issueComponentsShadow is the issue's own attachment at the cut, read from the effective
// attachment its newest payload carries (model.IssueComponents), as issue_components_history keeps
// its mode, its reason and its inherited_from: the issue has a row of its own exactly when that
// attachment is its own, mode explicit or none with no inherited_from. A mode is held only where
// the payload's components is an object. A write leaves the row stamped with the write's now(),
// created_at and updated_at both, whether it inserts the row or updates it in place
// (writeIssueComponents, api/issue_components.go); a present row last written at or before the
// cut gives its times, and one written again since takes the time of the payload's own event. The
// members of an explicit attachment are issue_component_members, which no shadow holds: the
// component split is left out at a cut (reason M).
func issueComponentsShadow(cut string) string {
	return `select i.key as issue_key,
		s.mode as mode,
		s.reason as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at
	from public.issues i
	cross join lateral (` + issueStateAt("issue_components_history", "i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	where s.mode in ('explicit', 'none')
		and s.inherited_from is null`
}

// issueComponentsPayloadShadow is issueComponentsShadow by the payload derivation, which reads the
// attachment from the newest payload at the cut itself (issueEventStateAt).
func issueComponentsPayloadShadow(cut string) string {
	return `select i.key as issue_key,
		s.payload->'components'->>'mode' as mode,
		s.payload->'components'->>'reason' as reason,
		coalesce(c.created_at, s.created_at) as created_at,
		coalesce(c.updated_at, s.created_at) as updated_at
	from public.issues i
	cross join lateral (` + issueEventStateAt("i", cut) + `) s
	left join public.issue_components c on c.issue_key = i.key and c.updated_at <= ` + cut + `
	where jsonb_typeof(s.payload->'components') = 'object'
		and s.payload->'components'->>'mode' in ('explicit', 'none')
		and s.payload->'components'->>'inherited_from' is null`
}
