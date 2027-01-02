// Package sessionanswers is the read model of what people wrote that Dispatch addressed to one
// session: the read of GET /api/v1/agents/{session_id}/answers and of GET
<<<<<<< HEAD
// /api/v2/agents/{session_id}/answers alike (List), which the outbox's tests read back through
// too. It lists an item from the rows of event_recipients: those that a marked event's write
// records at its commit, those that the outbox's lookup path records for an event with no mark, and for an issue's architect of any event, once
// a copy reached the session, and those that the catch-up pass records for an event that an older
// build wrote or published. It lists it from the commit of its write by the delivery intents that a
// mention's or a message's own write commits to the session, until an attempt's receipt decides
// them, a message's through a Retry in another mode (attemptKind.unsettled). The
// read finds the session's rows in the window through the partial index event_recipients_session,
// keyed by the addressee and the event's time, so it reads no row of another session and no row
// before the window (query). List reads the list the current state decides; a read that hands out a
// cursor reads it as of its position (ListAsOf), and an after read (Changes) answers what changed in
// that list since an earlier read's position, rendering the items that changed as List renders
// them.
=======
// /api/v2/agents/{session_id}/answers alike (List), which the outbox's tests read back through too.
// It lists an item from the rows of event_recipients: those that a marked event's write records at
// its commit, those that the outbox's lookup path records for an event with no mark once a copy
// reached the session, and those that the catch-up pass records for an event that an older build
// wrote or published. It lists it from the commit of its write by the delivery intents that a post's
// own write commits to the session, until an attempt's receipt decides them, an older message's
// through a Retry in another mode (unsettled). The read finds the session's rows in the window
// through the partial index event_recipients_session, keyed by the addressee and the event's time,
// so it reads no row of another session and no row before the window (queries). List reads the list
// the current state decides; a read that hands out a cursor reads it as of its position (ListAsOf),
// and an after read (Changes) answers what changed in that list since an earlier read's position,
// rendering the items that changed as List renders them.
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
package sessionanswers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//carry:part answer_sources.go

//carry:part answer_items.go

//carry:part answer_queries.go

//carry:part answer_sources.go

//carry:part answer_attempts.go

//carry:part answer_queries.go

//carry:part answer_sources.go

//carry:part answer_queries.go

//carry:part answer_sources.go

//carry:part answer_queries.go

//carry:part answer_sources.go

//carry:part answer_items.go

//carry:part answer_queries.go

// Window is the window a full read of a session's answers reads when it names no start (api's
// sessionAnswersWindow). An after read re-reads the session's rows that may have changed below its
// cursor (touchedQuery's rows arm) from no further back than Window before its cursor's event: an
// event whose rows stay unsettled for longer reads as one the session's default list no longer
// holds.
const Window = 72 * time.Hour

//carry:part session_sight.go

// List lists what people wrote that Dispatch addressed to session since since, newest first by
// time, then by id descending: an ask's current answer, a comment at its current body with the
// mark of a delete, or a person's decline of an ask, each (kind, id) once (queries). A message a
// build before release 1 writes is listed once, as the comment of the same id. At a cut it reads
// cutQueries.
// Readers that declare commandOutcomes also receive failed accepted commands with a recorded
// outcome or the exact stopped receipt. Other readers omit them unless another source lists them.
// A reader that declares targetedComments gets each item that the session's own attempt reached, or
// that its own intent lists, as a comment marked Targeted. Without it, an item that a message frame
// brought to the session comes as a build before release 1 gives it, a message marked Targeted, and
// every other post as a comment with no mark, since the session saw it as a mention or has not seen
// it yet (itemRows).
// A session that a session_projects pair, a session_reached_projects pair or a credential it used
// (agent_sessions) places in a private project viewer does not see lists nothing, unless viewer is
// that session; one that none of them places there keeps its list but for the direct posts that
// viewer may not read (readableComment).
// A post on a file of such a session's conversation is left out of every other session's list by
// the same rule. List reads in one repeatable-read snapshot, so the session's place and the items
// are of the same moment.
//
// An item reached several ways carries one relation, the most specific to the session, in this order
// of precedence. A session owns an ask when it wrote the ask or follows it (ownsAsk), and only an
// owner is told that an ask is its own. A comment is replied_on_your_ask when it is in the thread of
// an ask the session owns. Else a message, or a comment with no issue and no document (a post of a
// direct conversation), is replied_to_your_message when it answers a post the session wrote and
// sent_you_a_message otherwise, as a direct message is. Else a comment is mentioned_you when a
// mention delivered it to the session (it named this session in particular), else
// replied_in_a_comment_thread when it replies to another comment, else commented_on_a_document when
// it is on a document (anchored on one, or on a project document), else commented_on_an_issue. An
// answer is answered_your_ask for an owner and answered_an_ask for any other session. A decline is
// declined_your_ask for an owner, with the words Dispatch wrote for the asking agent, and
// declined_an_ask, without those words, for any other session. The follower route delivers an ask's
// answer, decline and replies to its followers; the session route, the claimant route and a credit
// on the issue's primary document each deliver some of them to sessions that do not own the ask.
// List reads the list the current state decides (queries); a read that hands out a cursor reads it
// as of its position instead (ListAsOf).
func List(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, since time.Time, commandOutcomes, targetedComments bool) ([]model.SessionAnswer, error) {
	var items []model.SessionAnswer
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		items, err = list(ctx, tx, viewer, session, since, nil, readerFlags{commandOutcomes: commandOutcomes, targetedComments: targetedComments})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	return items, nil
}

// ListAsOf is a full read that hands out a cursor: the position at horizon, an event id at or below
// which every event is final that api proved after the request began (SinceHorizon), and the list
// as of that position with the window's start since, both read in one repeatable-read snapshot, so
// the list is the one the position describes: a write that commits after the horizon is in no
// source the position bounds (itemSources), whether or not the snapshot sees it, and the next after
// read names it from its event. floor is the earliest start an after read renders (PositionAt).
// The position carries no window: the next after read reaches the list as of it whatever since
// gave this list (Changes). The posts that receipts after the position name (movedAfter) and the
// list are read in the same snapshot, under their generic plans (listAsOfPlan). A session out of
// viewer's sight (OutOfSight) lists nothing, and its position is the one any other session gets.
func ListAsOf(ctx context.Context, pool *store.Pool, viewer model.Viewer, session string, horizon int64, since, floor time.Time, commandOutcomes, targetedComments bool) (Position, []model.SessionAnswer, error) {
	var position Position
	var items []model.SessionAnswer
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if position, err = PositionAt(ctx, tx, viewer, horizon, floor); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, listAsOfPlan); err != nil {
			return err
		}
		moved, err := movedAfter(ctx, tx, position.ID)
		if err != nil {
			return err
		}
		items, err = list(ctx, tx, viewer, session, since, &asOfPosition{id: position.ID, moved: moved}, readerFlags{commandOutcomes: commandOutcomes, targetedComments: targetedComments})
		return err
	})
	if err != nil {
		return Position{}, nil, fmt.Errorf("read session %q answers: %w", session, err)
	}
	return position, items, nil
}

// listAsOfPlan holds the rest of ListAsOf's transaction, movedAfter and the list, to their generic
// plans (plan_cache_mode force_generic_plan), which a connection then plans once. The list's plan
// reads the moved posts as an array, whatever the log holds above the position, and over a session
// of tens of thousands of deliveries ran in 81 ms against 111 ms for the plan made for the values.
// Under Postgres's default mode the plans for the values stay cheaper while the array is empty, as
// it is at the horizon, so it would plan the list afresh on every run, about 16 ms.
const listAsOfPlan = `set local plan_cache_mode = force_generic_plan`

// asOfPosition is the position a list is read as of (asOfQueries): its event id, and the posts that
// receipts after it name (movedAfter).
type asOfPosition struct {
	id    int64
	moved []string
}

// movedAfter reads the posts that receipts after the event id bound name (movedPostsQuery).
func movedAfter(ctx context.Context, db queryRower, bound int64) ([]string, error) {
	var moved []string
	if err := db.QueryRow(ctx, movedPostsQuery, bound).Scan(&moved); err != nil {
		return nil, fmt.Errorf("read the posts moved after event %d: %w", bound, err)
	}
	return moved, nil
}

// list reads the list at a cut as of the cut (cutQueries), else as of the position asOf
// (asOfQueries), or as the current state decides it where asOf is nil (queries). A session out of
// viewer's sight (OutOfSight) lists nothing.
func list(ctx context.Context, q store.Queryer, viewer model.Viewer, session string, since time.Time, asOf *asOfPosition, reader readerFlags) ([]model.SessionAnswer, error) {
	hidden, err := OutOfSight(ctx, q, viewer, session)
	if err != nil {
		return nil, err
	}
	if hidden {
		return []model.SessionAnswer{}, nil
	}
	seen := access.VisibilityArgument(viewer)
	statement, arguments := queries.of(reader), []any{session, since, seen}
	if cut, atCut := asof.CutFrom(ctx); atCut {
		statement, arguments = cutQueries.of(reader), []any{session, since, cut.Time(), seen}
	} else if asOf != nil {
		statement, arguments = asOfQueries.of(reader), append(arguments, asOf.id, asOf.moved)
	}
	rows, err := q.Query(ctx, statement, arguments...)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.SessionAnswer, error) {
		return scan(row, session)
	})
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []model.SessionAnswer{}
	}
	return items, nil
}

// scan decodes one query row into the item it is to session.
func scan(row pgx.Row, session string) (model.SessionAnswer, error) {
	var (
		item                                               model.SessionAnswer
		author, answer, rowAnswer, deletedBy               []byte
		deletedAt                                          *time.Time
		body, dispatchWords, askID, askQuestion            *string
		issueKey, issueTitle, docProject, docSlug, docName *string
		mentioned, inCommentThread, onDocument             bool
		repliesToSession, owns, direct                     bool
	)
	if err := row.Scan(
		&item.Kind, &item.ID, &item.At, &item.EditedAt, &deletedAt, &deletedBy,
		&author, &body, &dispatchWords, &answer, &rowAnswer, &item.Replaced,
		&askID, &askQuestion, &issueKey, &issueTitle, &docProject, &docSlug, &docName,
		&mentioned, &inCommentThread, &onDocument, &repliesToSession, &owns,
		&item.CommandOutcome, &direct, &item.Targeted,
	); err != nil {
		return model.SessionAnswer{}, err
	}
	// The mark of a deleted post, as every other read of one carries it: the time in UTC and
	// the actor that deleted it, from the one decode that stands behind them all.
	var err error
	if item.DeletedAt, item.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
		return model.SessionAnswer{}, fmt.Errorf("%s %s: %w", item.Kind, item.ID, err)
	}
	switch item.Kind {
	case model.SessionAnswerKindAnswer:
		var current model.AskAnswer
		if err := json.Unmarshal(answer, &current); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s answer: %w", item.ID, err)
		}
		// The node holds no act: the answer carries the row's where the node holds the row's answer
		// (asks.NodeAnswer.Gave), the one test asks.NodeAnswer.ApplyTo lays the act by.
		if current.Act == nil && len(rowAnswer) > 0 {
			var row model.AskAnswer
			if err := json.Unmarshal(rowAnswer, &row); err != nil {
				return model.SessionAnswer{}, fmt.Errorf("decode ask %s row answer: %w", item.ID, err)
			}
			if (asks.NodeAnswer{AnsweredAt: &current.At, AnsweredBy: current.User}).Gave(row) {
				current.Act = row.Act
			}
		}
		item.Relation = model.SessionAnswerRelationAnsweredAnAsk
		if owns {
			item.Relation = model.SessionAnswerRelationAnsweredYourAsk
		}
		item.At = current.At
		// The answer's own act, which a comment's or a message's author carries in its stored
		// JSON: the person answered, and the agent that answered for them is named beside them.
		item.Author = model.Actor{Kind: "user", ID: current.User, Act: current.Act}
		if current.Text != nil {
			item.Text = *current.Text
		}
		item.Selected = current.Selected
	case model.SessionAnswerKindDeclined:
		// The person who declined, with the agent that acted for them beside them where the
		// resolution's actor carries one, as an answer's author carries its act.
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode ask %s resolution actor: %w", item.ID, err)
		}
		// The person's own note, which they need not write. Nobody chose an option, so the item
		// draws none.
		if body != nil {
			item.Text = *body
		}
		item.Relation = model.SessionAnswerRelationDeclinedAnAsk
		// The words Dispatch wrote for the asking agent go to the ask's owners alone: they tell
		// the asker to decide its next step, which is no other session's to decide.
		if owns {
			item.Relation = model.SessionAnswerRelationDeclinedYourAsk
			if dispatchWords != nil {
				item.DispatchWords = *dispatchWords
			}
		}
	case model.SessionAnswerKindComment, model.SessionAnswerKindMessage:
		if err := json.Unmarshal(author, &item.Author); err != nil {
			return model.SessionAnswer{}, fmt.Errorf("decode %s %s author: %w", item.Kind, item.ID, err)
		}
		item.Text = *body
		switch {
		case item.Kind == model.SessionAnswerKindMessage && !repliesToSession:
			item.Relation = model.SessionAnswerRelationSentYouMessage
		// A reply in the thread of an ask the session owns outranks a mention: it is a reply on
		// the session's own ask however it arrived. owns is false for a comment outside an ask's
		// thread, whose ask the comment arm's left join leaves null (ownsAsk), so owns alone says
		// the comment is in such a thread. Any other session reads the reason that delivered it.
		case owns:
			item.Relation = model.SessionAnswerRelationRepliedOnYourAsk
		case repliesToSession:
			item.Relation = model.SessionAnswerRelationRepliedToYourMessage
		case direct:
			item.Relation = model.SessionAnswerRelationSentYouMessage
		case mentioned:
			item.Relation = model.SessionAnswerRelationMentionedYou
		case inCommentThread:
			item.Relation = model.SessionAnswerRelationRepliedInCommentThread
		case onDocument:
			item.Relation = model.SessionAnswerRelationCommentedOnDocument
		default:
			item.Relation = model.SessionAnswerRelationCommentedOnIssue
		}
	default:
		return model.SessionAnswer{}, fmt.Errorf("session answer %s has kind %q", item.ID, item.Kind)
	}
	item.At = item.At.UTC()
	if item.EditedAt != nil {
		edited := item.EditedAt.UTC()
		item.EditedAt = &edited
	}
	if askID != nil {
		item.Ask = &model.SessionAnswerAsk{ID: *askID, Question: *askQuestion}
	}
	item.Owner, item.Ref, item.Href = place(item.Kind, item.ID, session, issueKey, issueTitle, docProject, docSlug, docName)
	return item, nil
}

// place is where an item lives: its owner, its dispatch:// address and its relative deep link, in
// the shapes DISPATCH_HREF_REFERENCES (packages/contracts/src/dispatch-href.ts) lists - under its
// issue, or under the project document holding it. A comment on no issue and no document is a
// post of the session's direct conversation: it has no owner and no address, and links to the
// session's conversation.
func place(kind, id, session string, issueKey, issueTitle, docProject, docSlug, docName *string) (*model.OpenAskOwner, *string, string) {
	segment := kind
	// A decline is about an ask, as an answer is, so it lives at that ask's address.
	if kind == model.SessionAnswerKindAnswer || kind == model.SessionAnswerKindDeclined {
		segment = "ask"
	}
	switch {
	case issueKey != nil:
		ref := "dispatch://" + *issueKey + "/" + segment + "/" + id
		return &model.OpenAskOwner{Issue: &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}},
			&ref, "/issues/" + *issueKey + "/" + segment + "s/" + id
	case docProject != nil:
		ref := "dispatch://" + *docProject + "/artifact/" + *docSlug + "/" + segment + "/" + id
		return &model.OpenAskOwner{Document: &model.OpenAskDocument{Project: *docProject, Slug: *docSlug, Name: *docName}},
			&ref, "/projects/" + *docProject + "/documents/" + *docSlug + "?" + segment + "=" + id
	default:
		return nil, nil, "/agents/" + url.PathEscape(session) + "/live"
	}
}
