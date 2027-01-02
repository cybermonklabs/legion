package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lookup answers the reads an event's destinations depend on: an ask's followers in the order they
// joined, a comment's thread root's author, a message's author, the sessions a document credits,
// the sessions a person's reply under a comment reaches and where the read found each
// (loadCommentRecipients, threadRecipient), the sessions an issue's primary document credits
// (loadPrimaryDocumentAuthors), how a comment's mentions ended (mentionOutcomes), and whom the
// answer that a take-back takes back reached (withdrawnAnswer).
// A comment or message that does not exist answers no author, found false.
type lookup interface {
	followers(askID string) ([]string, error)
	rootCommentAuthor(commentID string) (model.Actor, bool, error)
	messageAuthor(messageID string) (model.Actor, bool, error)
	documentAuthors(artifactID string) ([]string, error)
	commentRecipients(commentID string) ([]threadRecipient, error)
	primaryDocumentAuthors(issueKey string) ([]string, error)
	// mentionOutcomes answers the sessions that an attempt of a mention of the comment failed to reach
	// or has not reached yet (loadMentionOutcomes), which is all a comment's edit asks of its mentions:
	// whether a session a rule would leave out was named by the comment and not reached by that
	// attempt (mentionOutcomesOf).
	mentionOutcomes(commentID string) (mentionOutcomes, error)
	// threadLeaves answers the sessions whose leave of the thread commentID is in stands
	// (loadThreadLeaves), which every route a reply reaches a session by asks (threadLeave).
	threadLeaves(commentID string) ([]string, error)
	// intentsOfEvent answers the delivery_intents rows whose event_id is eventID, loaded once
	// per batch (loadEventIntents).
	intentsOfEvent(eventID int64) []eventIntent
	// withdrawnAnswer answers whom the answer that the take-back eventID takes back reached
	// (loadWithdrawnAnswers), and nothing where no ask.answered event gave that answer.
	withdrawnAnswer(eventID int64) withdrawnAnswer
}

// wanted is the lookup a batch's first pass over its events runs: it answers nothing and records
// every id asked for, so that the batch reads each kind once (loadLookups). An event's destinations
// ask for the same ids whatever the answers are, so a second pass over resolved lookups asks for
// exactly these.
type wanted struct {
	asks, comments, messages, documents, threads, issues, mentions, leaves map[string]struct{}
	events, takeBacks                                                      map[int64]struct{}
}

func newWanted() *wanted {
	return &wanted{
		asks: map[string]struct{}{}, comments: map[string]struct{}{},
		messages: map[string]struct{}{}, documents: map[string]struct{}{},
		threads: map[string]struct{}{}, issues: map[string]struct{}{},
		mentions: map[string]struct{}{}, leaves: map[string]struct{}{},
		events: map[int64]struct{}{}, takeBacks: map[int64]struct{}{},
	}
}

func (w *wanted) followers(askID string) ([]string, error) {
	w.asks[askID] = struct{}{}
	return nil, nil
}

func (w *wanted) rootCommentAuthor(commentID string) (model.Actor, bool, error) {
	w.comments[commentID] = struct{}{}
	return model.Actor{}, false, nil
}

func (w *wanted) messageAuthor(messageID string) (model.Actor, bool, error) {
	w.messages[messageID] = struct{}{}
	return model.Actor{}, false, nil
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

func (w *wanted) mentionOutcomes(commentID string) (mentionOutcomes, error) {
	w.mentions[commentID] = struct{}{}
	return mentionOutcomes{}, nil
}

func (w *wanted) threadLeaves(commentID string) ([]string, error) {
	w.leaves[commentID] = struct{}{}
	return nil, nil
}

func (w *wanted) intentsOfEvent(eventID int64) []eventIntent {
	w.events[eventID] = struct{}{}
	return nil
}

func (w *wanted) withdrawnAnswer(eventID int64) withdrawnAnswer {
	w.takeBacks[eventID] = struct{}{}
	return withdrawnAnswer{}
}

// withdrawnAnswer is whom an answer that a take-back takes back reached: reached, the rows its
// ask.answered event recorded of the issue's route, its claimant and the ask's followers, in their
// places (recipients.AnswerReached), and parties, the targets its text named
// (model.AskAnsweredEventPayload.NamedTargets).
type withdrawnAnswer struct {
	reached     []eventRecipient
	roleHolders []eventRecipient
	parties     []string
	retryAt     *time.Time
}

// of is the rows of reached of reason.
func (w withdrawnAnswer) of(reason string) []eventRecipient {
	var rows []eventRecipient
	for _, row := range w.reached {
		if row.Reason == reason {
			rows = append(rows, row)
		}
	}
	return rows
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

// lookups is what a batch read for the ids its events asked for (loadLookups). Each map of a uuid
// kind is keyed by the id's canonical form (canonicalID), as every read keys its rows, and
// primaries by the issue's key. failed holds each id no read answers - an id that is no uuid,
// which the column it is read from refuses (validIDs; a thread's is not failed but has no entry),
// or an id whose recipient read failed (loadRecipients) - keyed by its kind and that same key,
// with the error the event's destinations then report.
type lookups struct {
	asks         map[string][]string
	roots        map[string]json.RawMessage
	messages     map[string]json.RawMessage
	documents    map[string][]string
	threads      map[string][]threadRecipient
	primaries    map[string][]string
	mentions     map[string]mentionOutcomes
	leaves       map[string][]string
	eventIntents map[int64][]eventIntent
	withdrawals  map[int64]withdrawnAnswer
	failed       map[string]error
}

func (l *lookups) followers(askID string) ([]string, error) {
	id := canonicalID(askID)
	if err := l.failed["ask:"+id]; err != nil {
		return nil, err
	}
	return l.asks[id], nil
}

func (l *lookups) rootCommentAuthor(commentID string) (model.Actor, bool, error) {
	id := canonicalID(commentID)
	if err := l.failed["comment:"+id]; err != nil {
		return model.Actor{}, false, err
	}
	root, ok := l.roots[id]
	if !ok {
		return model.Actor{}, false, nil
	}
	return decodeAuthor(root, "comment", commentID)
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

func (l *lookups) mentionOutcomes(commentID string) (mentionOutcomes, error) {
	id := canonicalID(commentID)
	if err := l.failed["mention:"+id]; err != nil {
		return mentionOutcomes{}, err
	}
	return l.mentions[id], nil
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

func (l *lookups) withdrawnAnswer(eventID int64) withdrawnAnswer {
	return l.withdrawals[eventID]
}

func decodeAuthor(raw []byte, kind, id string) (model.Actor, bool, error) {
	var author model.Actor
	if err := json.Unmarshal(raw, &author); err != nil {
		return model.Actor{}, false, fmt.Errorf("decode %s author %q: %w", kind, id, err)
	}
	return author, true, nil
}

// loadLookups reads what want asks for, one statement per kind that asks anything, so a batch costs
// at most ten reads however many events it holds: ask followers, thread root authors, message
// authors, document credits (loadDocumentSessionAuthors), the outcomes of an edited comment's mentions
// (loadMentionOutcomes), comment recipients (loadCommentRecipients), primary document authors
// (loadPrimaryDocumentAuthors), the leaves of the batch's threads (loadThreadLeaves) and the
// delivery intents of the batch's events (loadEventIntents, dispatch://INFRA-7343), and the
// answers the batch's take-backs take back (loadWithdrawnAnswers). Each read is
// the per-id read the outbox made before, over a set of ids: the same rows, in the same order for
// each id. Every kind but the issues' is a uuid, read and answered in its canonical form (validIDs,
// canonicalID); an id that is no uuid is never sent to Postgres, which would refuse the whole
// statement over it, and is recorded failed, as the per-id read failed on it before - but a reply's
// reply_to, which then names no thread, has no recipients and fails nothing.
//
// A read of ask followers, thread root authors, message authors, mention outcomes, the
// delivery intents of the batch's events (loadEventIntents, dispatch://INFRA-7343) or the answers
// the batch's take-backs take back that fails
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
func loadLookups(ctx context.Context, db store.Queryer, relaying *relayingIntents, want *wanted) (*lookups, error) {
	found := &lookups{
		asks: map[string][]string{}, roots: map[string]json.RawMessage{},
		messages: map[string]json.RawMessage{}, documents: map[string][]string{},
		threads: map[string][]threadRecipient{}, primaries: map[string][]string{},
		leaves:       map[string][]string{},
		eventIntents: map[int64][]eventIntent{},
		withdrawals:  map[int64]withdrawnAnswer{},
		failed:       map[string]error{},
	}
	asks := validIDs(want.asks, "ask", "load followers of ask %q", found.failed)
	comments := validIDs(want.comments, "comment", "load root comment author %q", found.failed)
	messages := validIDs(want.messages, "message", "load message author %q", found.failed)
	documents := validIDs(want.documents, "document", "load document %q session authors", found.failed)
	mentions := validIDs(want.mentions, "mention", "load the mention outcomes of comment %q", found.failed)
	threads := validIDs(want.threads, "thread", "", found.failed)
	leaves := validIDs(want.leaves, "leave", "", found.failed)
	issues := slices.Sorted(maps.Keys(want.issues))
	if err := loadFollowers(ctx, db, asks, found); err != nil {
		return nil, err
	}
	if err := loadRootCommentAuthors(ctx, db, comments, found); err != nil {
		return nil, err
	}
	if err := loadMessageAuthors(ctx, db, messages, found); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadDocumentSessionAuthors, documents, "document", found.documents, found.failed)
	var err error
	if found.mentions, err = loadMentionOutcomes(ctx, db, mentions); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadThreadLeaves, leaves, "leave", found.leaves, found.failed)
	_ = loadRecipients(ctx, db, loadCommentRecipients, threads, "thread", found.threads, found.failed)
	_ = loadRecipients(ctx, db, loadPrimaryDocumentAuthors, issues, "issue", found.primaries, found.failed)
	if err := loadEventIntents(ctx, db, relaying, slices.Sorted(maps.Keys(want.events)), found); err != nil {
		return nil, err
	}
	if err := loadWithdrawnAnswers(ctx, db, slices.Sorted(maps.Keys(want.takeBacks)), found); err != nil {
		return nil, err
	}
	return found, nil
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

type recipientRead[T any] func(ctx context.Context, db store.Queryer, ids []string) (map[string][]T, error)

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
func loadRecipients[T any](ctx context.Context, db store.Queryer, read recipientRead[T], ids []string, kind string, into map[string][]T, failed map[string]error) error {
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
// 57 (operator intervention, including admin_shutdown at failover), or 58 (system error), a
// session ended for sitting idle in a transaction, or a transaction an earlier statement aborted: a
// run over any of the rows may meet those errors.
func refusedStatement(ctx context.Context, err error) bool {
	var connect *pgconn.ConnectError
	if ctx.Err() != nil || errors.As(err, &connect) {
		return false
	}
	s := store.ReadSQLState(err)
	return s.PgError() != nil &&
		!(s.ConnectionException() || s.TransactionRollback() || s.InsufficientResources() ||
			s.OperatorIntervention() || s.SystemError() || s.Is(pgerrcode.IdleInTransactionSessionTimeout) ||
			s.Is(pgerrcode.InFailedSQLTransaction))
}

func failRecipients(ids []string, kind string, err error, failed map[string]error) {
	unanswered := &unansweredRecipients{err: err}
	for _, id := range ids {
		failed[kind+":"+id] = unanswered
	}
}

var (
	followersQuery              = recipients.Followers(askrows.FollowersUnchecked, "$1::uuid[]")
	rootCommentAuthorsQuery     = recipients.RootCommentAuthors("$1::uuid[]")
	threadLeavesQuery           = recipients.Leaves("$1::uuid[]")
	messageAuthorsQuery         = recipients.MessageAuthors("$1::uuid[]")
	documentSessionAuthorsQuery = recipients.DocumentSessionAuthors("$1::uuid[]")
	withdrawnAnswersQuery       = `
		select withdrawn.take_back, withdrawn.named_targets, reached.kind, reached.addressee, reached.reason,
		       coalesce(reached.role_holder, false), outstanding.retry_at
		from (` + recipients.WithdrawnAnswers("$1::bigint[]") + `) as withdrawn (take_back, answered, named_targets)
		left join lateral (` + recipients.AnswerReached("withdrawn.answered") + `) as reached (kind, addressee, reason, place, role_holder) on true
		left join lateral (
			select greatest(next_attempt_at, now() + interval '1 second') as retry_at
			from event_delivery_outstanding where id = withdrawn.answered limit 1
		) outstanding on true
		order by withdrawn.take_back, reached.place, reached.kind, reached.addressee`
)

func loadFollowers(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, followersQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's ask followers: %w", err)
	}
	var askID, sessionID string
	_, err = pgx.ForEachRow(rows, []any{&askID, &sessionID}, func() error {
		found.asks[askID] = append(found.asks[askID], sessionID)
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's ask followers: %w", err)
	}
	return nil
}

// loadWithdrawnAnswers reads, for each take-back of ids (event ids), whom the answer it takes back
// reached (recipients.WithdrawnAnswers, recipients.AnswerReached): the answer event's rows of the
// route, the claimant and the ask's followers in their places, the session each role of its route
// and its parties was recorded reaching, and the targets its text named. A take-back that no
// ask.answered event gave has no entry, and so reaches only whom it reaches now.
func loadWithdrawnAnswers(ctx context.Context, db store.Queryer, ids []int64, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, withdrawnAnswersQuery, ids)
	if err != nil {
		return fmt.Errorf("load the answers the batch's take-backs take back: %w", err)
	}
	var takeBack int64
	var parties []string
	var kind, addressee, reason *string
	var roleHolder bool
	var retryAt *time.Time
	_, err = pgx.ForEachRow(rows, []any{&takeBack, &parties, &kind, &addressee, &reason, &roleHolder, &retryAt}, func() error {
		answer := found.withdrawals[takeBack]
		answer.parties = slices.Clone(parties)
		answer.retryAt = retryAt
		if kind != nil && addressee != nil && reason != nil {
			row := eventRecipient{Kind: *kind, Addressee: *addressee, Reason: *reason}
			answer.reached = append(answer.reached, row)
			if roleHolder {
				answer.roleHolders = append(answer.roleHolders, row)
			}
		}
		found.withdrawals[takeBack] = answer
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the answers the batch's take-backs take back: %w", err)
	}
	return nil
}

// loadRootCommentAuthors reads, for every comment in ids, its thread root's author: the walk up its
// reply_to chain to the comment humans reply under (recipients.RootCommentAuthors), which stops at
// recipients.MaxDepth, so a cycle reports no root rather than spinning.
func loadRootCommentAuthors(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, rootCommentAuthorsQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's root comment authors: %w", err)
	}
	var start string
	var author []byte
	_, err = pgx.ForEachRow(rows, []any{&start, &author}, func() error {
		if _, ok := found.roots[start]; !ok {
			found.roots[start] = json.RawMessage(slices.Clone(author))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's root comment authors: %w", err)
	}
	return nil
}

// loadThreadLeaves reads, in one statement for a whole batch (or for half of a refused one's ids,
// when loadRecipients runs it again in halves), the sessions whose leave of the thread of each
// comment in ids stands (recipients.Leaves), keyed by that comment's id. ids are canonical
// uuids (validIDs): an id that is no uuid names no thread and has no entry. It is run as a
// recipient read is (loadRecipients), so a stop that cancels it releases the events that asked it
// rather than failing the batch.
func loadThreadLeaves(ctx context.Context, db store.Queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load the batch's thread leaves", threadLeavesQuery, ids)
}

func loadMessageAuthors(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, messageAuthorsQuery, ids)
	if err != nil {
		return fmt.Errorf("load the batch's message authors: %w", err)
	}
	var id string
	var author []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &author}, func() error {
		found.messages[id] = json.RawMessage(slices.Clone(author))
		return nil
	})
	if err != nil {
		return fmt.Errorf("load the batch's message authors: %w", err)
	}
	return nil
}

func loadDocumentSessionAuthors(ctx context.Context, db store.Queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load document session authors", documentSessionAuthorsQuery, ids)
}

// mentionOutcomes is what the mentions of a comment did for the sessions they name, as a batch read
// them: missed holds each session that an attempt failed to reach or has not reached yet, with the first
// event that such an attempt is of, 0 where one records no event. Another attempt can have reached it,
// which the copy's own decision reads (decideUndecidedCopy). An attempt of a role that names no session
// yet is in no entry, since these reads resolve no role's holder: the mention counts for a session from
// the first attempt that names it.
type mentionOutcomes struct {
	comment string
	missed  map[string]int64
}

var mentionOutcomesQuery = `
	select d.comment_id::text, ` + model.MentionSessionSQL("d") + `, min(coalesce(i.event_id, 0))
	from comment_deliveries d
	left join ` + attemptIntentSQL + `
	where d.comment_id = any($1::text[]::uuid[])
	  and ` + model.MentionSessionSQL("d") + ` is not null
	  and d.state in ('failed', 'pending')
	group by 1, 2
`

func loadMentionOutcomes(ctx context.Context, db store.Queryer, ids []string) (map[string]mentionOutcomes, error) {
	found := map[string]mentionOutcomes{}
	if len(ids) == 0 {
		return found, nil
	}
	rows, err := db.Query(ctx, mentionOutcomesQuery, ids)
	if err != nil {
		return nil, fmt.Errorf("load the outcomes of the batch's mentions: %w", err)
	}
	var comment, session string
	var event int64
	_, err = pgx.ForEachRow(rows, []any{&comment, &session, &event}, func() error {
		outcomes, ok := found[comment]
		if !ok {
			outcomes = mentionOutcomes{comment: comment, missed: map[string]int64{}}
			found[comment] = outcomes
		}
		outcomes.missed[session] = event
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load the outcomes of the batch's mentions: %w", err)
	}
	return found, nil
}
