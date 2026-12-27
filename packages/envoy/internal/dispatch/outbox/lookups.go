package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lookup answers the reads an event's destinations depend on: an ask's followers in the order they
// joined, a comment's thread root's author, a message's author, the sessions a document credits,
// the sessions a person's reply under a comment reaches and where the read found each
// (loadCommentRecipients, threadRecipient), the sessions an issue's primary document credits
// (loadPrimaryDocumentAuthors), what a new comment's mentions did (mentionDeliveries), and which
// of a comment's mentions failed (mentionFallbackKeys). A comment or message that does not exist
// answers no author, found false.
type lookup interface {
	followers(askID string) ([]string, error)
	askAuthor(askID string) string
	carriedApprovalAnswer(eventID int64) bool
	answeredCommentAuthor(commentID string) (string, error)
	rootComment(commentID string) (threadRoot, error)
	messageAuthor(messageID string) (model.Actor, bool, error)
	rootMessageAuthor(messageID string) (string, error)
	documentAuthors(artifactID string) ([]string, error)
	commentRecipients(commentID string) ([]threadRecipient, error)
	primaryDocumentAuthors(issueKey string) ([]string, error)
	issueArchitect(issueKey, childProject string) (architectRoute, error)
	mentionDeliveries(commentID string) (mentionDeliveries, error)
	// mentionFallbackKeys answers the failed mentions of one comment alone
	// (mentionDeliveries.fallbackKeys, keyed by session), which is all a comment's edit asks of
	// its mentions: whether the session a document credits was named by the comment and never
	// reached by that mention (addAuthorRoutes). It adds no reading of that comment anywhere
	// else: a comment only an edit asked for is left out of the batch's readings
	// (lookups.editOnly, lookups.readings).
	mentionFallbackKeys(commentID string) (map[string]string, error)
	// threadLeaves answers the sessions whose leave of the thread commentID is in stands
	// (loadThreadLeaves), which every route a reply reaches a session by asks (threadLeave).
	threadLeaves(commentID string) ([]string, error)
	// intentsOfEvent answers the delivery_intents rows whose event_id is eventID, loaded once
	// per batch (loadEventIntents).
	intentsOfEvent(eventID int64) []eventIntent
}

// wanted is the lookup a batch's first pass over its events runs: it answers nothing and records
// every id asked for, so that the batch reads each kind once (loadLookups). An event's destinations
// ask for the same ids whatever the answers are, so a second pass over resolved lookups asks for
// exactly these. editMentions holds the comments only mentionFallbackKeys asked for, which the
// batch reads in the same statements as mentions and leaves out of its readings
// (lookups.editOnly).
type wanted struct {
	asks, comments, messages, documents, threads, issues, mentions, editMentions, leaves map[string]struct{}
	events                                                                               map[int64]struct{}
	approvalAnswers                                                                      []int64
	architects                                                                           map[string]struct{}
	childArchitects                                                                      map[childArchitectScope]struct{}
	answeredComments, messageRoots, copyRoles                                            map[string]struct{}
	copyPolicy                                                                           bool
}

func newWanted() *wanted {
	return &wanted{
		asks: map[string]struct{}{}, comments: map[string]struct{}{},
		messages: map[string]struct{}{}, documents: map[string]struct{}{},
		threads: map[string]struct{}{}, issues: map[string]struct{}{}, mentions: map[string]struct{}{},
		editMentions: map[string]struct{}{}, leaves: map[string]struct{}{},
		events: map[int64]struct{}{},
	}
}

func (w *wanted) followers(askID string) ([]string, error) {
	w.asks[askID] = struct{}{}
	return nil, nil
}

func (w *wanted) askAuthor(string) string { return "" }

func (w *wanted) carriedApprovalAnswer(eventID int64) bool {
	w.approvalAnswers = append(w.approvalAnswers, eventID)
	return false
}

func (w *wanted) answeredCommentAuthor(commentID string) (string, error) {
	if w.answeredComments == nil {
		w.answeredComments = make(map[string]struct{})
	}
	w.answeredComments[commentID] = struct{}{}
	return "", nil
}

func (w *wanted) rootComment(commentID string) (threadRoot, error) {
	w.comments[commentID] = struct{}{}
	return threadRoot{}, nil
}

func (w *wanted) messageAuthor(messageID string) (model.Actor, bool, error) {
	w.messages[messageID] = struct{}{}
	return model.Actor{}, false, nil
}

func (w *wanted) rootMessageAuthor(messageID string) (string, error) {
	if w.messageRoots == nil {
		w.messageRoots = make(map[string]struct{})
	}
	w.messageRoots[messageID] = struct{}{}
	return "", nil
}

func (w *wanted) documentAuthors(artifactID string) ([]string, error) {
	w.documents[artifactID] = struct{}{}
	return nil, nil
}

func (w *wanted) commentRecipients(commentID string) ([]threadRecipient, error) {
	w.threads[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) primaryDocumentAuthors(issueKey string) ([]string, error) {
	w.issues[issueKey] = struct{}{}
	return nil, nil
}

func (w *wanted) issueArchitect(issueKey, childProject string) (architectRoute, error) {
	if w.architects == nil {
		w.architects = make(map[string]struct{})
	}
	w.architects[issueKey] = struct{}{}
	if childProject != "" {
		if w.childArchitects == nil {
			w.childArchitects = make(map[childArchitectScope]struct{})
		}
		w.childArchitects[childArchitectScope{issueKey, childProject}] = struct{}{}
	}
	return architectRoute{}, nil
}

func (w *wanted) mentionDeliveries(commentID string) (mentionDeliveries, error) {
	w.mentions[commentID] = struct{}{}
	return mentionDeliveries{}, nil
}

func (w *wanted) mentionFallbackKeys(commentID string) (map[string]string, error) {
	w.editMentions[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) threadLeaves(commentID string) ([]string, error) {
	w.leaves[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) intentsOfEvent(eventID int64) []eventIntent {
	w.events[eventID] = struct{}{}
	return nil
}

// unansweredRecipients is a recipient read - the sessions a reply under a comment reaches, the
// sessions an issue's primary document credits, the sessions a document credits - that an event's
// destinations needed and whose read of its id failed (loadRecipients). The event's list ends
// there (eventDestinations), so it names none of the sessions the read would have added, and
// planChains holds its owner's later events back from every session key the list neither names nor
// the event already reached or refused (batchEvent.incomplete).
type unansweredRecipients struct{ err error }

func (e *unansweredRecipients) Error() string { return e.err.Error() }

func (e *unansweredRecipients) Unwrap() error { return e.err }

type threadRoot struct {
	author   json.RawMessage
	document bool
}

// lookups is what a batch read for the ids its events asked for (loadLookups). Each map of a uuid
// kind is keyed by the id's canonical form (canonicalID), as every read keys its rows, and
// primaries by the issue's key. failed holds each id no read answers - an id that is no uuid,
// which the column it is read from refuses (validIDs; a thread's is not failed but has no entry),
// or an id whose recipient read failed (loadRecipients) - keyed by its kind and that same key,
// with the error the event's destinations then report.
type lookups struct {
	asks                                            map[string][]string
	roots                                           map[string]threadRoot
	messages                                        map[string]json.RawMessage
	documents                                       map[string][]string
	threads                                         map[string][]threadRecipient
	primaries                                       map[string][]string
	architects                                      map[string]architectRoute
	mentions                                        map[string]mentionDeliveries
	leaves                                          map[string][]string
	eventIntents                                    map[int64][]eventIntent
	carriedAnswers                                  map[int64]struct{}
	askAuthors, answeredAuthors, messageRootAuthors map[string]string
	controllerRecipients
	// editOnly names each comment only an edit asked for (wanted.editMentions): its reading is
	// read and kept whole like every other, and readings leaves it out.
	editOnly map[string]struct{}
	failed   map[string]error

	privateArchitectProjects map[string]bool
	unreadableChildFacts     map[childArchitectScope]bool
}

func (l *lookups) followers(askID string) ([]string, error) {
	id := canonicalID(askID)
	if err := l.failed["ask:"+id]; err != nil {
		return nil, err
	}
	return l.asks[id], nil
}

func (l *lookups) askAuthor(askID string) string {
	return l.askAuthors[canonicalID(askID)]
}

func (l *lookups) carriedApprovalAnswer(eventID int64) bool {
	_, carried := l.carriedAnswers[eventID]
	return carried
}

func (l *lookups) answeredCommentAuthor(commentID string) (string, error) {
	id := canonicalID(commentID)
	return l.answeredAuthors[id], l.failed["answer-comment:"+id]
}

func (l *lookups) rootComment(commentID string) (threadRoot, error) {
	id := canonicalID(commentID)
	if err := l.failed["comment:"+id]; err != nil {
		return threadRoot{}, err
	}
	return l.roots[id], nil
}

func (l *lookups) messageAuthor(messageID string) (model.Actor, bool, error) {
	id := canonicalID(messageID)
	if err := l.failed["message:"+id]; err != nil {
		return model.Actor{}, false, err
	}
	author, ok := l.messages[id]
	if !ok {
		return model.Actor{}, false, nil
	}
	return decodeAuthor(author, "message", messageID)
}

func (l *lookups) rootMessageAuthor(messageID string) (string, error) {
	id := canonicalID(messageID)
	return l.messageRootAuthors[id], l.failed["message:"+id]
}

func (l *lookups) documentAuthors(artifactID string) ([]string, error) {
	id := canonicalID(artifactID)
	if err := l.failed["document:"+id]; err != nil {
		return nil, err
	}
	return l.documents[id], nil
}

func (l *lookups) commentRecipients(commentID string) ([]threadRecipient, error) {
	id := canonicalID(commentID)
	if err := l.failed["thread:"+id]; err != nil {
		return nil, err
	}
	return l.threads[id], nil
}

func (l *lookups) primaryDocumentAuthors(issueKey string) ([]string, error) {
	if err := l.failed["issue:"+issueKey]; err != nil {
		return nil, err
	}
	return l.primaries[issueKey], nil
}

func (l *lookups) issueArchitect(issueKey, childProject string) (architectRoute, error) {
	route := l.architects[issueKey]
	route.scopePending = l.unreadableChildFacts[childArchitectScope{issueKey, childProject}]
	return route, l.failed["architect:"+issueKey]
}

func (l *lookups) mentionDeliveries(commentID string) (mentionDeliveries, error) {
	id := canonicalID(commentID)
	if err := l.failed["mention:"+id]; err != nil {
		return mentionDeliveries{}, err
	}
	return l.mentions[id], nil
}

func (l *lookups) mentionFallbackKeys(commentID string) (map[string]string, error) {
	id := canonicalID(commentID)
	if err := l.failed["mention:"+id]; err != nil {
		return nil, err
	}
	return l.mentions[id].fallbackKeys, nil
}

func (l *lookups) threadLeaves(commentID string) ([]string, error) {
	id := canonicalID(commentID)
	if err := l.failed["leave:"+id]; err != nil {
		return nil, err
	}
	return l.leaves[id], nil
}

func (l *lookups) intentsOfEvent(eventID int64) []eventIntent {
	return l.eventIntents[eventID]
}

// readings is what the batch read of each comment's mentions, in no order: what the holders of
// the roles their unpinned attempts target are resolved for (resolveUnpinnedRoleMentions). The
// reading of a comment only an edit asked for is left out (editOnly): the edit asks which of its
// comment's mentions failed and nothing else, so the batch's readings stay the readings of its
// new comments. This is the one place that rule is applied; every reader of a reading points
// here.
func (l *lookups) readings() []mentionDeliveries {
	readings := make([]mentionDeliveries, 0, len(l.mentions))
	for id, deliveries := range l.mentions {
		if _, editOnly := l.editOnly[id]; editOnly {
			continue
		}
		readings = append(readings, deliveries)
	}
	return readings
}

func decodeAuthor(raw []byte, kind, id string) (model.Actor, bool, error) {
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		return model.Actor{}, false, fmt.Errorf("decode %s author %q: %w", kind, id, err)
	}
	return author, true, nil
}

// A read of ask followers, thread root authors, message authors, mention deliveries or the
// delivery intents of the batch's events (loadEventIntents, dispatch://INFRA-7343) that fails
// fails the batch, which is then left unrecorded and read again. A recipient read - document
// credits, comment recipients, primary document authors or thread leaves - that Postgres refuses
// is run again
// over halves of its ids until each refused row is run alone (loadRecipients), and an id whose own
// run fails fails only the events that asked it: each such event's destinations end at the step
// that needed it, after its owner topic, route and claimant (eventDestinations), the event's
// owner's later events are held back from every session key its list neither names nor the event
// already reached or refused (planChains), and the batch's other events, those that asked the same
// statement for other ids among them, are untouched. So a row no recipient read can take - a
// credit list jsonb_array_elements refuses - backs off the events that read it and holds back
// their owners' later session copies, and nothing else. A recipient read that fails for the stop
// or for the connection fails every event that asked it, as each run alone would.
func loadLookups(ctx context.Context, db store.Queryer, want *wanted) (*lookups, error) {
	found := &lookups{
		asks: map[string][]string{}, roots: map[string]threadRoot{},
		messages: map[string]json.RawMessage{}, documents: map[string][]string{},
		threads: map[string][]threadRecipient{}, primaries: map[string][]string{},
		mentions: map[string]mentionDeliveries{}, leaves: map[string][]string{},
		eventIntents: map[int64][]eventIntent{},
		failed:       map[string]error{},
	}
	asks := validIDs(want.asks, "ask", "load followers of ask %q", found.failed)
	comments := validIDs(want.comments, "comment", "load comment root %q", found.failed)
	messages := validIDs(want.messages, "message", "load message author %q", found.failed)
	messageRoots := validIDs(want.messageRoots, "message", "load message root author %q", found.failed)
	documents := validIDs(want.documents, "document", "load document %q session authors", found.failed)
	mentions := validIDs(want.mentions, "mention", "load mention deliveries of comment %q", found.failed)
	editMentions := validIDs(want.editMentions, "mention", "load mention deliveries of comment %q", found.failed)
	threads := validIDs(want.threads, "thread", "", found.failed)
	leaves := validIDs(want.leaves, "leave", "", found.failed)
	issues := slices.Sorted(maps.Keys(want.issues))
	if err := loadFollowers(ctx, db, asks, found); err != nil {
		return nil, err
	}
	if err := loadCarriedApprovalAnswers(ctx, db, want.approvalAnswers, found); err != nil {
		return nil, err
	}
	if err := loadRootComments(ctx, db, comments, found); err != nil {
		return nil, err
	}
	if ids := validIDs(want.answeredComments, "answer-comment", "load answered comment %q", found.failed); len(ids) > 0 {
		found.answeredAuthors = make(map[string]string, len(ids))
		_ = loadRecipients(ctx, db, loadAnsweredCommentAuthors, ids, "answer-comment", found.answeredAuthors, found.failed)
	}
	if err := loadMessageAuthors(ctx, db, messages, messageRoots, found); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadDocumentSessionAuthors, documents, "document", found.documents, found.failed)
	found.editOnly = editOnlyIDs(mentions, editMentions)
	if err := loadMentionDeliveries(ctx, db, mergedIDs(mentions, editMentions), found); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadThreadLeaves, leaves, "leave", found.leaves, found.failed)
	_ = loadRecipients(ctx, db, loadCommentRecipients, threads, "thread", found.threads, found.failed)
	_ = loadRecipients(ctx, db, loadPrimaryDocumentAuthors, issues, "issue", found.primaries, found.failed)
	if len(want.architects) != 0 {
		found.architects = make(map[string]architectRoute, len(want.architects))
		_ = loadRecipients(ctx, db, loadIssueArchitects, slices.Sorted(maps.Keys(want.architects)), "architect", found.architects, found.failed)
	}
	if len(want.childArchitects) != 0 {
		private, err := loadPrivateArchitectProjects(ctx, db, want.childArchitects)
		if err != nil {
			return nil, err
		}
		found.privateArchitectProjects = private
	}
	if err := loadEventIntents(ctx, db, slices.Sorted(maps.Keys(want.events)), found); err != nil {
		return nil, err
	}
	return found, nil
}

func loadCarriedApprovalAnswers(ctx context.Context, db store.Queryer, ids []int64, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		select answer.id
		from events answer
		where answer.id = any($1::bigint[]) and exists (
			select 1 from events review
			where review.created_at = answer.created_at and review.id > answer.id
			  and review.type = 'artifact.approved' and review.payload->>'carries_version' is not null
			  and review.payload->>'ask_id' = answer.payload->>'id'
			  and review.actor = answer.actor
			  and review.payload->>'reason' is not distinct from answer.payload #>> '{answer,text}'
		)
	`, ids)
	if err != nil {
		return fmt.Errorf("read carried approval answers: %w", err)
	}
	defer rows.Close()
	found.carriedAnswers = make(map[int64]struct{})
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		found.carriedAnswers[id] = struct{}{}
	}
	return rows.Err()
}

// mergedIDs is the ids of both lists, sorted and each once, as validIDs answers each: the one
// list loadMentionDeliveries reads for a batch's new comments and for the comments its edits ask
// the failed mentions of, which costs the two statements of that read whatever either list holds.
func mergedIDs(ids, more []string) []string {
	both := slices.Concat(ids, more)
	slices.Sort(both)
	return slices.Compact(both)
}

// editOnlyIDs names each comment of editMentions that mentions does not hold: a comment the batch
// read only because an edit asked which of its mentions failed. Its reading is read and kept
// whole, like every other, and the batch's readings leave it out (lookups.readings). Both lists
// are sorted (validIDs).
func editOnlyIDs(mentions, editMentions []string) map[string]struct{} {
	editOnly := make(map[string]struct{}, len(editMentions))
	for _, id := range editMentions {
		if _, both := slices.BinarySearch(mentions, id); !both {
			editOnly[id] = struct{}{}
		}
	}
	return editOnly
}

// validIDs returns the canonical form (canonicalID) of every id of set that is a uuid, sorted and
// each once. Every other id is recorded in failed under kind, with the error format names it by -
// except a thread's, the reply_to of a reply, which commentRecipients and threadLeaves both read:
// one that is no uuid replies under no comment, so its thread reaches no session and nobody left
// it, and it is neither read nor failed (both answer it no session and no error, and the reply
// holds nothing back). format is unused for those two kinds.
func validIDs(set map[string]struct{}, kind, format string, failed map[string]error) []string {
	canonical := map[string]struct{}{}
	for id := range set {
		parsed, err := uuid.Parse(id)
		if err != nil {
			if kind != "thread" && kind != "leave" {
				failed[kind+":"+id] = fmt.Errorf(format+": not a uuid: %w", id, err)
			}
			continue
		}
		canonical[parsed.String()] = struct{}{}
	}
	return slices.Sorted(maps.Keys(canonical))
}

// canonicalID is the key a lookup of a uuid kind answers id under: the canonical text of a uuid,
// which is what uuid::text writes and so what every read keys its rows by, or id itself when it is
// no uuid, which validIDs records failed under, or, for a thread, leaves with no entry.
func canonicalID(id string) string {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

type recipientRead[T any] func(ctx context.Context, db store.Queryer, ids []string) (map[string]T, error)

// loadRecipients runs read over ids in one statement and adds each id's sessions to into. A
// statement Postgres refuses (refusedStatement) - over a row of one id no read can take, a credit
// list jsonb_array_elements refuses - names no id, so its ids are run again in halves, each half
// the same way, recursing only into a half Postgres refuses, until each refused row is run alone:
// an id in a run that answers gets its sessions, and one whose own run Postgres refuses is recorded
// failed (failRecipients) with that run's error. So one id's row fails only the events that asked
// that id, whichever owners asked the statement's other ids, and costs about 2*log2(len(ids)) more
// statements. A run that fails otherwise - ctx ended, or the connection was lost, refused or never
// made - would fail every later run alike, so it records its ids failed with its error, runs
// nothing more, and returns the error, on which each run it was a half of records its own ids not
// yet run failed too and returns it in turn: every id not yet run is recorded failed, which
// releases the events when the error is the stop (batchEvent.resolveLost). The error the outermost
// run returns leaves nothing to record, and loadLookups drops it.
func loadRecipients[T any](ctx context.Context, db store.Queryer, read recipientRead[T], ids []string, kind string, into map[string]T, failed map[string]error) error {
	recipients, err := read(ctx, db, ids)
	switch {
	case err == nil:
		maps.Copy(into, recipients)
		return nil
	case !refusedStatement(ctx, err):
		failRecipients(ids, kind, err, failed)
		return err
	case len(ids) == 1:
		failRecipients(ids, kind, err, failed)
		return nil
	}
	for start, end := 0, len(ids)/2; start < len(ids); start, end = end, len(ids) {
		if err := loadRecipients(ctx, db, read, ids[start:end], kind, into, failed); err != nil {
			failRecipients(ids[end:], kind, err, failed)
			return err
		}
	}
	return nil
}

// refusedStatement reports whether Postgres refused a statement over the rows it read while ctx
// was still live. The statement may succeed over fewer rows. An ended context or a refused
// connection (*pgconn.ConnectError) is not a refused statement. Neither is a failure in class
// 08 (connection exception), 40 (transaction rollback), 53 (insufficient resources),
// 57 (operator intervention, including admin_shutdown at failover), or 58 (system error):
// a run over any of the rows may meet those errors.
func refusedStatement(ctx context.Context, err error) bool {
	var connect *pgconn.ConnectError
	if ctx.Err() != nil || errors.As(err, &connect) {
		return false
	}
	s := store.ReadSQLState(err)
	return s.PgError() != nil &&
		!(s.ConnectionException() || s.TransactionRollback() || s.InsufficientResources() ||
			s.OperatorIntervention() || s.SystemError())
}

func failRecipients(ids []string, kind string, err error, failed map[string]error) {
	unanswered := &unansweredRecipients{err: err}
	for _, id := range ids {
		failed[kind+":"+id] = unanswered
	}
}

func loadFollowers(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		select a.id::text, coalesce(f.session_id, ''),
		       case when a.author->>'kind' = 'session' then coalesce(a.author->>'id', '') else '' end
		from asks a left join ask_followers f on f.ask_id = a.id
		where a.id = any($1::text[]::uuid[])
		order by a.id, f.since, f.session_id
	`, ids)
	if err != nil {
		return fmt.Errorf("load the batch's ask followers: %w", err)
	}
	found.askAuthors = make(map[string]string)
	var askID, sessionID, author string
	_, err = pgx.ForEachRow(rows, []any{&askID, &sessionID, &author}, func() error {
		if sessionID != "" {
			found.asks[askID] = append(found.asks[askID], sessionID)
		}
		if author != "" {
			found.askAuthors[askID] = author
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's ask followers: %w", err)
	}
	return nil
}

func loadAnsweredCommentAuthors(ctx context.Context, db store.Queryer, ids []string) (map[string]string, error) {
	rows, err := db.Query(ctx, `
		select id::text, coalesce(author->>'id', '')
		from comments where id = any($1::text[]::uuid[]) and author->>'kind' = 'session'
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("load answered comment authors: %w", err)
	}
	authors := make(map[string]string, len(ids))
	var id, author string
	_, err = pgx.ForEachRow(rows, []any{&id, &author}, func() error {
		authors[id] = author
		return nil
	})
	return authors, err
}

func loadRootComments(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		with recursive chain as (
			select id as start, id, reply_to, author, anchor, artifact_id, 0 as depth
			from comments where id = any($1::text[]::uuid[])
			union
			select h.start, c.id, c.reply_to, c.author, c.anchor, c.artifact_id, h.depth + 1
			from comments c join chain h on c.id = h.reply_to
			where h.depth < $2
		)
		select start::text, author, exists (
			select 1 from artifacts a
			where a.id = coalesce((chain.anchor->>'artifact_id')::uuid, chain.artifact_id) and a.kind = 'doc'
		)
		from chain
		where reply_to is null
		order by start, depth
	`, ids, threadreach.MaxDepth)
	if err != nil {
		return fmt.Errorf("load the batch's comment roots: %w", err)
	}
	var start string
	var author []byte
	var document bool
	_, err = pgx.ForEachRow(rows, []any{&start, &author, &document}, func() error {
		if _, ok := found.roots[start]; !ok {
			found.roots[start] = threadRoot{author: slices.Clone(author), document: document}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's comment roots: %w", err)
	}
	return nil
}

// loadThreadLeaves reads, in one statement for a whole batch (or for half of a refused one's ids,
// when loadRecipients runs it again in halves), the sessions whose leave of the thread of each
// comment in ids stands (threadreach.LeavesQuery), keyed by that comment's id. ids are canonical
// uuids (validIDs): an id that is no uuid names no thread and has no entry. It is run as a
// recipient read is (loadRecipients), so a stop that cancels it releases the events that asked it
// rather than failing the batch.
func loadThreadLeaves(ctx context.Context, db store.Queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load the batch's thread leaves", threadreach.LeavesQuery, ids, threadreach.MaxDepth)
}

func loadMessageAuthors(ctx context.Context, db store.Queryer, ids, rootIDs []string, found *lookups) error {
	if len(ids) == 0 && len(rootIDs) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		with recursive chain as (
			select id as start, id, in_reply_to, author
			from messages where id = any($2::text[]::uuid[])
			union
			select c.start, m.id, m.in_reply_to, m.author
			from messages m join chain c on m.id = c.in_reply_to
		)
		select id::text, author, false from messages where id = any($1::text[]::uuid[])
		union all
		select start::text, author, true from chain where in_reply_to is null and author->>'kind' = 'session'
	`, ids, rootIDs)
	if err != nil {
		return fmt.Errorf("load the batch's message authors: %w", err)
	}
	var id string
	var author []byte
	var root bool
	if len(rootIDs) > 0 {
		found.messageRootAuthors = make(map[string]string, len(rootIDs))
	}
	_, err = pgx.ForEachRow(rows, []any{&id, &author, &root}, func() error {
		if !root {
			found.messages[id] = json.RawMessage(slices.Clone(author))
			return nil
		}
		actor, _, err := decodeAuthor(author, "message thread root", id)
		if err != nil {
			return err
		}
		found.messageRootAuthors[id] = actor.ID
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's message authors: %w", err)
	}
	return nil
}

const documentSessionAuthorsQuery = `
	with documents as (
		select id as key, id as artifact_id
		from unnest($1::text[]::uuid[]) as id
	),
	credited as (` + threadreach.DocumentCreditsSQL + `)
	select key::text, author->>'id'
	from credited
	where ` + threadreach.SessionCreditSQL + `
	group by key, author->>'id'
	order by key, min(rank)
`

func loadDocumentSessionAuthors(ctx context.Context, db store.Queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load document session authors", documentSessionAuthorsQuery, ids)
}

// mentionDeliveryQuery groups every comment's mention attempts by the session each counts under
// (model.MentionSessionSQL) and by its target, and reports of each group the mode the comment
// recorded on that mention, whether the listener took an attempt (sent, or queued for a session
// that is not running, which reaches it when it runs again: model.DeliveryTakenStatesSQL), is past
// the lease a send is waited out for (model.MentionResumedSQL), is live (model.MentionLiveSQL), is
// abandoned (model.MentionAbandonedSQL), whether any attempt of it failed or is abandoned
// (mentionDeliveries.fallbackKeys; that flag and the sent one together say whether the group has
// settled at all, which is what mentionDeliveries.settledKeys holds a key for), and whether an
// attempt of it still owed a send was created more than the bound a role route's forward waits
// an unnamed mention out for ago (unnamedForwardBound, unpinnedRoleMentions.record). That last
// one is read of every group and carried by the unpinned ones alone: the attempts of a session
// the reading can name decide their copies by their state, and the state of one past this bound
// is mentionResending whichever side of it the attempt is. What mode those
// attempts went in does not matter: every attempt of one mention sends under the mention's own
// key (model.CommentMentionIdempotencyKey),
// so the mode comes from comment_mentions - one row per (comment, target), which is what makes
// min() of it that row's mode - and never from the attempts themselves. Every attempt is opened
// under that row (claimCommentDeliveryAttempt in internal/dispatch/api), so the mention's mode
// is there for every attempt a comment's own write recorded; the join is an outer one all the
// same, and an attempt with no mention row beside it is read under its own mode. What this
// reading decides is what the outbox holds back while a send is live, and an attempt dropped
// from it is a send the outbox publishes a copy beside, which is the one outcome every rule
// here exists to stop.
var mentionDeliveryQuery = `
	select d.comment_id::text,
	       ` + model.MentionSessionSQL("d") + `,
	       d.target,
	       coalesce(min(m.delivery), min(d.delivery)),
	       bool_or(d.state in ` + model.DeliveryTakenStatesSQL + `),
	       bool_or(d.state = 'pending' and ` + model.MentionResumedSQL("d") + `),
	       bool_or(d.state = 'pending' and ` + model.MentionLiveSQL("d") + `),
	       bool_or(d.state = 'pending' and ` + model.MentionAbandonedSQL("d") + `),
	       bool_or(d.state = 'failed' or (d.state = 'pending' and ` + model.MentionAbandonedSQL("d") + `)),
	       bool_or(d.state = 'pending' and ` + model.MentionResumedSQL("d") +
	` and d.created_at < now() - ` + unnamedForwardBoundInterval + `)
	from comment_deliveries d
	left join comment_mentions m on m.comment_id = d.comment_id and m.target = d.target
	where d.comment_id = any($1::text[]::uuid[])
	group by 1, 2, 3
`

// mentionFallbackHoldsQuery lists every destination of every comment in ids a fallback row owns,
// settled or not: a row settled published or skipped that copy once, so the event's own publish
// skips the destination for good (mentionDeliveries.held).
const mentionFallbackHoldsQuery = `
	select comment_id::text, destination
	from comment_fallback_copies
	where comment_id = any($1::text[]::uuid[])
`

// fallbackChoice is which of one comment's attempts names the dedupe key each of its keys'
// copies carries: for each session the lowest of the targets whose attempt of it failed, for
// each target the lowest of the sessions whose attempt of it failed, and for each session the
// settled mention whose key its settled map holds (settledMention,
// mentionDeliveries.settledKeys).
type fallbackChoice struct {
	targetOf  map[string]string
	sessionOf map[string]string
	settledOf map[string]settledMention
}

type settledMention struct {
	target    string
	delivered bool
}

// beats reports whether this mention names the session's settled key in place of current. A
// mention that delivered wins over one that only failed: its key is the one that session's host
// claimed when the send landed, while the key of a mention that never landed is one no host has
// claimed. Of two mentions of one kind the lowest target wins, the way fallbackKeys picks among
// a session's failed targets, so one reading of a comment names one key per session.
//
// Which of the two the winner is leaves the lookup in mentionDeliveries.deliveredMentions, the
// sessions a mention of the comment delivered to: a delivered mention beats every failed one,
// so a session in that set is one whose settled key its host has claimed, which is what lets a
// role route's forward carrying that key skip the wait for an unnamed mention
// (mentionHolds.keyedByADeliveredMention, roleCopyWaitsForAMention).
func (m settledMention) beats(current settledMention) bool {
	if m.delivered != current.delivered {
		return m.delivered
	}
	return m.target < current.target
}

// loadMentionDeliveries reads what the mentions of every comment in ids did and which of their
// destinations fallback rows own (mentionDeliveries), in two statements. Two events ask for a
// comment: a comment.created that names a mentioned session, which takes the whole reading, both
// the destinations it adds and the routes a mention's target suppresses (eventDestinations), and
// a comment.edited whose payload names a mention, which takes that reading's failed mentions
// alone (lookup.mentionFallbackKeys) and adds no reading to the batch's (editOnlyIDs,
// lookups.readings). Every other event, resolutions and reopenings included, asks for no comment
// and suppresses nothing. A comment no attempt was recorded for answers empty sets, so it
// suppresses nothing either.
//
// An attempt that names no session is read under its target alone, as every reading here is, and
// its target's role is recorded beside it with the state the attempt is in
// (unpinnedRoleMentions.record), for as long as its send is still coming: that role is all there
// is to say whose copies of the comment the attempt decides, and its holder is resolved once the
// batch has read every comment (resolveUnpinnedRoleMentions).
func loadMentionDeliveries(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	of := func(commentID string) mentionDeliveries {
		deliveries, ok := found.mentions[commentID]
		if !ok {
			deliveries = newMentionDeliveries()
			found.mentions[commentID] = deliveries
		}
		return deliveries
	}
	rows, err := db.Query(ctx, mentionDeliveryQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's mention deliveries: %w", err)
	}
	var commentID, target, mode string
	var sessionID *string
	var sent, resending, sending, abandoned, failedSend, pastForwardBound bool
	chosen := map[string]*fallbackChoice{}
	_, err = pgx.ForEachRow(rows,
		[]any{&commentID, &sessionID, &target, &mode, &sent, &resending, &sending, &abandoned, &failedSend,
			&pastForwardBound},
		func() error {
			deliveries := of(commentID)
			state := mentionStateOf(sent, resending, sending, abandoned)
			if sessionID == nil {
				if deliveries.unpinnedTargets == nil {
					deliveries.unpinnedTargets = make(map[string]struct{})
					found.mentions[commentID] = deliveries
				}
				deliveries.unpinnedTargets[target] = struct{}{}
			}
			if sessionID == nil && (state == mentionSending || state == mentionResending) {
				// An attempt of this target names no session and its send is still coming:
				// only the role's holder says whose copies it decides, the mention's own
				// idempotency key says what any copy of this comment it may yet be pinned to
				// goes under, and the attempt's age says whether a role route's forward waits
				// that send out or is held as a row instead (unpinnedRoleMentions,
				// unpinnedRoleMentions.keyFor, unnamedForwardBound).
				deliveries.unpinned.record(commentID, target, mode, state, pastForwardBound)
			}
			if sessionID != nil {
				deliveries.sessions.record(*sessionID, state)
				if sent || failedSend {
					pick, ok := chosen[commentID]
					if !ok {
						pick = &fallbackChoice{targetOf: map[string]string{}, sessionOf: map[string]string{},
							settledOf: map[string]settledMention{}}
						chosen[commentID] = pick
					}
					key := contracts.AgentSendDedupeKey(
						*sessionID, model.CommentMentionIdempotencyKey(commentID, target, mode))
					settled := settledMention{target: target, delivered: sent}
					if current, ok := pick.settledOf[*sessionID]; !ok || settled.beats(current) {
						pick.settledOf[*sessionID] = settled
						deliveries.settledKeys[*sessionID] = key
					}
					if sent {
						// A delivered mention beats every failed one, so this session's
						// settled key is a key its host claimed, whichever of its mentions
						// won it above (settledMention.beats,
						// mentionDeliveries.deliveredMentions).
						deliveries.deliveredMentions[*sessionID] = struct{}{}
					}
					if failedSend {
						if lowest, ok := pick.targetOf[*sessionID]; !ok || target < lowest {
							pick.targetOf[*sessionID] = target
							deliveries.fallbackKeys[*sessionID] = key
						}
						if lowest, ok := pick.sessionOf[target]; !ok || *sessionID < lowest {
							pick.sessionOf[target] = *sessionID
							deliveries.targetFallbackKeys[target] = key
						}
					}
				}
			}
			deliveries.targets.record(target, state)
			return nil
		})
	if err != nil {
		return fmt.Errorf("load the batch's mention deliveries: %w", err)
	}
	held, err := db.Query(ctx, mentionFallbackHoldsQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's fallback copies: %w", err)
	}
	var destination string
	if _, err := pgx.ForEachRow(held, []any{&commentID, &destination}, func() error {
		of(commentID).held[destination] = struct{}{}
		return nil
	}); err != nil {
		return fmt.Errorf("load the batch's fallback copies: %w", err)
	}
	return nil
}

// mentionDeliveriesOf reads what one comment's mentions did, the read loadMentionDeliveries makes
// for a batch, over that comment alone: the fallback pass decides one row at a time, and reads
// its key's attempts as a copy held back for that key reads them (destinations.leftTo). The read
// is of every mention of that comment, not of that key's alone, which is what lets the pass key
// a role destination's forward by the holder's own settled mention as the event's own publish
// does (decideFallbackCopy, roleFallbackKey).
func mentionDeliveriesOf(ctx context.Context, db store.Queryer, commentID string) (mentionDeliveries, error) {
	found := &lookups{mentions: map[string]mentionDeliveries{}, failed: map[string]error{}}
	id := canonicalID(commentID)
	if err := loadMentionDeliveries(ctx, db, []string{id}, found); err != nil {
		return mentionDeliveries{}, fmt.Errorf("load mention deliveries of comment %q: %w", commentID, err)
	}
	deliveries, ok := found.mentions[id]
	if !ok {
		deliveries = newMentionDeliveries()
	}
	return deliveries, nil
}
