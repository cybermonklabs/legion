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

type lookup interface {
	followers(askID string) ([]string, error)
	rootCommentAuthor(commentID string) (model.Actor, bool, error)
	messageAuthor(messageID string) (model.Actor, bool, error)
	documentAuthors(artifactID string) ([]string, error)
	commentRecipients(commentID string) ([]threadRecipient, error)
	primaryDocumentAuthors(issueKey string) ([]string, error)
	mentionDeliveries(commentID string) (mentionDeliveries, error)
	// mentionFallbackKeys answers the failed mentions of one comment alone
	// (mentionDeliveries.fallbackKeys, keyed by session), which is all a comment's edit asks of
	// its mentions: whether the session a document credits was named by the comment and never
	// reached by that mention (addAuthorRoutes). It adds no reading of that comment anywhere
	// else: a comment only an edit asked for is left out of the batch's readings
	// (lookups.editOnly, lookups.readings).
	mentionFallbackKeys(commentID string) (map[string]string, error)
	threadLeaves(commentID string) ([]string, error)
	intentsOfEvent(eventID int64) []eventIntent
}

type wanted struct {
	asks, comments, messages, documents, threads, issues, mentions, editMentions, leaves map[string]struct{}
	events                                                                               map[int64]struct{}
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

type unansweredRecipients struct{ err error }

func (e *unansweredRecipients) Error() string { return e.err.Error() }

func (e *unansweredRecipients) Unwrap() error { return e.err }

type lookups struct {
	asks         map[string][]string
	roots        map[string]json.RawMessage
	messages     map[string]json.RawMessage
	documents    map[string][]string
	threads      map[string][]threadRecipient
	primaries    map[string][]string
	mentions     map[string]mentionDeliveries
	leaves       map[string][]string
	eventIntents map[int64][]eventIntent
	editOnly     map[string]struct{}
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

// loadLookups reads what want asks for, one statement per kind that asks anything, so a batch costs
// at most ten reads however many events it holds: ask followers, thread root authors, message
// authors, document credits (loadDocumentSessionAuthors), mention deliveries and the fallback
// copies that own a destination of one (loadMentionDeliveries, two statements), comment recipients
// (loadCommentRecipients), primary document authors (loadPrimaryDocumentAuthors), the leaves of
// the batch's threads (loadThreadLeaves) and the delivery intents of the batch's events
// (loadEventIntents, dispatch://INFRA-7343). Each read is
// the per-id read the outbox made before, over a set of ids: the same rows, in the same order for
// each id. Every kind but the issues' is a uuid, read and answered in its canonical form
// (validIDs, canonicalID); an id that is no uuid is never sent to Postgres, which would refuse the
// whole statement over it, and is recorded failed, as the per-id read failed on it before - but a
// reply's reply_to, which then names no thread, has no recipients and fails nothing. The mention
// read is of two sets of comments at once - the new comments whose destinations read what their
// mentions did (wanted.mentions) and the comments whose edits ask which of their mentions failed
// (wanted.editMentions, mentionFallbackKeys) - so it costs its two statements whatever either set
// holds, and the reading of a comment only an edit asked for is left out of the batch's readings
// (editOnlyIDs, lookups.readings).
//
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
		asks: map[string][]string{}, roots: map[string]json.RawMessage{},
		messages: map[string]json.RawMessage{}, documents: map[string][]string{},
		threads: map[string][]threadRecipient{}, primaries: map[string][]string{},
		mentions: map[string]mentionDeliveries{}, leaves: map[string][]string{},
		eventIntents: map[int64][]eventIntent{},
		failed:       map[string]error{},
	}
	asks := validIDs(want.asks, "ask", "load followers of ask %q", found.failed)
	comments := validIDs(want.comments, "comment", "load root comment author %q", found.failed)
	messages := validIDs(want.messages, "message", "load message author %q", found.failed)
	documents := validIDs(want.documents, "document", "load document %q session authors", found.failed)
	mentions := validIDs(want.mentions, "mention", "load mention deliveries of comment %q", found.failed)
	editMentions := validIDs(want.editMentions, "mention", "load mention deliveries of comment %q", found.failed)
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
	found.editOnly = editOnlyIDs(mentions, editMentions)
	if err := loadMentionDeliveries(ctx, db, mergedIDs(mentions, editMentions), found); err != nil {
		return nil, err
	}
	_ = loadRecipients(ctx, db, loadThreadLeaves, leaves, "leave", found.leaves, found.failed)
	_ = loadRecipients(ctx, db, loadCommentRecipients, threads, "thread", found.threads, found.failed)
	_ = loadRecipients(ctx, db, loadPrimaryDocumentAuthors, issues, "issue", found.primaries, found.failed)
	if err := loadEventIntents(ctx, db, slices.Sorted(maps.Keys(want.events)), found); err != nil {
		return nil, err
	}
	return found, nil
}

func mergedIDs(ids, more []string) []string {
	both := slices.Concat(ids, more)
	slices.Sort(both)
	return slices.Compact(both)
}

func editOnlyIDs(mentions, editMentions []string) map[string]struct{} {
	editOnly := make(map[string]struct{}, len(editMentions))
	for _, id := range editMentions {
		if _, both := slices.BinarySearch(mentions, id); !both {
			editOnly[id] = struct{}{}
		}
	}
	return editOnly
}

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

func canonicalID(id string) string {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

type recipientRead[T any] func(ctx context.Context, db store.Queryer, ids []string) (map[string][]T, error)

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
		select ask_id::text, session_id from ask_followers
		where ask_id = any($1::text[]::uuid[])
		order by ask_id, since, session_id
	`, ids)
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

func loadRootCommentAuthors(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `
		with recursive chain as (
			select id as start, id, reply_to, author, 0 as depth
			from comments where id = any($1::text[]::uuid[])
			union
			select h.start, c.id, c.reply_to, c.author, h.depth + 1
			from comments c join chain h on c.id = h.reply_to
			where h.depth < $2
		)
		select start::text, author
		from chain
		where reply_to is null
		order by start, depth
	`, ids, threadreach.MaxDepth)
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

func loadThreadLeaves(ctx context.Context, db store.Queryer, ids []string) (map[string][]string, error) {
	if len(ids) == 0 {
		return map[string][]string{}, nil
	}
	return loadKeyedSessions(ctx, db, "load the batch's thread leaves", threadreach.LeavesQuery, ids, threadreach.MaxDepth)
}

func loadMessageAuthors(ctx context.Context, db store.Queryer, ids []string, found *lookups) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := db.Query(ctx, `select id::text, author from messages where id = any($1::text[]::uuid[])`, ids)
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

const mentionFallbackHoldsQuery = `
	select comment_id::text, destination
	from comment_fallback_copies
	where comment_id = any($1::text[]::uuid[])
`

type fallbackChoice struct {
	targetOf  map[string]string
	sessionOf map[string]string
	settledOf map[string]settledMention
}

type settledMention struct {
	target    string
	delivered bool
}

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
			if sessionID == nil && (state == mentionSending || state == mentionResending) {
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
		of(commentID).held.add(destination)
		return nil
	}); err != nil {
		return fmt.Errorf("load the batch's fallback copies: %w", err)
	}
	return nil
}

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
