package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// The search table's worker keeps search_items, and the per-project term statistics beside it
// (20261202123349), from the event log after the commit: each batch reads the events above its
// cursor, search_items_cursor, up to the event log's safe horizon, takes the `keyword` marks of
// search_upkeep_marks (20261202123348) that the writes appending no event leave (MarkSearchItem),
// and takes the rows of search_items_queue (20261201082432), whose triggers this release keeps
// for the release before (SearchItemsIndex.batch). One process of all those serving the database
// runs it, under the duty hold SearchItemsIndexHold (api.RunSearchItemsIndex); a test or a tool
// runs it with no hold (IndexToHorizon).
//
// Every writer of search_items writes through one path (indexSearchItems, and the fill's batch):
// it reads each item's row from the live tables (searchItemSources), writes it or deletes it, and
// moves the statistics by what the item adds now less what search_items_counted says the
// statistics counted of it (countSearchItems). The release before's queue drain writes
// search_items and no statistics, so a delta never starts from search_items.

// SearchItemsIndexHold is the duty hold the search table's worker runs under in a serving
// process, one process at a time (duty.TryHold): each batch of a holder checks, in its own
// transaction, that duty_holds still names it (searchItemsHoldCheckQuery).
const SearchItemsIndexHold = "search-items-index"

const (
	// searchItemsIndexEvents and searchItemsIndexBytes bound the events one batch reads: at most
	// 500, and of those the first whose payloads come to at most 2 MB, the first one whatever its
	// size, counted over the events of a type the map reads (searchItemsEventRules), as the
	// keyword fill counts its own (textversions' batchEvents and batchBytes). An event of another
	// type counts nothing.
	searchItemsIndexEvents = 500
	searchItemsIndexBytes  = 2 << 20
	// searchItemsIndexMarks is how many `keyword` marks one batch takes, the bound of
	// SearchItemsQueueBatch for the same reason: each is an item the batch reads.
	searchItemsIndexMarks = 500
	// searchItemsIndexReread and searchItemsIndexRereadMax pace IndexToHorizon's reads of the
	// horizon while it stands below an id an observation saw: 1 s, doubling to 8 s, as the keyword
	// fill's toHorizon reads it.
	searchItemsIndexReread    = time.Second
	searchItemsIndexRereadMax = 8 * time.Second
)

// The lines a batch writes.
const (
	searchItemsIndexBatchLine = "dispatch: the search table's worker wrote a batch"
	searchItemsIndexResetLine = "dispatch: the event log was reset under the search table's cursor; the worker emptied the table and its statistics and fills it again"
	searchItemsIndexEventLine = "dispatch: the search table's worker cannot read the item an event names; it passes over the event"
)

// The two lines of the load test's search stamps (SearchItemsIndex.Stamps, cmd/dispatch's
// DISPATCH_SEARCH_STAMPS=on, read by `loadgen search-lag`): SearchStampCommittedLine for each item
// a write of a searchable item named, logged by the process that committed the write once its
// Commit returned (events.Broker.Publish), and SearchStampTakenLine for each item the worker took,
// logged once its batch's Commit returned. Each names the item by kind and id, what named it by
// SearchStampEvent (the event's id) or SearchStampMark (the `keyword` mark's id), and the moment
// as at, in RFC 3339 with nanoseconds in UTC. A `keyword` mark has a taken line alone: the store
// runs no hook after a write's commit, and a mark is written by the write's own statement
// (MarkSearchItem and the statements beside it), so nothing logs its commit.
const (
	SearchStampCommittedLine = "dispatch: search stamp committed"
	SearchStampTakenLine     = "dispatch: search stamp taken"
	SearchStampEvent         = "event"
	SearchStampMark          = "mark"
)

// LogSearchStamp logs one search stamp line on logger: line, the item of kind and id, source
// (SearchStampEvent or SearchStampMark) and its id, and at.
func LogSearchStamp(logger *slog.Logger, line, kind, id, source string, sourceID int64, at time.Time) {
	logger.Info(line, "kind", kind, "id", id, source, sourceID, "at", at.UTC().Format(time.RFC3339Nano))
}

// SearchItemsHorizon is what the worker reads of the event log's safe horizon: *events.Horizon,
// which this package cannot name, since events imports it. SafeOrAwait answers H, HeldBack
// whether a reader that read up to H may have left an event committed above it unread, and Reset
// forgets what was observed of a log since reset.
type SearchItemsHorizon interface {
	SafeOrAwait(ctx context.Context) (int64, error)
	HeldBack(safe int64) bool
	Reset()
}

// MarkSearchItem marks the item of kind and id for the search table's worker, in tx, the write's
// own transaction: one row of search_upkeep_marks of the source `keyword`, naming the item's kind
// in kind and its id in key, as search_items keys it, and leaving items, title, spec_version and
// version_id null. A write of a searchable item that appends no event calls it, since the worker
// would otherwise never learn of the write; the worker takes and deletes the mark in its next
// batch. Only that worker reads or deletes a `keyword` mark.
func MarkSearchItem(ctx context.Context, tx pgx.Tx, kind, id string) error {
	if _, err := tx.Exec(ctx, `insert into public.search_upkeep_marks (source, kind, key) values ('keyword', $1, $2)`, kind, id); err != nil {
		return fmt.Errorf("mark %s %s for the search table: %w", kind, id, err)
	}
	return nil
}

// queueSearchItemMarksQuery is MarkSearchItem's mark of each item of kind $1 whose id is in $2.
const queueSearchItemMarksQuery = `insert into public.search_upkeep_marks (source, kind, key) select 'keyword', $1::text, unnest($2::text[])`

// QueueSearchItemMarks is MarkSearchItem for a write that queues its statements on a write
// phase's batch rather than running them at once: one `keyword` mark of each item of kind whose
// id is in ids, run where b runs, in the write's own transaction, after the statements queued
// before it.
func QueueSearchItemMarks(b *WriteBatch, kind string, ids []string) {
	b.Queue("mark the "+kind+"s for the search table", queueSearchItemMarksQuery, kind, ids)
}

// queueSearchItemNodeMarksQuery marks, as MarkSearchItem does, the item of each node of $1 and $2
// (kind, id) whose row's source_event is one of $3: the node of an issue, a document, a comment,
// an ask or a message, as searchItemSources names an item's node (an issue's by its key, a
// document's as an artifact by its ref_key, a post's by its id). A node of another kind, and an
// artifact node no artifacts row names, mark nothing. Each node probes its own row through
// graph_nodes' primary key, behind an offset 0, as graphstore's append reads the marks of a node
// write.
const queueSearchItemNodeMarksQuery = `insert into public.search_upkeep_marks (source, kind, key)
	select 'keyword', case when node.kind = 'artifact' then 'document' else node.kind end,
	       case when node.kind = 'artifact' then a.id::text else node.id end
	  from (
		select moved.kind, moved.id
		from unnest($1::text[], $2::text[]) as moved(kind, id)
		cross join lateral (
			select g.source_event from graph_nodes g
			where g.kind = moved.kind and g.id = moved.id
			offset 0
		) held
		where held.source_event = any($3::bigint[])
	  ) as node (kind, id)
	  left join public.artifacts a on node.kind = 'artifact' and a.ref_key = node.id
	 where node.kind in ('issue', 'comment', 'ask', 'message') or a.id is not null`

// QueueSearchItemNodeMarks queues on b, after the statements queued before it, the `keyword` mark
// of the item of each node of kinds and ids, pairwise, whose row carries one of sourceEvents
// (queueSearchItemNodeMarksQuery). It is for a write of graph_nodes that changes who may read an
// item and appends no event of the item's (graphstore's queueVisibilityMarks), which knows the
// node and the marks its write leaves on the node's row, and not the item. Its statement names
// search_upkeep_marks, so a writer that may run on a schema before 20261202123348 reads
// SearchUpkeepMarksPresent before it queues it.
func QueueSearchItemNodeMarks(b *WriteBatch, kinds, ids []string, sourceEvents []int64) {
	b.Queue("mark the items whose node's visibility moved", queueSearchItemNodeMarksQuery, kinds, ids, sourceEvents)
}

// searchUpkeepMarksPresentQuery answers whether the schema holds search_upkeep_marks
// (20261202123348), read from the catalogue as searchItemsCursorPresentQuery reads the worker's
// cursor.
const searchUpkeepMarksPresentQuery = `select to_regclass('public.search_upkeep_marks') is not null`

// SearchUpkeepMarksPresent answers searchUpkeepMarksPresentQuery in tx. A store left by a release
// before 20261202123348 holds no such table, and nothing there reads a `keyword` mark, so a write
// this build runs over one, such as the backfill that reproduces such a store
// (graphcensus.BackfillBeforeAskNodes), queues no QueueSearchItemNodeMarks there: graphstore's
// Write and Caused read this once for a write of an item's node (graphstore's itemsMarkable). A
// write queued on a request's or a worker's write phase reads nothing, since this build's boot
// migrates past 20261202123348 before either runs.
func SearchUpkeepMarksPresent(ctx context.Context, tx pgx.Tx) (bool, error) {
	var present bool
	if err := tx.QueryRow(ctx, searchUpkeepMarksPresentQuery).Scan(&present); err != nil {
		return false, fmt.Errorf("look for the search table's marks: %w", err)
	}
	return present, nil
}

// searchItemsEvent is what a batch reads of one event (searchItemsEventsQuery): its id, its type,
// its time, its own issue column, and the payload's members a rule reads its items by.
type searchItemsEvent struct {
	id        int64
	typ       string
	createdAt time.Time
	// issueKey is the event's issue_key column: the issue that owns the event, an issue
	// document's events included (api's ownerForArtifact).
	issueKey *string
	// The payload's members: key and primary_artifact_id of an issue's event, artifact_id of an
	// artifact.version, artifact.id of every other document event, and id and issue_key of a
	// comment's, an ask's and a message's.
	key, primaryArtifactID, artifactID, artifactObjectID, itemID, payloadIssueKey *string
}

// searchItemsEventRule is what one event type changes of search_items: the kind of the item its
// payload names and the member it names it by, and what more it changes.
type searchItemsEventRule struct {
	kind string
	id   func(e searchItemsEvent) *string
	// primaryDocument is an issue.created, which also names the issue's primary document by the
	// payload's primary_artifact_id: the create writes version 1 of it in its own transaction,
	// and that document never gets an event of its own.
	primaryDocument bool
	// issueOfDocument is a document's event that also changes the issue whose primary document
	// the document is (an issue's text holds its primary document's markdown), read from the
	// live artifacts row.
	issueOfDocument bool
	// blockAsks is artifact.version, which also changes every ask on a block of the document
	// (asks.block_artifact_id), whose project the ask's row reads through the document.
	blockAsks bool
	// onIssue is a message's event, which names its message only when the message is on an
	// issue, the payload's issue_key or else the event's: the message arm searches no direct
	// message.
	onIssue bool
}

func searchItemsPayloadKey(e searchItemsEvent) *string            { return e.key }
func searchItemsPayloadArtifactID(e searchItemsEvent) *string     { return e.artifactID }
func searchItemsPayloadArtifactObject(e searchItemsEvent) *string { return e.artifactObjectID }
func searchItemsPayloadID(e searchItemsEvent) *string             { return e.itemID }

// eachItem calls add with each item e names directly by the rule, as a batch claims it: the item
// its payload names and an issue.created's primary document; the items read from the live rows
// after (claimEvents) are not among them. It answers false, calling nothing, for an event whose
// payload names no item its source can read. A message's event on no issue names nothing, since
// the message arm searches no direct message, and answers true.
func (rule searchItemsEventRule) eachItem(e searchItemsEvent, add func(kind, id string)) bool {
	if rule.onIssue && e.payloadIssueKey == nil && e.issueKey == nil {
		return true
	}
	id := rule.id(e)
	if id == nil || !searchItemIDReadable(rule.kind, *id) {
		return false
	}
	add(rule.kind, *id)
	if rule.primaryDocument && e.primaryArtifactID != nil && searchItemIDReadable("document", *e.primaryArtifactID) {
		add("document", *e.primaryArtifactID)
	}
	return true
}

// EachSearchItemOfEvent calls each with the kind and the id of every item of search_items an event
// names directly, as the worker claims it from that event (searchItemsEventRule.eachItem): typ is
// the event's type, issueKey its issue_key column and payload its payload, read through its JSON
// as searchItemsEventsQuery reads the stored one. An event of a type the map does not read names
// none, and so does one whose payload names no item its source can read. It is the committed side
// of the search stamps (SearchStampCommittedLine), which events.Broker.Publish logs.
func EachSearchItemOfEvent(typ string, issueKey *string, payload any, each func(kind, id string)) error {
	rule, ok := searchItemsEventRules[typ]
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode the payload of a %s event: %w", typ, err)
	}
	var members struct {
		Key               payloadText     `json:"key"`
		PrimaryArtifactID payloadText     `json:"primary_artifact_id"`
		ArtifactID        payloadText     `json:"artifact_id"`
		Artifact          json.RawMessage `json:"artifact"`
		ID                payloadText     `json:"id"`
		IssueKey          payloadText     `json:"issue_key"`
	}
	if err := json.Unmarshal(encoded, &members); err != nil {
		return fmt.Errorf("read the payload of a %s event: %w", typ, err)
	}
	// ->'artifact'->>'id' is null for an artifact that is no object.
	var artifact struct {
		ID payloadText `json:"id"`
	}
	_ = json.Unmarshal(members.Artifact, &artifact)
	rule.eachItem(searchItemsEvent{
		typ: typ, issueKey: issueKey,
		key: members.Key.text, primaryArtifactID: members.PrimaryArtifactID.text, artifactID: members.ArtifactID.text,
		artifactObjectID: artifact.ID.text, itemID: members.ID.text, payloadIssueKey: members.IssueKey.text,
	}, each)
	return nil
}

// payloadText is a payload member as ->> reads it: a string's text, any other value's JSON text,
// and nil for null or a member that is absent.
type payloadText struct{ text *string }

func (p *payloadText) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		return nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		text = string(raw)
	}
	p.text = &text
	return nil
}

// searchItemsEventRules is the map from an event type to the items of search_items it changes.
// Every other type is in searchItemsUnchangingTypes, with the reason it changes no item:
// TestEveryEventTypeIsSortedForTheSearchTable holds each member of contracts.DispatchEventTypes in
// exactly one of the two.
//
// An issue document's events carry the issue's key in issue_key and no artifact_id
// (api/artifact_removal.go, ownerForArtifact), so the document's id is read from the payload, as
// every rule here reads its item's id.
var searchItemsEventRules = map[string]searchItemsEventRule{
	"issue.created":    {kind: "issue", id: searchItemsPayloadKey, primaryDocument: true},
	"issue.updated":    {kind: "issue", id: searchItemsPayloadKey},
	"issue.closed":     {kind: "issue", id: searchItemsPayloadKey},
	"artifact.created": {kind: "document", id: searchItemsPayloadArtifactObject, issueOfDocument: true},
	"artifact.renamed": {kind: "document", id: searchItemsPayloadArtifactObject, issueOfDocument: true},
	"artifact.version": {kind: "document", id: searchItemsPayloadArtifactID, issueOfDocument: true, blockAsks: true},
	"artifact.removed": {kind: "document", id: searchItemsPayloadArtifactObject},
	"comment.created":  {kind: "comment", id: searchItemsPayloadID},
	"comment.answered": {kind: "comment", id: searchItemsPayloadID},
	"comment.edited":   {kind: "comment", id: searchItemsPayloadID},
	"comment.deleted":  {kind: "comment", id: searchItemsPayloadID},
	"ask.opened":       {kind: "ask", id: searchItemsPayloadID},
	"ask.edited":       {kind: "ask", id: searchItemsPayloadID},
	"ask.answered":     {kind: "ask", id: searchItemsPayloadID},
	"ask.resolved":     {kind: "ask", id: searchItemsPayloadID},
	"ask.handed_back":  {kind: "ask", id: searchItemsPayloadID},
	"message.created":  {kind: "message", id: searchItemsPayloadID, onIssue: true},
	"message.answered": {kind: "message", id: searchItemsPayloadID, onIssue: true},
	"message.edited":   {kind: "message", id: searchItemsPayloadID, onIssue: true},
	"message.deleted":  {kind: "message", id: searchItemsPayloadID, onIssue: true},
}

// searchItemsUnchangingTypes names each event type that changes no item of search_items, with the
// reason. A row holds an item's project, issue, author, written time, node, name, text and vector
// (searchItemSources), and these change none of them. A write that changes one of those and
// appends an event of a type here also appends the event that carries the change (a delivery
// reply its comment.created, an accepted suggestion its artifact.version), or appends none of its
// own and marks the item (MarkSearchItem).
var searchItemsUnchangingTypes = map[string]string{
	"issue.claimed":                             "an issue's claim is its state, not its text",
	"issue.released":                            "an issue's claim is its state, not its text",
	"issue.deployed":                            "an issue's deploy is its state, not its text",
	"issue.pull_request_attribution_changed":    "an issue's pull request is its state, not its text",
	"issue.pull_request_closed":                 "an issue's pull request is its state, not its text",
	"issue.role_holders_changed":                "an issue's role holders are its state, not its text",
	"child.added":                               "a child issue is its parent's state, not its text",
	"child.removed":                             "a child issue is its parent's state, not its text",
	"child.status":                              "a child's status is its parent's state, not its text",
	"artifact.human_edited":                     "a notice of a document's edit: the edit's own artifact.version carries the text",
	"artifact.approved":                         "a review of a document changes none of its rows' columns",
	"artifact.changes_requested":                "a review of a document changes none of its rows' columns",
	"block.repaired":                            "a repair's new wording rides its ask.edited and its document's artifact.version",
	"block.invalid":                             "it records a block's state, not a text",
	"decision.kept":                             "a kept decision is a row of decision_keeps, not an item",
	"document.retired":                          "a retirement changes the document's role and graph state, not the columns search_items stores",
	"ask.asked_of":                              "it leaves the ask's question, options and answer alone",
	"ask.anchor_refreshed":                      "it leaves the ask's question, options and answer alone",
	"ask.follower_added":                        "it leaves the ask's question, options and answer alone",
	"ask.follower_removed":                      "it leaves the ask's question, options and answer alone",
	"ask.rewriting":                             "it starts an ask_rewrites run; the applied wording has its own ask.edited event",
	"ask.rewrite_failed":                        "it records a failed ask_rewrites run and changes no ask wording",
	"thread.follower_added":                     "it leaves the thread's comments alone",
	"thread.follower_removed":                   "it leaves the thread's comments alone",
	"comment.resolved":                          "a comment's resolve leaves its body and its edit time alone",
	"comment.reopened":                          "a comment's reopen leaves its body and its edit time alone",
	"comment.anchor_refreshed":                  "a comment's anchor is no column of its row",
	"comment.delivery":                          "a delivery carries no text: a delivery reply is its own comment.created",
	"suggestion.accepted":                       "the accepted suggestion changes the document through its own artifact.version",
	"suggestion.rejected":                       "the comment's body does not change",
	"message.delivery":                          "a message's delivery carries no text",
	"message.accepted":                          "a message's acceptance carries no text",
	"message.withdrawn":                         "a message's withdrawal carries no text",
	"role.undelivered":                          "a role's delivery carries no text",
	"result.recorded":                           "a result is not an issue, document, comment, ask or message",
	"result.retracted":                          "a result is not an issue, document, comment, ask or message",
	"deploy.recorded":                           "a deploy is not an issue, document, comment, ask or message",
	"project.created":                           "a project is not an item: its items come with events of their own",
	"project.updated":                           "a project's name and settings are no column of an item's row",
	"project.access_changed":                    "project access is read at query time, and no row holds it",
	"project.controller_changed":                "a project's controller binding changes no searchable text",
	"settings.architecture_source.updated":      "a setting is not an issue, document, comment, ask or message",
	"settings.project_default_assignee.updated": "a setting is not an issue, document, comment, ask or message",
	"settings.repo_project.updated":             "a setting is not an issue, document, comment, ask or message",
	"settings.spec_source.updated":              "a setting is not an issue, document, comment, ask or message",
	"architecture.synced":                       "an architecture sync is not an issue, document, comment, ask or message",
	"architecture.sync_failed":                  "an architecture sync is not an issue, document, comment, ask or message",
	"user_state.updated":                        "a person's state is not an issue, document, comment, ask or message",
	"user_agent_state.updated":                  "a person's state is not an issue, document, comment, ask or message",
	"user_thread_state.updated":                 "a person's state is not an issue, document, comment, ask or message",
	"subscription.remove_requested":             "a subscription is not an issue, document, comment, ask or message",
	"subscription.removed":                      "a subscription is not an issue, document, comment, ask or message",
	"handoff.recorded":                          "a handoff is not an issue, document, comment, ask or message",
	"priority.updated":                          "a priority is not an issue, document, comment, ask or message",
}

// searchItemsEventTypes is the types searchItemsEventRules reads, sorted: the types whose payload
// searchItemsEventsQuery counts against the batch's bound.
var searchItemsEventTypes = func() []string {
	types := make([]string, 0, len(searchItemsEventRules))
	for typ := range searchItemsEventRules {
		types = append(types, typ)
	}
	slices.Sort(types)
	return types
}()

// searchItemsEventsQuery reads one batch's events: those above the cursor ($1) and at or below
// the safe horizon ($2), in id order, at most $3 of them, and of those the first whose payloads,
// counted for the types of $5 alone, come to at most $4, the first one whatever its size. Of each
// it reads the payload's members a rule reads (searchItemsEvent), each with ->>, which answers
// null rather than failing on a payload of another shape, and the number of events the read took
// before its bound on bytes.
const searchItemsEventsQuery = `
with candidates as (
       select e.id, e.type, e.created_at, e.issue_key,
              e.payload->>'key' as key, e.payload->>'primary_artifact_id' as primary_artifact_id,
              e.payload->>'artifact_id' as artifact_id, e.payload->'artifact'->>'id' as artifact_object_id,
              e.payload->>'id' as item_id, e.payload->>'issue_key' as payload_issue_key,
              case when e.type = any($5::text[]) then octet_length(e.payload::text) else 0 end as size
         from public.events e
        where e.id > $1 and e.id <= $2
        order by e.id
        limit $3),
     sized as (
       select c.*, sum(c.size) over (order by c.id) as running,
              row_number() over (order by c.id) as n, count(*) over () as candidates
         from candidates c)
select s.id, s.type, s.created_at, s.issue_key, s.key, s.primary_artifact_id, s.artifact_id,
       s.artifact_object_id, s.item_id, s.payload_issue_key, s.candidates
  from sized s
 where s.n = 1 or s.running <= $4
 order by s.id`

// The statements of a batch's transaction (SearchItemsIndex.batch) but its read of the events.
const (
	// searchItemsBatchBoundsQuery bounds the batch's transaction: a pause between its statements
	// of 10 s at most, which ends the transaction of a holder frozen inside a batch and so frees
	// the cursor row, as the keyword fill's batch bounds its own. It sets no lock_timeout: a batch
	// waits for the shared lock behind the fill's batch and the release before's queue drain,
	// each a short transaction of its own, rather than fail.
	searchItemsBatchBoundsQuery = `select set_config('idle_in_transaction_session_timeout', '10s', true)`
	// searchItemsLockCursorQuery locks the cursor row for the batch's transaction, so two batches
	// write one after the other: the second reads the cursor the first moved.
	searchItemsLockCursorQuery = `select event_id, event_at, reach from public.search_items_cursor where id = 1 for update`
	// searchItemsCreateCursorQuery creates the cursor row where none is, at no event and with no
	// reach, recording the holder $1: so the worker takes every event of the log.
	searchItemsCreateCursorQuery = `insert into public.search_items_cursor (id, event_id, holder) values (1, 0, $1)
	    on conflict (id) do nothing`
	// searchItemsHoldCheckQuery answers whether holder $2 may write a batch under hold $1:
	// duty_holds names it live, and the cursor row names no holder, this one, or one whose hold
	// is gone (the keyword fill's holdCheckQuery, on this cursor).
	searchItemsHoldCheckQuery = `select exists (select from public.duty_holds h
	                    where h.name = $1 and h.holder = $2 and h.expires_at > now())
	       and (c.holder is null or c.holder = $2
	            or not exists (select from public.duty_holds o
	                            where o.name = $1 and o.holder = c.holder and o.expires_at > now()))
	  from public.search_items_cursor c
	 where c.id = 1`
	// searchItemsLogCheckQuery reads the newest event's id (0 for an empty log) and the
	// created_at of the event at the cursor $1 (null where no row holds it), in one statement so
	// both describe one log: events.EventCursorCheck's statement, which this package cannot call,
	// since events imports it. searchItemsLogWasReset reads the two as EventLogWasReset does.
	searchItemsLogCheckQuery = `select coalesce((select max(id) from public.events), 0), (select created_at from public.events where id = $1)`
	// searchItemsTakeMarksQuery takes the oldest $1 `keyword` marks, through
	// search_upkeep_marks_source (source, id), and answers each one's id and the item it names.
	// The marks of every other source are another reader's, and stay.
	searchItemsTakeMarksQuery = `
	delete from public.search_upkeep_marks
	 where id in (select id from public.search_upkeep_marks where source = 'keyword' order by id limit $1)
	returning id, kind, key`
	// searchItemsTermQueueQuery answers whether the related terms refresh's queue holds a row,
	// which the caller drains after the batch (api.RunSearchItemsIndex).
	searchItemsTermQueueQuery = `select exists (select from public.search_term_queue)`
	// searchItemsPrimaryIssuesQuery answers the issue of each document of $1 that is its issue's
	// primary document, from the live row.
	searchItemsPrimaryIssuesQuery = `select a.issue_key from public.artifacts a
	 where a.id = any($1::uuid[]) and a.is_primary and a.issue_key is not null`
	// searchItemsBlockAsksQuery answers each ask on a block of a document of $1. The first
	// predicate is the one asks_anchor_artifact (0032) indexes, which every such ask meets.
	searchItemsBlockAsksQuery = `select k.id::text from public.asks k
	 where coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = any($1::uuid[])
	   and k.block_artifact_id = any($1::uuid[])`
	// searchItemsMoveCursorQuery moves the cursor to the last event the batch read ($1, its
	// created_at $2), stores the reach $3 where it is later than the one stored (greatest ignores
	// a null, so a reach computed now never lowers the stored one, and none computed leaves it),
	// and records the holder $4 that wrote it.
	searchItemsMoveCursorQuery = `update public.search_items_cursor
	   set event_id = $1, event_at = $2, reach = greatest(reach, $3::timestamptz), holder = $4, updated_at = now()
	 where id = 1
	returning reach`
)

// searchItemsEmptyQuery empties the search table and its statistics for a log that was reset,
// deleting rather than truncating so no read of them waits on an exclusive lock, deletes the
// cursor row so it is written again at no event (searchItemsCreateCursorQuery follows it), and
// sets the fill's record back to a pass no batch has moved, so every item stored is written again
// (FillSearchItems). It is one string of statements, which takes no parameter, so the simple
// protocol sends them in one round trip.
const searchItemsEmptyQuery = `delete from public.search_items;
delete from public.search_items_counted;
delete from public.search_items_terms;
delete from public.search_items_term_totals;
delete from public.search_items_cursor;
update public.search_items_fill set kind = '', id = '', done = false, completed_at = null`

// searchItemsLogWasReset is whether the event log was reset under the cursor, from what
// searchItemsLogCheckQuery read for it (newest, cursorAt) and what the batch that moved the cursor
// there read (at): events.EventLogWasReset's rule, a log whose newest id is below the cursor, or
// whose row at the cursor is gone or carries another created_at.
func searchItemsLogWasReset(cursor int64, at *time.Time, newest int64, cursorAt *time.Time) bool {
	if newest < cursor {
		return true
	}
	if cursor == 0 {
		return false
	}
	return cursorAt == nil || at == nil || !cursorAt.Equal(*at)
}

// SearchItemsIndex is one worker of the search table: the store it writes, the holder its batches
// run under and the margin of the reach they store. A SearchItemsIndex is used by one goroutine
// at a time.
type SearchItemsIndex struct {
	// Store is the store the worker keeps. Its batches, the fill it runs again after a reset of
	// the event log (FillSearchItems) and its rebuilds of a project's statistics
	// (RebuildSearchItemsTerms) run on Store.Pool, the shared pool.
	Store *Store
	// Holder is the holder of SearchItemsIndexHold the batches run under: each checks that
	// duty_holds still names it, and records it in the cursor row. uuid.Nil runs with no hold.
	Holder uuid.UUID
	// ReachMargin is the margin each batch computes the reach with (ComputeTextVersionsReach);
	// zero is the store's 1 s.
	ReachMargin time.Duration
	// Logger is where the batches log; nil is slog.Default.
	Logger *slog.Logger
	// Stamps logs, once each batch has committed, SearchStampTakenLine for every item it took
	// from an event or a `keyword` mark (stampTaken): cmd/dispatch's DISPATCH_SEARCH_STAMPS=on.
	Stamps bool
}

// SearchItemsIndexBatch is what one batch did.
type SearchItemsIndexBatch struct {
	// Events is how many events it read, Marks how many `keyword` marks and Queued how many queue
	// rows it took, and Items how many distinct items those named.
	Events, Marks, Queued, Items int
	// Written is the rows of search_items it inserted, changed or deleted, and Counted how many
	// items' counted rows the statistics moved for.
	Written int64
	Counted int
	// Cursor is where the batch left the cursor.
	Cursor int64
	// Full is a batch that left events up to the horizon, marks or queue rows for the next one.
	Full bool
	// Reset is a batch that found the log reset under the cursor and emptied the table, and
	// OldHorizon one that found the horizon above the log's newest id, read from a log since
	// reset, and wrote nothing.
	Reset, OldHorizon bool
	// TermQueue is whether search_term_queue held a row when the batch committed.
	TermQueue bool
	// Took is how long the batch's transaction ran.
	Took time.Duration
}

// SearchItemsIndexPass is what one pass did: the horizon it read up to, its batches, and whether
// one of them found search_term_queue holding a row.
type SearchItemsIndexPass struct {
	Safe      int64
	TermQueue bool
}

// IndexToHorizon writes every event up to the event log's safe horizon into search_items once,
// with every `keyword` mark and queue row there is, from the worker's cursor, in batches, and
// returns: with no hold, so two that run at once take turns on the cursor row. It reads the
// horizon again while it stands below an id an observation of it saw, 1 s and then up to 8 s
// apart, so every event committed before the call is taken when it returns. A server runs the
// worker under its hold instead (api.RunSearchItemsIndex); this is for tests and tools, as
// textversions.FillToHorizon is for the keyword fill.
func (s *Store) IndexToHorizon(ctx context.Context, horizon SearchItemsHorizon) error {
	index := &SearchItemsIndex{Store: s, ReachMargin: s.TextVersionsReachMargin}
	wait := searchItemsIndexReread
	for {
		pass, err := index.Pass(ctx, horizon)
		if err != nil {
			return err
		}
		if !horizon.HeldBack(pass.Safe) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		wait = min(2*wait, searchItemsIndexRereadMax)
	}
}

// Pass builds the statistics of every project that has none (RebuildUnbuiltSearchItemsTerms),
// each in a transaction of its own and before any batch, so no batch of a holder that has just
// taken the hold counts a whole project; then it reads the event log's safe horizon once
// (SafeOrAwait) and writes batches up to it until one leaves nothing for the next. A batch that
// finds the log reset under the cursor empties the table and its statistics, and the pass runs
// the fill to its end (FillSearchItems) and builds every project's statistics again before it
// goes on; one that finds the horizon read from a log since reset writes nothing. Either way the
// horizon names ids of an old log, and the pass forgets it (Reset) and reads it again, so no id
// of the new log still open is passed.
func (x *SearchItemsIndex) Pass(ctx context.Context, horizon SearchItemsHorizon) (SearchItemsIndexPass, error) {
	var pass SearchItemsIndexPass
	if _, err := x.Store.RebuildUnbuiltSearchItemsTerms(ctx); err != nil {
		return pass, err
	}
	for {
		safe, err := horizon.SafeOrAwait(ctx)
		if err != nil {
			return pass, fmt.Errorf("search table worker: %w", err)
		}
		pass.Safe = safe
		again, err := x.batchesTo(ctx, safe, &pass)
		if err != nil {
			return pass, err
		}
		if !again {
			return pass, nil
		}
		horizon.Reset()
	}
}

// batchesTo writes batches up to safe until one leaves nothing for the next, and answers whether
// the horizon must be read again, the log having been reset.
func (x *SearchItemsIndex) batchesTo(ctx context.Context, safe int64, pass *SearchItemsIndexPass) (bool, error) {
	for {
		result, err := x.batch(ctx, safe)
		if err != nil {
			return false, err
		}
		pass.TermQueue = pass.TermQueue || result.TermQueue
		switch {
		case result.Reset:
			if _, err := x.Store.FillSearchItems(ctx); err != nil {
				return false, fmt.Errorf("search table worker: fill the table again after the event log's reset: %w", err)
			}
			if _, err := x.Store.RebuildUnbuiltSearchItemsTerms(ctx); err != nil {
				return false, err
			}
			return true, nil
		case result.OldHorizon:
			return true, nil
		case !result.Full:
			return false, nil
		}
	}
}

func (x *SearchItemsIndex) logger() *slog.Logger {
	if x.Logger == nil {
		return slog.Default()
	}
	return x.Logger
}

// holderArg is the holder the cursor row records: this worker's, or null with no hold.
func (x *SearchItemsIndex) holderArg() any {
	if x.Holder == uuid.Nil {
		return nil
	}
	return x.Holder
}

// batch writes one batch, up to safe, in one READ COMMITTED transaction:
//
//  1. it locks the cursor row (creating it at no event where none is) and, under a hold, checks
//     that duty_holds still names this holder, writing nothing otherwise (duty.ErrHoldLost);
//  2. it checks the log against the cursor (searchItemsLogCheckQuery) and, for a log that was
//     reset, empties search_items and its statistics, writes the cursor again at no event, sets
//     the fill's record back and commits (the pass then fills again);
//  3. it reads the events above the cursor up to safe, at most searchItemsIndexEvents of them
//     and searchItemsIndexBytes of their payloads (searchItemsEventsQuery);
//  4. it takes the shared lock (lockSearchItemsQuery), then the oldest `keyword` marks, at most
//     searchItemsIndexMarks, and the oldest SearchItemsQueueBatch rows of search_items_queue,
//     deleting both: under the lock, as the release before's drain takes the queue, since that
//     drain deletes queue rows under the lock too and would otherwise wait on rows this batch
//     deleted while this batch waited on its lock;
//  5. it maps the events, the marks and the queue rows to items (searchItemsEventRules), and
//     reads, writes or deletes each one's row and moves the statistics by it (indexSearchItems);
//  6. it moves the cursor to the last event read and stores the reach, where it is later than
//     the one stored (ComputeTextVersionsReach on this cursor), and commits.
//
// A mark and a queue row carry no cursor: each is deleted when taken, so one whose transaction
// commits after a batch that took higher ids is taken by the next batch. A batch that reads no
// event still stores the reach, so a worker caught up keeps it current.
func (x *SearchItemsIndex) batch(ctx context.Context, safe int64) (SearchItemsIndexBatch, error) {
	started := time.Now()
	ctx = WithTransactionTracking(ctx)
	tx, err := x.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: begin a batch: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, searchItemsBatchBoundsQuery); err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: bound the batch: %w", err)
	}
	cursor, cursorAt, err := x.lockCursor(ctx, tx)
	if err != nil {
		return SearchItemsIndexBatch{}, err
	}
	if x.Holder != uuid.Nil {
		var holds bool
		if err := tx.QueryRow(ctx, searchItemsHoldCheckQuery, SearchItemsIndexHold, x.Holder).Scan(&holds); err != nil {
			return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: check the hold %q: %w", SearchItemsIndexHold, err)
		}
		if !holds {
			return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: write a batch under the hold %q: %w", SearchItemsIndexHold, duty.ErrHoldLost)
		}
	}
	var newest int64
	var atCursor *time.Time
	if err := tx.QueryRow(ctx, searchItemsLogCheckQuery, cursor).Scan(&newest, &atCursor); err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: check the event log against the cursor: %w", err)
	}
	if searchItemsLogWasReset(cursor, cursorAt, newest, atCursor) {
		if err := x.empty(ctx, tx); err != nil {
			return SearchItemsIndexBatch{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: commit the emptied table: %w", err)
		}
		x.logger().Warn(searchItemsIndexResetLine, "cursor", cursor, "newest", newest)
		return SearchItemsIndexBatch{Reset: true, Took: time.Since(started)}, nil
	}
	if safe > newest {
		return SearchItemsIndexBatch{OldHorizon: true, Took: time.Since(started)}, nil
	}
	read, candidates, err := readSearchItemsEvents(ctx, tx, cursor, safe)
	if err != nil {
		return SearchItemsIndexBatch{}, err
	}
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: take the search items lock: %w", err)
	}
	claimed := newSearchItemClaims()
	marks, taken, err := takeSearchItemMarks(ctx, tx, claimed, x.Stamps)
	if err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: take the keyword marks: %w", err)
	}
	queued, err := takeSearchItemKeys(ctx, tx, SearchItemsQueueBatch, claimed)
	if err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: take the search items queue: %w", err)
	}
	if err := x.claimEvents(ctx, tx, read, claimed); err != nil {
		return SearchItemsIndexBatch{}, err
	}
	result := SearchItemsIndexBatch{
		Events: len(read),
		Marks:  marks,
		Queued: queued,
		Items:  len(claimed.order),
		Cursor: cursor,
		Full: len(read) < candidates || candidates == searchItemsIndexEvents ||
			marks == searchItemsIndexMarks || queued == SearchItemsQueueBatch,
	}
	result.Written, result.Counted, err = indexSearchItems(ctx, tx, claimed.order, true)
	if err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: %w", err)
	}
	eventAt := cursorAt
	if len(read) > 0 {
		last := read[len(read)-1]
		result.Cursor, eventAt = last.id, &last.createdAt
	}
	reach, computed, err := ComputeTextVersionsReach(ctx, tx, result.Cursor, x.ReachMargin)
	if err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: %w", err)
	}
	var reachArg *time.Time
	if computed {
		reachArg = &reach
	}
	var stored *time.Time
	if err := tx.QueryRow(ctx, searchItemsMoveCursorQuery, result.Cursor, eventAt, reachArg, x.holderArg()).Scan(&stored); err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: move the cursor to event %d: %w", result.Cursor, err)
	}
	if err := tx.QueryRow(ctx, searchItemsTermQueueQuery).Scan(&result.TermQueue); err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: read whether the related terms queue holds a row: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return SearchItemsIndexBatch{}, fmt.Errorf("search table worker: commit the batch: %w", err)
	}
	if x.Stamps {
		x.stampTaken(read, taken, time.Now())
	}
	result.Took = time.Since(started)
	if result.Items > 0 || result.Events > 0 {
		x.logger().Debug(searchItemsIndexBatchLine, "events", result.Events, "marks", result.Marks, "queued", result.Queued,
			"items", result.Items, "written", result.Written, "counted", result.Counted, "cursor", result.Cursor,
			"reach", stored, "took", result.Took)
	}
	return result, nil
}

// stampTaken logs SearchStampTakenLine for each item a batch took, at committed, the moment its
// Commit returned: each item each event of read names directly (searchItemsEventRule.eachItem),
// under the event's id, which is what the process that committed the event logged
// (EachSearchItemOfEvent), and each `keyword` mark's item, under the mark's id.
func (x *SearchItemsIndex) stampTaken(read []searchItemsEvent, marks []searchItemMark, committed time.Time) {
	logger := x.logger()
	for _, e := range read {
		rule, ok := searchItemsEventRules[e.typ]
		if !ok {
			continue
		}
		rule.eachItem(e, func(kind, id string) {
			LogSearchStamp(logger, SearchStampTakenLine, kind, id, SearchStampEvent, e.id, committed)
		})
	}
	for _, mark := range marks {
		LogSearchStamp(logger, SearchStampTakenLine, mark.kind, mark.id, SearchStampMark, mark.mark, committed)
	}
}

// lockCursor locks the cursor row for tx, creating it at no event where none is, and answers the
// cursor and the created_at of the event at it. A row a reset emptied and wrote again while this
// lock waited is gone from the lock's snapshot, so it is read again.
func (x *SearchItemsIndex) lockCursor(ctx context.Context, tx pgx.Tx) (int64, *time.Time, error) {
	for attempt := 0; ; attempt++ {
		var cursor int64
		var cursorAt, reach *time.Time
		err := tx.QueryRow(ctx, searchItemsLockCursorQuery).Scan(&cursor, &cursorAt, &reach)
		switch {
		case err == nil:
			return cursor, cursorAt, nil
		case !errors.Is(err, pgx.ErrNoRows) || attempt > 0:
			return 0, nil, fmt.Errorf("search table worker: lock the cursor: %w", err)
		}
		if _, err := tx.Exec(ctx, searchItemsCreateCursorQuery, x.holderArg()); err != nil {
			return 0, nil, fmt.Errorf("search table worker: create the cursor: %w", err)
		}
	}
}

// empty empties search_items and its statistics in tx for a log that was reset, under the shared
// lock every writer of them takes, writes the cursor row again at no event with no reach, and
// sets the fill's record back to a pass not begun (searchItemsEmptyQuery).
func (x *SearchItemsIndex) empty(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return fmt.Errorf("search table worker: take the search items lock: %w", err)
	}
	if _, err := tx.Exec(ctx, searchItemsEmptyQuery); err != nil {
		return fmt.Errorf("search table worker: empty the table of a reset log: %w", err)
	}
	if _, err := tx.Exec(ctx, searchItemsCreateCursorQuery, x.holderArg()); err != nil {
		return fmt.Errorf("search table worker: start the cursor of a reset log: %w", err)
	}
	return nil
}

// readSearchItemsEvents reads the batch's events above cursor up to safe (searchItemsEventsQuery)
// and how many events the read took before its bound on bytes, so a batch cut short by its bytes
// is known to leave events for the next one.
func readSearchItemsEvents(ctx context.Context, tx pgx.Tx, cursor, safe int64) ([]searchItemsEvent, int, error) {
	rows, err := tx.Query(ctx, searchItemsEventsQuery, cursor, safe, searchItemsIndexEvents, searchItemsIndexBytes, searchItemsEventTypes)
	if err != nil {
		return nil, 0, fmt.Errorf("search table worker: read the events after event %d: %w", cursor, err)
	}
	defer rows.Close()
	var read []searchItemsEvent
	var candidates int64
	for rows.Next() {
		var e searchItemsEvent
		if err := rows.Scan(&e.id, &e.typ, &e.createdAt, &e.issueKey, &e.key, &e.primaryArtifactID, &e.artifactID,
			&e.artifactObjectID, &e.itemID, &e.payloadIssueKey, &candidates); err != nil {
			return nil, 0, fmt.Errorf("search table worker: read the events after event %d: %w", cursor, err)
		}
		read = append(read, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("search table worker: read the events after event %d: %w", cursor, err)
	}
	return read, int(candidates), nil
}

// searchItemClaims is the distinct items a batch claims, in the order it first met them.
type searchItemClaims struct {
	seen  map[searchItemKey]bool
	order []searchItemKey
}

func newSearchItemClaims() *searchItemClaims {
	return &searchItemClaims{seen: map[searchItemKey]bool{}}
}

// add claims the item of kind and id, once.
func (c *searchItemClaims) add(kind, id string) {
	key := searchItemKey{kind, id}
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	c.order = append(c.order, key)
}

// addReadable claims the item a taken row names by kind and id, where both are set and the kind's
// source can read the id (searchItemIDReadable), and reports whether it did: no source could read
// any other.
func (c *searchItemClaims) addReadable(kind, id *string) bool {
	if kind == nil || id == nil || !searchItemIDReadable(*kind, *id) {
		return false
	}
	c.add(*kind, *id)
	return true
}

// takeSearchItemKeys takes at most limit rows of search_items_queue (drainSearchItemsQueueQuery, a
// delete answering the kind and the id of the item each names), claims each item, and answers how
// many rows it took. A row whose id its kind cannot be read by is taken and claims nothing
// (addReadable).
func takeSearchItemKeys(ctx context.Context, tx pgx.Tx, limit int, claimed *searchItemClaims) (int, error) {
	rows, err := tx.Query(ctx, drainSearchItemsQueueQuery, limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	taken := 0
	for rows.Next() {
		var kind, id *string
		if err := rows.Scan(&kind, &id); err != nil {
			return 0, err
		}
		taken++
		claimed.addReadable(kind, id)
	}
	return taken, rows.Err()
}

// searchItemMark is a `keyword` mark a batch took: the mark's id and the item it names.
type searchItemMark struct {
	mark int64
	searchItemKey
}

// takeSearchItemMarks takes the oldest `keyword` marks, at most searchItemsIndexMarks
// (searchItemsTakeMarksQuery), and claims each one's item as takeSearchItemKeys claims a queue
// row's. It answers how many it took and, where stamped, each mark that claimed an item, for the
// batch's stamp lines (SearchItemsIndex.Stamps).
func takeSearchItemMarks(ctx context.Context, tx pgx.Tx, claimed *searchItemClaims, stamped bool) (int, []searchItemMark, error) {
	rows, err := tx.Query(ctx, searchItemsTakeMarksQuery, searchItemsIndexMarks)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	taken := 0
	var marks []searchItemMark
	for rows.Next() {
		var mark int64
		var kind, id *string
		if err := rows.Scan(&mark, &kind, &id); err != nil {
			return 0, nil, err
		}
		taken++
		if claimed.addReadable(kind, id) && stamped {
			marks = append(marks, searchItemMark{mark: mark, searchItemKey: searchItemKey{*kind, *id}})
		}
	}
	return taken, marks, rows.Err()
}

// searchItemIDReadable is whether id can name an item of kind to its source: an issue's key is
// any text but the empty one, and every other kind's id a uuid in its canonical form, which the
// source casts to uuid (byIDsQuery), so any other id would fail the batch's statement on every
// retry.
func searchItemIDReadable(kind, id string) bool {
	switch kind {
	case "issue":
		return id != ""
	case "document", "comment", "ask", "message":
		return len(id) == 36 && uuid.Validate(id) == nil
	}
	return false
}

// claimEvents claims the items the events name (searchItemsEventRules), and then, from the live
// rows, the issue each document named is the primary document of and each ask on a block of a
// document an artifact.version named. An event of a type the map reads whose payload names no
// item its source can read is logged and passed over: no write of the batch could find its item.
func (x *SearchItemsIndex) claimEvents(ctx context.Context, tx pgx.Tx, read []searchItemsEvent, claimed *searchItemClaims) error {
	var documents, versioned []string
	add := claimed.add
	for _, e := range read {
		rule, ok := searchItemsEventRules[e.typ]
		if !ok {
			continue
		}
		if !rule.eachItem(e, add) {
			x.logger().Error(searchItemsIndexEventLine, "event", e.id, "type", e.typ)
			continue
		}
		// A document's rule reads no message's issue, so eachItem's true says its id is set.
		if rule.issueOfDocument {
			documents = append(documents, *rule.id(e))
		}
		if rule.blockAsks {
			versioned = append(versioned, *rule.id(e))
		}
	}
	if len(documents) > 0 {
		rows, err := tx.Query(ctx, searchItemsPrimaryIssuesQuery, documents)
		if err := claimQueried(rows, err, "issue", claimed); err != nil {
			return fmt.Errorf("search table worker: read the issues of the documents the events name: %w", err)
		}
	}
	if len(versioned) > 0 {
		rows, err := tx.Query(ctx, searchItemsBlockAsksQuery, versioned)
		if err := claimQueried(rows, err, "ask", claimed); err != nil {
			return fmt.Errorf("search table worker: read the asks of the documents the events name: %w", err)
		}
	}
	return nil
}

// claimQueried claims an item of kind for each id rows answers, one a row, where queried, the
// error of the read that answered rows, is nil; it answers that error, else the rows'.
func claimQueried(rows pgx.Rows, queried error, kind string, claimed *searchItemClaims) error {
	if queried != nil {
		return queried
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		claimed.add(kind, id)
	}
	return nil
}

// indexSearchItems writes the row of each item of keys in tx, which holds the shared lock
// (lockSearchItemsQuery): it reads each item's current row from its kind's source, writes the
// items a source read and deletes the rows of the ones none did, and moves the statistics by each
// (countSearchItems), building those of a project that has none where build says so. It answers
// the rows it inserted, changed or deleted, and how many items' counted rows changed.
func indexSearchItems(ctx context.Context, tx pgx.Tx, keys []searchItemKey, build bool) (int64, int, error) {
	if len(keys) == 0 {
		return 0, 0, nil
	}
	byKind := map[string][]string{}
	for _, key := range keys {
		byKind[key.kind] = append(byKind[key.kind], key.id)
	}
	var items []searchItem
	for _, source := range searchItemSources {
		ids := byKind[source.kind]
		if len(ids) == 0 {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, source.byIDsQuery, ids)
		if err != nil {
			return 0, 0, err
		}
		items = append(items, read...)
	}
	found := make(map[searchItemKey]bool, len(items))
	for _, item := range items {
		found[searchItemKey{item.kind, item.id}] = true
	}
	var goneKinds, goneIDs []string
	for _, key := range keys {
		if !found[key] {
			goneKinds = append(goneKinds, key.kind)
			goneIDs = append(goneIDs, key.id)
		}
	}
	written, err := upsertSearchItems(ctx, tx, items, searchItemsLatest)
	if err != nil {
		return 0, 0, err
	}
	if len(goneIDs) > 0 {
		tag, err := tx.Exec(ctx, deleteSearchItemsQuery, goneKinds, goneIDs)
		if err != nil {
			return 0, 0, fmt.Errorf("delete %d search items that are gone: %w", len(goneIDs), err)
		}
		written += tag.RowsAffected()
	}
	counted, err := countSearchItems(ctx, tx, keys, items, build)
	if err != nil {
		return 0, 0, err
	}
	return written, counted, nil
}

// countSearchItemsQuery moves the term statistics by a batch of items, in one statement, inside a
// transaction that holds the shared lock, so no other writer of search_items_counted runs between
// its read of the counted rows and its writes.
//
// $1 and $2 are every item the batch claimed (kind, id); $3 to $8 are the items a source read
// (kind, id, project_key, the vector as text, node_kind, node_id). What the statistics count of an
// item now is its project and the distinct lexemes of its vector (tsvector_to_array), where it has
// a project and its node is not reserved for its author (graph_nodes.visibility = 'author', read
// through graph_nodes_author_only); an item no source read, or one of no project or reserved for
// its author, counts nothing. What they counted is the item's row of search_items_counted, never
// search_items, whose rows the release before's drain writes without the statistics. For each
// item whose two differ it subtracts what was counted from that project and adds what counts now
// to this one: each lexeme's ndoc moves by one, a lexeme row whose ndoc reaches 0 is deleted, and
// the project's totals move by the item and its lexemes. It writes the item's counted row, or
// deletes it where nothing counts.
//
// A project with no row of search_items_term_totals has statistics no build has made: its terms
// and totals are left alone, and its counted rows written, for its build to replace
// (buildSearchItemsTerms). So a project's totals row says its statistics count every
// item, and a reader reads none where it is absent.
//
// It answers how many items' counted rows changed, and each project of a changed item, before or
// now, that has no totals row.
const countSearchItemsQuery = `
with claimed as (
  select k.kind, k.id from unnest($1::text[], $2::text[]) as k (kind, id)
),
now_counted as (
  select u.kind, u.id, u.project_key, tsvector_to_array(u.search::tsvector) as lexemes
    from unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[])
         as u (kind, id, project_key, search, node_kind, node_id)
   where u.project_key is not null
     and not exists (select from public.graph_nodes g
                      where g.kind = u.node_kind and g.id = u.node_id and g.visibility = 'author')
),
before as (
  select c.kind, c.id, c.project_key, c.lexemes
    from public.search_items_counted c
    join claimed k on k.kind = c.kind and k.id = c.id
),
changed as (
  select coalesce(n.kind, b.kind) as kind, coalesce(n.id, b.id) as id,
         b.project_key as old_project, b.lexemes as old_lexemes,
         n.project_key as new_project, n.lexemes as new_lexemes
    from now_counted n
    full join before b on b.kind = n.kind and b.id = n.id
   where (n.project_key, n.lexemes) is distinct from (b.project_key, b.lexemes)
),
built as (
  select t.project_key from public.search_items_term_totals t
   where t.project_key in (select old_project from changed union select new_project from changed)
),
moves as (
  select c.old_project as project_key, c.old_lexemes as lexemes, -1 as n from changed c where c.old_project is not null
  union all
  select c.new_project, c.new_lexemes, 1 from changed c where c.new_project is not null
),
term_moves as (
  select m.project_key, l.lexeme, sum(m.n)::bigint as n
    from moves m
    cross join lateral unnest(m.lexemes) as l (lexeme)
   where m.project_key in (select project_key from built)
   group by m.project_key, l.lexeme
  having sum(m.n) <> 0
),
terms as (
  select tm.project_key, tm.lexeme, coalesce(t.ndoc, 0) + tm.n as ndoc
    from term_moves tm
    left join public.search_items_terms t on t.project_key = tm.project_key and t.lexeme = tm.lexeme
),
terms_dropped as (
  delete from public.search_items_terms t
   using terms x
   where x.ndoc <= 0 and t.project_key = x.project_key and t.lexeme = x.lexeme
),
terms_written as (
  insert into public.search_items_terms (project_key, lexeme, ndoc)
  select project_key, lexeme, ndoc from terms where ndoc > 0
  on conflict (project_key, lexeme) do update set ndoc = excluded.ndoc
),
total_moves as (
  select m.project_key, sum(m.n)::bigint as items, sum(m.n * cardinality(m.lexemes))::bigint as lexemes
    from moves m
   where m.project_key in (select project_key from built)
   group by m.project_key
),
totals_written as (
  update public.search_items_term_totals t
     set items = t.items + x.items, lexemes = t.lexemes + x.lexemes
    from total_moves x
   where t.project_key = x.project_key and (x.items <> 0 or x.lexemes <> 0)
),
counted_dropped as (
  delete from public.search_items_counted c
   using changed x
   where x.new_project is null and c.kind = x.kind and c.id = x.id
),
counted_written as (
  insert into public.search_items_counted (kind, id, project_key, lexemes)
  select kind, id, new_project, new_lexemes from changed where new_project is not null
  on conflict (kind, id) do update set project_key = excluded.project_key, lexemes = excluded.lexemes
)
select (select count(*) from changed),
       array(select distinct p.project_key
               from (select old_project as project_key from changed union select new_project from changed) p
              where p.project_key is not null and p.project_key not in (select project_key from built))`

// countSearchItems moves the term statistics by keys, the items a batch claimed, of which items
// are those a source read (countSearchItemsQuery), and answers how many items' counted rows
// changed. Where build is set, it then builds in tx, from search_items as tx holds it, the
// statistics of each project of those items that has none (buildSearchItemsTerms), so
// the worker's batch that writes a new project's first items writes its statistics with them; a
// fill's batch leaves such a project to the worker's build of the projects that have none
// (RebuildUnbuiltSearchItemsTerms), which costs no fill batch the count of a whole project.
func countSearchItems(ctx context.Context, tx pgx.Tx, keys []searchItemKey, items []searchItem, build bool) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	claimedKinds, claimedIDs := make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		claimedKinds[i], claimedIDs[i] = key.kind, key.id
	}
	kinds, ids, searches := make([]string, len(items)), make([]string, len(items)), make([]string, len(items))
	projects := make([]*string, len(items))
	nodeKinds, nodeIDs := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		kinds[i], ids[i], projects[i], searches[i] = item.kind, item.id, item.projectKey, item.search
		nodeKinds[i], nodeIDs[i] = item.nodeKind, item.nodeID
	}
	var changed int
	var unbuilt []string
	if err := tx.QueryRow(ctx, countSearchItemsQuery, claimedKinds, claimedIDs, kinds, ids, projects, searches, nodeKinds, nodeIDs).
		Scan(&changed, &unbuilt); err != nil {
		return 0, fmt.Errorf("move the search items' term statistics by %d items: %w", len(keys), err)
	}
	if !build {
		return changed, nil
	}
	for _, project := range unbuilt {
		if err := buildSearchItemsTerms(ctx, tx, project); err != nil {
			return 0, fmt.Errorf("build project %s's search term statistics: %w", project, err)
		}
	}
	return changed, nil
}

// The statements of a project's build (buildSearchItemsTerms), each taking the project's key as $1.
const (
	searchItemsBuildDeleteTermsQuery   = `delete from public.search_items_terms where project_key = $1`
	searchItemsBuildDeleteCountedQuery = `delete from public.search_items_counted where project_key = $1`
	// No route moves an item to another project (api/project_scope.go), so no item of the project
	// is counted under another; an item a hand write moved is taken here, its counted row with
	// it, and RefillSearchItems, which rebuilds every project, repairs the project it left.
	searchItemsBuildCountQuery = `insert into public.search_items_counted (kind, id, project_key, lexemes)
	 select s.kind, s.id, s.project_key, tsvector_to_array(s.search)
	   from public.search_items s
	  where s.project_key = $1
	    and not exists (select from public.graph_nodes g
	                     where g.kind = s.node_kind and g.id = s.node_id and g.visibility = 'author')
	 on conflict (kind, id) do update set project_key = excluded.project_key, lexemes = excluded.lexemes`
	searchItemsBuildTermsQuery = `insert into public.search_items_terms (project_key, lexeme, ndoc)
	 select $1, l.lexeme, count(*)
	   from public.search_items_counted c
	   cross join lateral unnest(c.lexemes) as l (lexeme)
	  where c.project_key = $1
	  group by l.lexeme`
	searchItemsBuildTotalsQuery = `insert into public.search_items_term_totals (project_key, items, lexemes)
	 select $1, count(*), coalesce(sum(cardinality(c.lexemes)), 0)
	   from public.search_items_counted c
	  where c.project_key = $1
	 on conflict (project_key) do update set items = excluded.items, lexemes = excluded.lexemes`
)

// buildSearchItemsTerms makes project's term statistics again in tx, which holds the shared lock
// (lockSearchItemsQuery), one statement after another: it deletes the project's lexemes and
// counted rows, counts each row of search_items of the project whose node is not reserved for its
// author, and writes the project's lexemes and its totals row from those counted rows. It is the
// build of RebuildSearchItemsTerms and of a worker batch that finds a project with none
// (countSearchItems).
func buildSearchItemsTerms(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, searchItemsBuildDeleteTermsQuery, project); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, searchItemsBuildDeleteCountedQuery, project); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, searchItemsBuildCountQuery, project); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, searchItemsBuildTermsQuery, project); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, searchItemsBuildTotalsQuery, project); err != nil {
		return err
	}
	return nil
}

// RebuildSearchItemsTerms makes one project's term statistics again from search_items and
// graph_nodes, in one transaction that holds the shared lock (lockSearchItemsQuery), so no batch
// writes search_items_counted beside it: it deletes the project's counted rows and lexemes, counts
// each row of search_items of the project whose node is not reserved for its author with the
// distinct lexemes of its vector, writes the project's lexemes with how many counted items hold
// each, and its totals row with the items counted and the sum of their lexemes. It is what
// repairs a project's statistics, and what builds them where the project has no totals row
// (RebuildUnbuiltSearchItemsTerms): a statistics a delta never built counts only the items
// written since.
func (s *Store) RebuildSearchItemsTerms(ctx context.Context, project string) error {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the rebuild of project %s's search term statistics: %w", project, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return fmt.Errorf("take the search items lock: %w", err)
	}
	if err := buildSearchItemsTerms(ctx, tx, project); err != nil {
		return fmt.Errorf("rebuild project %s's search term statistics: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the rebuild of project %s's search term statistics: %w", project, err)
	}
	return nil
}

// unbuiltSearchItemsProjectsQuery is every project with no totals row of the search table's
// statistics, in key order: a project made since its last build, and, after the migration that
// made the tables (20261202123349) or a reset of the event log, every project.
const unbuiltSearchItemsProjectsQuery = `select p.key from public.projects p
 where not exists (select from public.search_items_term_totals t where t.project_key = p.key)
 order by p.key`

// RebuildUnbuiltSearchItemsTerms builds the statistics of every project that has none
// (unbuiltSearchItemsProjectsQuery), each in a transaction of its own (RebuildSearchItemsTerms),
// and answers how many it built. The worker runs it at the start of each pass, before its
// batches, and again after the fill a reset of the event log runs.
func (s *Store) RebuildUnbuiltSearchItemsTerms(ctx context.Context) (int, error) {
	rows, err := s.Pool.Query(ctx, unbuiltSearchItemsProjectsQuery)
	if err != nil {
		return 0, fmt.Errorf("list the projects whose search term statistics are unbuilt: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("list the projects whose search term statistics are unbuilt: %w", err)
	}
	for _, project := range projects {
		if err := s.RebuildSearchItemsTerms(ctx, project); err != nil {
			return 0, err
		}
	}
	return len(projects), nil
}

// searchItemsRefillKeysQuery reads the $3 keys of search_items after ($1, $2) in key order: the
// walk of RefillSearchItems over the rows the table holds.
const searchItemsRefillKeysQuery = `select kind, id from public.search_items where (kind, id) > ($1, $2) order by kind, id limit $3`

// searchItemsRefillProjectsQuery is every project RefillSearchItems rebuilds: each project, and
// each project the statistics hold a row of.
const searchItemsRefillProjectsQuery = `select key from public.projects
 union select project_key from public.search_items_term_totals
 union select project_key from public.search_items_counted
 order by 1`

// searchItemsCursorToQuery moves the worker's cursor to the event $1, with its created_at, where
// that event is in the log and the cursor stands below it, and leaves the reach as stored.
const searchItemsCursorToQuery = `update public.search_items_cursor c
   set event_id = e.id, event_at = e.created_at, updated_at = now()
  from public.events e
 where c.id = 1 and e.id = $1 and c.event_id < e.id`

// RefillSearchItems is the fill from nothing: it rewrites every item's row of search_items from
// the live tables, deletes the row of every item no source reads, rebuilds every project's term
// statistics (RebuildSearchItemsTerms), and leaves the worker's cursor at the event log's safe
// horizon as it read it before the rewrite, so the worker does not take again the events whose
// writes the rewrite read. It is for what no event or mark tells the worker of: a hand write, a
// restore, a tool's write, and a test that writes rows by SQL.
//
// Each step is a series of short transactions under the shared lock, as the fill's batches are,
// so the worker and the release before's drain run beside it, and a write that commits while it
// runs reaches the table through its own event, mark or queue row. The horizon is read first:
// every event at or below it had committed before the first read of the rewrite.
func (s *Store) RefillSearchItems(ctx context.Context, horizon SearchItemsHorizon) error {
	safe, err := horizon.SafeOrAwait(ctx)
	if err != nil {
		return fmt.Errorf("refill the search table: %w", err)
	}
	for _, source := range searchItemSources {
		after := ""
		for {
			read, err := s.refillSearchItemsBatch(ctx, func(tx pgx.Tx) ([]searchItemKey, []searchItem, error) {
				var items []searchItem
				var err error
				if after == "" {
					items, err = readSearchItems(ctx, tx, source, source.firstQuery, SearchItemsFillBatch)
				} else {
					items, err = readSearchItems(ctx, tx, source, source.afterQuery, after, SearchItemsFillBatch)
				}
				keys := make([]searchItemKey, len(items))
				for i, item := range items {
					keys[i] = searchItemKey{item.kind, item.id}
				}
				return keys, items, err
			})
			if err != nil {
				return fmt.Errorf("refill the search table's %s items: %w", source.kind, err)
			}
			if len(read) == 0 {
				break
			}
			after = read[len(read)-1].id
			if len(read) < SearchItemsFillBatch {
				break
			}
		}
	}
	for after := (searchItemKey{}); ; {
		read, err := s.refillSearchItemsBatch(ctx, func(tx pgx.Tx) ([]searchItemKey, []searchItem, error) {
			rows, err := tx.Query(ctx, searchItemsRefillKeysQuery, after.kind, after.id, SearchItemsQueueBatch)
			if err != nil {
				return nil, nil, err
			}
			var keys []searchItemKey
			if _, err := pgx.ForEachRow(rows, []any{&after.kind, &after.id}, func() error {
				keys = append(keys, after)
				return nil
			}); err != nil {
				return nil, nil, err
			}
			return keys, nil, nil
		})
		if err != nil {
			return fmt.Errorf("refill the search table: delete the rows no item has: %w", err)
		}
		if len(read) < SearchItemsQueueBatch {
			break
		}
	}
	rows, err := s.Pool.Query(ctx, searchItemsRefillProjectsQuery)
	if err != nil {
		return fmt.Errorf("refill the search table: list the projects: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("refill the search table: list the projects: %w", err)
	}
	for _, project := range projects {
		if err := s.RebuildSearchItemsTerms(ctx, project); err != nil {
			return err
		}
	}
	if _, err := s.Pool.Exec(ctx, searchItemsCursorToQuery, safe); err != nil {
		return fmt.Errorf("refill the search table: move the worker's cursor to event %d: %w", safe, err)
	}
	return nil
}

// refillSearchItemsBatch runs one batch of RefillSearchItems in a transaction of its own under the
// shared lock: read answers the keys of the batch and, where it read them already, their rows,
// and the batch writes each through the one path every writer takes (indexSearchItems, which
// reads the rows read did not). It answers the keys.
func (s *Store) refillSearchItemsBatch(ctx context.Context, read func(tx pgx.Tx) ([]searchItemKey, []searchItem, error)) ([]searchItemKey, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, lockSearchItemsQuery); err != nil {
		return nil, fmt.Errorf("take the search items lock: %w", err)
	}
	keys, items, err := read(tx)
	if err != nil {
		return nil, err
	}
	if items == nil {
		if _, _, err := indexSearchItems(ctx, tx, keys, false); err != nil {
			return nil, err
		}
	} else {
		if _, err := upsertSearchItems(ctx, tx, items, searchItemsLatest); err != nil {
			return nil, err
		}
		if _, err := countSearchItems(ctx, tx, keys, items, false); err != nil {
			return nil, err
		}
	}
	return keys, tx.Commit(ctx)
}

// MoveSearchItemsCursorToHorizon moves the worker's cursor to the event log's safe horizon, where
// the cursor stands below it (searchItemsCursorToQuery). It is for a database no write reaches
// while it runs, such as cmd/dispatch-seed's once its writes and its search table's settling are
// done: every event's write is then in the table, and the worker need not take them again.
func (s *Store) MoveSearchItemsCursorToHorizon(ctx context.Context, horizon SearchItemsHorizon) error {
	safe, err := horizon.SafeOrAwait(ctx)
	if err != nil {
		return fmt.Errorf("move the search table's cursor: %w", err)
	}
	if _, err := s.Pool.Exec(ctx, searchItemsCursorToQuery, safe); err != nil {
		return fmt.Errorf("move the search table's cursor to event %d: %w", safe, err)
	}
	return nil
}

// searchItemsCursorQuery reads the worker's cursor and reach.
const searchItemsCursorQuery = `select event_id, reach from public.search_items_cursor where id = 1`

// SearchItemsCursor answers the worker's cursor, every event at or below which it has taken, and
// its stored reach (nil before the first batch that computed one).
func (s *Store) SearchItemsCursor(ctx context.Context) (int64, *time.Time, error) {
	var cursor int64
	var reach *time.Time
	if err := s.Pool.QueryRow(ctx, searchItemsCursorQuery).Scan(&cursor, &reach); err != nil {
		return 0, nil, fmt.Errorf("read the search table's cursor: %w", err)
	}
	return cursor, reach, nil
}

// searchItemsOwedQuery answers whether the worker has something to take but events: a `keyword`
// mark or a row of search_items_queue.
const searchItemsOwedQuery = `select exists (select from public.search_upkeep_marks where source = 'keyword')
    or exists (select from public.search_items_queue)`

// SearchItemsOwed answers whether a `keyword` mark or a queue row waits for the worker: the read
// its tick makes before it runs a pass for them, so a tick with nothing to take opens no batch.
func (s *Store) SearchItemsOwed(ctx context.Context) (bool, error) {
	var owed bool
	if err := s.Pool.QueryRow(ctx, searchItemsOwedQuery).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether the search table's worker is owed a mark or a queue row: %w", err)
	}
	return owed, nil
}
