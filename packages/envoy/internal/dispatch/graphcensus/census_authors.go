package graphcensus

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// answerer is the person node an asks row's answer names, as asks.AnswererOf names it. It reads
// `asks k`.
var answerer = askrows.RowAnswererOf("k")

func authorNode(actor string) string {
	return `array_to_string(` + actorAuthor(actor) + `, ':')`
}

func authoredLink(actor string) string {
	return `case when ` + actor + `->>'kind' <> '` + graphstore.KindSession + `'
		           or octet_length(coalesce(` + actor + `->>'id', '')) <= ` + addressBound + `
		      then '` + graphstore.TupleAuthoredBy + `>' || ` + authorNode(actor) + ` end`
}

// actorAuthor is the node graphstore.AuthorOf reads off a stored actor, the SQL expression actor,
// as one value: an array of two, the node's kind and its id, or null for an actor that names
// nobody. The login an actor of kind user carries is a person, and so is the owner a personal
// token's actor carries, each canonicalised the way user_threads_login canonicalises a login
// (migration 0095, which is model.CanonicalLogin in SQL); a session's id is the session. It is
// spelled once here for every reading of who wrote a row: the far end of the authored_by a
// comment's or a run's row states (authorNode, which authoredLink reads) and the people an actor
// names (actorPeople, read by commentWriterPeople and commentPeople).
func actorAuthor(actor string) string {
	return `case
			when ` + actor + `->>'kind' = 'user' and coalesce(` + actor + `->>'id', '') <> ''
				then array['` + graphstore.KindPerson + `', user_threads_login(` + actor + `->>'id')]
			when ` + actor + `->>'kind' = 'session' and coalesce(` + actor + `->>'id', '') <> ''
				then array['` + graphstore.KindSession + `', ` + actor + `->>'id']
			when coalesce(` + actor + `->>'owner', '') <> ''
				then array['` + graphstore.KindPerson + `', user_threads_login(` + actor + `->>'owner')]
		end`
}

func actorPeople(actor string) string {
	return `
		select authored.node[2] from (select ` + actorAuthor(actor) + `) authored (node)
		where authored.node[1] = '` + graphstore.KindPerson + `'
		union all
		select ` + actor + `->>'owner'
		where ` + provedSessionOwner(actor)
}

// provedSessionOwner is true of a stored actor, the SQL expression actor, that is a session the
// server proved: the actor is the session and its act names that same session, or the actor is a
// proven session whose proven act names the daemon that acted for it, and the session is within
// the store's bound. Its `owner`, where it names one, is then the person the session belongs to,
// whom the write that stored the actor ties to the session by an alias_of tuple and makes a node
// of (graphstore.AuthorFacts). It is actorPeople's second arm.
func provedSessionOwner(actor string) string {
	return actor + `->>'kind' = 'session' and coalesce(` + actor + `->>'id', '') <> ''
		  and (` + actor + `->'act'->>'session' = ` + actor + `->>'id'
		       or (` + actor + `->'proven' = 'true'::jsonb
		           and ` + actor + `->'act'->'session_proven' = 'true'::jsonb
		           and ` + actor + `->'act'->>'session' <> ` + actor + `->>'id'))
		  and octet_length(` + actor + `->>'id') <= ` + addressBound
}

// commentWriters are the comments the store holds, each as the actor that wrote it and the time it
// was written: every comments row the store holds (refs.CommentInTheStore) but a moved post's whose
// node the comment pass has not stated yet (movedClass). It is who wrote a comment, as
// commentWriterPeople and recordedSessions read it.
var commentWriters = `
	select c.author as actor, c.created_at as at
	from comments c` + refs.CommentStoreJoins + `
	where ` + refs.CommentInTheStore + ` and not ` + movedClass

// commentWriterPeople is each person a comment the store holds names as its writer
// (commentWriters), one row for each such comment and person. It reads each comment's actor
// through actorPeople: the person graphstore.AuthorOf reads off it (actorAuthor) and, where the
// actor is a session the server proved within the store's bound, that session's owner
// (provedSessionOwner).
//
// Only the comments the store holds name anybody here (refs.CommentInTheStore): a comment
// anchored to or owned by a document whose address is past the bound is left whole out of the
// store, so it states no authored_by and makes no author node, and a person whose only comment is
// one of those is no node of the store and no difference of this census.
var commentWriterPeople = `
	select user_threads_login(author.login) as login
	from (` + commentWriters + `) written
	cross join lateral (` + actorPeople("written.actor") + `
	) author (login)
	where author.login is not null and user_threads_login(author.login) <> ''`

// commentPeople are the people the census holds to a person node, each once: who wrote a comment
// the store holds (commentWriterPeople), and the people an ask, a decision or a reading of the
// store names, below.
//
// The backfill gives the people comments name their nodes in its comment pass (writeCommentBatch,
// graphstore.AuthorFacts) and needs no pass of its own for them: a row names its author to that
// pass.
//
// An ask whose row names its node names people too: its author, read as a comment's is
// (actorPeople; graphstore.AskFacts states its authored_by), and the person whose answer it holds,
// whose node its answered_by and decided_by point at (asks.Settle). A node is history and never
// goes, as a session that once followed an ask still owes its node (recordedSessions), so a person
// whose answer a reopen took off the row is still the person that answer named: every person an
// ask's answered_by or decided_by ever named, asserted or retracted since, is read here off the
// store's own log, which holds that answer still. Only an answer the store took names anybody so,
// and an answer a build before the store wrote and took off again names nobody. The log is read
// from the person's node through graph_tuples_as_of_in, whose partial predicate the arm states
// beside its join, so the planner keys the index rather than reading the table whole.
//
// Who wrote each decision, reading and ask the store holds an authored_by or decided_by of names
// people too, and so does every person an ask's answer ever named, and every author of a lens, a
// finding, a risk or a constraint and of a run whose row is gone (storedAuthors, read as
// the relation authors names: censusAuthors where the census binds what it read once,
// inlineAuthors where a statement reads it itself), and so does the owner the server proved of
// each such writer that is a session (storedOwners).
//
// The authors of the runs going_requests holds are read off each row's author by the same two
// rules as a comment's (actorPeople), since the run's writer (graphstore.InteractionFacts) states
// its author through graphstore.AuthorFacts as the comment path does.
func commentPeople(authors string) string {
	return `
	select distinct user_threads_login(author.login) as login
	from (
		select named.login
		from (` + commentWriterPeople + `) named
		union all
		select ask_author.login
		from asks k
		cross join lateral (` + actorPeople("k.author") + `
		) ask_author (login)
		where k.node_kind is not null
		union all
		select ` + answerer + ` from asks k where k.node_kind is not null and k.answer is not null
		union all
		select runner.login
		from going_requests r
		cross join lateral (` + actorPeople("r.author") + `
		) runner (login)
		union all
		select stored.id from ` + authors + ` where stored.kind = '` + graphstore.KindPerson + `'
		union all
		select owner.login from (` + storedOwners(authors) + `) owner
	) author (login)
	where author.login is not null and user_threads_login(author.login) <> ''`
}

// reasoningAuthored is the author every lens, finding (graphstore.FindingIDSQL), risk and
// constraint states now, as (kind, id, at) (storedAuthors): the far end of its current
// authored_by into a person or a session. Their one writer (api's WriteReasoningNodes)
// states that tuple to the writer graphstore.AuthorOf names of the node's made_by, and that
// writer's own node beside it (graphstore.AuthorFacts), whatever the credential proved (spec v46
// R12), so the far end is a person or a session the store owes a node, and the owner the server
// proved of a session is read off its alias_of (storedOwners). A node written on the shared
// bearer, or by a pod on a session its body names, names that session, which is so on both sides;
// a node whose made_by names only a workload states none, and that workload is on neither.
var reasoningAuthored = currentAuthors(`(` + kindIn("held.kind", []string{graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint}) +
	` or (held.kind = '` + refs.BlockNodeKind + `' and ` + graphstore.FindingIDSQL("held.id") + `))`)

// goneRunsAuthored is the author every run whose row is gone states now - one the sweep stated gone
// and removed the rows of an hour after it was asked (api's SweepGoingRequests), or one a process
// of the release before deleted an hour old during a roll, whose interaction the sweep or the
// backfill stated gone (backfillGoneRuns) - in the shape of reasoningAuthored. The row that named
// the author went with the run, so the store's own record of the writer stands on the row side, as
// it does for a reasoning node: an author's node is history and stays, and without this a person
// whose one write was such a run would read as a node no row projects.
var goneRunsAuthored = currentAuthors(`held.kind = '` + graphstore.KindInteraction + `' and held.state = '` + graphstore.StateGone + `'`)

var storedAuthors = `
	select r.to_kind as kind, r.to_id as id, r.created_at as at
	from block_refs r
	where r.kind = '` + graphstore.TupleDecidedBy + `'
	  and r.to_kind in ('` + graphstore.KindPerson + `', '` + graphstore.KindSession + `')
	union all
	` + currentAuthors(`held.kind = '`+refs.BlockNodeKind+`' and held.supertag = '`+refs.ReadingSupertag+`'`) + `
	union all
	` + currentAuthors(`held.kind = '`+graphstore.KindAsk+`'`) + `
	union all
	` + reasoningAuthored + `
	union all
	` + goneRunsAuthored + `
	union all
	` + writtenHistory + `
	union all
	` + answeredHistory

const censusAuthors = `unnest($1::text[], $2::text[], $3::timestamptz[]) stored (kind, id, at)`

var inlineAuthors = `(` + storedAuthors + `) stored`

var censusAuthorsRead = `select stored.kind, stored.id, stored.at from (` + storedAuthors + `
	union all
	` + agreedHistory + `) stored`

var answeredHistory = `select answered.kind, answered.id, answered.made_at from graph_nodes answered
		where answered.kind = '` + graphstore.KindPerson + `' and exists (
			select 1 from graph_tuples t
			where t.to_kind = answered.kind and t.to_kind <> '` + graphstore.KindValue + `' and t.to_id = answered.id
			  and t.kind in ('` + graphstore.TupleAnsweredBy + `', '` + graphstore.TupleDecidedBy + `', '` + graphstore.TupleRemovedBy + `')
			  and t.from_kind = '` + graphstore.KindAsk + `')`

var writtenHistory = `select writer.kind, writer.id, writer.made_at
	from graph_nodes writer
	where writer.kind in ('` + graphstore.KindPerson + `', '` + graphstore.KindSession + `') and exists (
		select 1 from graph_tuples t
		where t.to_kind = writer.kind and t.to_kind <> '` + graphstore.KindValue + `' and t.to_id = writer.id
		  and t.kind in ('` + graphstore.TupleDecidedBy + `', '` + graphstore.TupleAuthoredBy + `')
		  and t.from_kind = '` + refs.BlockNodeKind + `')`

var agreedHistory = `select agreed.kind, agreed.id, agreed.made_at
	from graph_nodes agreed
	where agreed.kind = '` + graphstore.KindPerson + `' and agreed.id in (
		select held.login from ` + agreements.OnDecisions + ` held
		union all
		select lower(e.actor->>'id') from events e
		where e.type = 'decision.kept' and e.actor->>'kind' = 'user' and e.issue_key is not null)`

func currentAuthors(holders string) string {
	return `select written.to_kind, written.to_id, written.at
	from graph_nodes held
	cross join lateral (
		` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.at, t.asserted`,
		`t.from_kind = held.kind and t.from_id = held.id and t.kind = '`+graphstore.TupleAuthoredBy+`'
		  and t.to_kind <> '`+graphstore.KindValue+`' and t.to_kind in ('`+graphstore.KindPerson+`', '`+graphstore.KindSession+`')`) + `
	) written
	where ` + holders + ` and written.asserted`
}

func storedOwners(authors string) string {
	return `
	select owner.to_id as login
	from (select distinct stored.id from ` + authors + ` where stored.kind = '` + graphstore.KindSession + `') writer
	cross join lateral (
		` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_id, t.asserted`,
		`t.from_kind = '`+graphstore.KindSession+`' and t.from_id = writer.id and t.kind = '`+graphstore.TupleAliasOf+`'
		  and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) owner
	where owner.asserted`
}

// recordedSessions are the sessions a row of the store names or an event of the log has named,
// each once, with the first event that named it (null for a session only a row names) and the
// earliest time a row or an event names it. They are every write R14 records a session from: a
// comment a session wrote (graphstore.AuthorOf), as its row names it (commentWriters); every
// session an attempt reached - a comment mention's and a direct post's alike, a moved post's among
// them, whose message's attempts are its comment's - whether the outbox's record states it
// (outbox.deliveredGraph) or the attempt's own settle does (graphstore.QueueReached), and a
// fallback copy an older build's outbox published on a session's agent subject in either form or on
// Dispatch's form of its copy (subjectnames.AgentSessionSQL); an ask a session opened, every session that follows an ask
// now, and every session an ask.follower_added event ever named (asks.Follow), so a follower added
// and removed before the store existed is held to a node as well. A node is history and never goes,
// so a session that once followed still owes it. So does every session a thread.follower_added or
// thread.follower_removed event named: a leave is a link of the thread's first comment to the session
// too, and can be its first. The same holds of a session that asked: every
// session an ask.opened event named as the ask's author is read too, so a session that asked still
// owes its node whatever becomes of the ask's row, and the log keeps addressing it. And every
// session that wrote a decision, a reading or an ask the store names an author of (storedAuthors).
//
// A comment mention's attempt is read twice for the same reason: as its row, and as the
// comment.delivery receipt its settle appends in the transaction that records the session
// (api's SettleRelayIntent), from which the outbox records that session as well
// (outbox.mentionReached). The attempt's row cannot exist without its comment, and the receipt
// keeps its state and its session id in the log whatever becomes of either, so a session only a
// mention reached stays held to that receipt. A fallback copy's row carries no foreign key to its
// comment, and it holds its session as the attempt's receipt does.
//
// R14 is exact about which attempt is a delivery: an attempt the listener took is one, and a
// pending or failed one is not. So this binds the two states that mean it
// (model.DeliveryTakenStatesSQL), on an attempt's row and on its receipt alike, the test the
// writers bind too (graphstore.QueueReached, outbox.mentionReached): an attempt still pending has
// reached nobody yet and a failed one never will, and counting either here would hold the store to
// a node no writer is meant to have written. A queued attempt later answered is read by the same
// test before and after, so the flip to sent owes no node the settle did not already write.
//
// Only the comments the store holds name a session here (commentWriters), for the reason
// commentWriterPeople binds the same: a comment left out of the store records no author at all.
// The author of a run going_requests holds is a session here where the row's author is one, and
// the author of a reasoning node, or of a run whose row is gone, where its authored_by names one
// (storedAuthors).
//
// It is one definition read by two: the census's session row side and the backfill's session
// pass (backfillSessions), so the sessions the backfill gives a node are exactly the sessions the
// census holds to one, as addressedRoles is for roles. authors is the relation storedAuthors is
// read as: the census binds what it read once (censusAuthors), the backfill reads it in its own
// statement (inlineAuthors).
func recordedSessions(authors string) string {
	return `
	select id, min(event) as event, min(at) as at from (
		select written.actor->>'id' as id, null::bigint as event, written.at
		from (` + commentWriters + `) written
		where written.actor->>'kind' = 'session' and coalesce(written.actor->>'id', '') <> ''
		union all
		select r.author->>'id', null, r.created_at from going_requests r
		where r.author->>'kind' = 'session' and coalesce(r.author->>'id', '') <> ''
		union all
		select d.session_id, null, d.created_at from comment_deliveries d
		where coalesce(d.session_id, '') <> '' and d.state in ` + model.DeliveryTakenStatesSQL + `
		union all
		select ` + subjectnames.AgentSessionSQL("f.destination") + `, null, f.created_at
		from comment_fallback_copies f
		where f.published
		union all
		select a.author->>'id', null, a.created_at from asks a
		where a.author->>'kind' = 'session' and coalesce(a.author->>'id', '') <> ''
		union all
		select f.session_id, null, f.since from ask_followers f
		union all
		select case when e.type in ('ask.follower_added', 'thread.follower_added', 'thread.follower_removed', 'comment.delivery')
		              then e.payload->>'session_id'
		            when e.payload->'author'->>'kind' = 'session' then e.payload->'author'->>'id' end,
		       e.id, e.created_at
		from events e
		where e.type in ('ask.follower_added', 'thread.follower_added', 'thread.follower_removed', 'ask.opened')
		   or (e.type = 'comment.delivery' and e.payload->>'state' in ` + model.DeliveryTakenStatesSQL + `)
		union all
		select stored.id, null, stored.at from ` + authors + ` where stored.kind = '` + graphstore.KindSession + `'
	) sessions
	where id is not null and id <> ''
	group by id`
}

// addressedRoles are the roles a row of the store addresses now or an event of the log has ever
// addressed (R19), each once, with the first event that named it, null for a role only a row
// names. The rows are an attempt's target, a moved post's among them, and an issue's route as they
// stand now. The events are the route every issue event recorded the issue under, the target
// every message event recorded, the target of each mention a comment's create or edit event named,
// and each role an answer's text named (an ask.answered event's named_targets). A node is history
// and never goes, so an issue routed to one role and then re-routed to another still owes the first
// its node and its page: issues.route names only the second, and the issue's own events name both.
//
// It is one definition read by two: the census's role and page row side (roleNames)
// and the backfill's role pass (backfillRoles), so the roles the backfill gives a node are
// exactly the roles the census holds to one. The publisher writes a role's node and its page from
// those same fields of those same events (outbox.addressedRoles), whether or not it routed
// anything to the role. Every role a row names now was named by the event its write appended, so
// the two sides agree once the outbox has read the log; a role named by an event the outbox has
// not read yet is a row with no node until it does.
//
// It reads every event of eight types, which no index narrows, so a census reads it once and binds
// the names into every statement that reads the role and page rows (projection.names).
const addressedRoles = `
	select name, min(event) as event from (
		select substring(d.target from 6) as name, null::bigint as event
		from comment_deliveries d where d.target like 'role:%'
		union all
		select substring(i.route from 6), null from issues i where i.route like 'role:%'
		union all
		select substring(addressed.target from 6), e.id
		from events e
		cross join lateral (
			select e.payload->>'route' where e.type in ('issue.created', 'issue.updated', 'issue.closed')
			union all
			select e.payload->>'target' where e.type in ('message.created', 'message.answered')
			union all
			select mention->>'target'
			from jsonb_array_elements(case when e.type in ('comment.created', 'comment.edited')
			                                and jsonb_typeof(e.payload->'mentions') = 'array'
			                               then e.payload->'mentions' end) mention
			union all
			select named.target
			from jsonb_array_elements_text(case when e.type = 'ask.answered'
			                                     and jsonb_typeof(e.payload->'named_targets') = 'array'
			                                    then e.payload->'named_targets' end) named (target)
		) addressed (target)
		where e.type in ('issue.created', 'issue.updated', 'issue.closed',
		                 'message.created', 'message.answered', 'comment.created', 'comment.edited', 'ask.answered')
		  and addressed.target like 'role:%'
	) roles
	where name <> ''
	group by name`

const roleNames = `select addressed.name from (` + addressedRoles + `) addressed`

func readNames(ctx context.Context, tx pgx.Tx, kind, names string, args []any) ([]string, error) {
	rows, err := tx.Query(ctx, names, args...)
	if err != nil {
		return nil, fmt.Errorf("read the %s row side: %w", kind, err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read a name of the %s row side: %w", kind, err)
		}
		read = append(read, name)
	}
	return read, rows.Err()
}

type storedWriters struct {
	kinds, ids []string
	ats        []time.Time
}

func readStoredAuthors(ctx context.Context, tx pgx.Tx) (*storedWriters, error) {
	rows, err := tx.Query(ctx, censusAuthorsRead)
	if err != nil {
		return nil, fmt.Errorf("read who wrote the decisions, readings and asks the store holds: %w", err)
	}
	defer rows.Close()
	authors := &storedWriters{kinds: []string{}, ids: []string{}, ats: []time.Time{}}
	for rows.Next() {
		var kind, id string
		var at time.Time
		if err := rows.Scan(&kind, &id, &at); err != nil {
			return nil, fmt.Errorf("read one who wrote a decision, a reading or an ask: %w", err)
		}
		authors.kinds, authors.ids, authors.ats = append(authors.kinds, kind), append(authors.ids, id), append(authors.ats, at)
	}
	return authors, rows.Err()
}
