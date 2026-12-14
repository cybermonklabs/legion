package asof_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The asks of the asks and ask_followers histories' rows: ASKS-1's question and approval request,
// each opened by the session s-1, an approval request on the project ASKS's own handbook, and the
// replies in their threads. ASKS-2 is an issue an ask can be moved to with no event. An ask's
// payload can name movedBlockDocument as its block's document where the row names another.
const (
	asksProject        = "ASKS"
	asksIssue          = "ASKS-1"
	asksOtherIssue     = "ASKS-2"
	asksHandbook       = "00000000-0000-4000-8000-0000000a5d01"
	movedBlockDocument = "00000000-0000-4000-8000-0000000a5d02"
	questionAskID      = "00000000-0000-4000-8000-0000000a5c01"
	approvalAskID      = "00000000-0000-4000-8000-0000000a5c02"
	handbookAskID      = "00000000-0000-4000-8000-0000000a5c03"
	firstReplyID       = "00000000-0000-4000-8000-0000000a5c11"
	secondReplyID      = "00000000-0000-4000-8000-0000000a5c12"
	thirdReplyID       = "00000000-0000-4000-8000-0000000a5c13"
	handbookReplyID    = "00000000-0000-4000-8000-0000000a5c14"
)

func init() {
	registerHistory(historyEntity{
		table: "asks",
		// The ask's state read and its hand-back read the seven state types; the hand-back's reply
		// is the creating event of a reply in the ask's thread.
		types: []string{
			"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of",
			"ask.anchor_refreshed", "comment.created", "comment.answered",
		},
		// Each read names its event by the id in its payload, the ask's or the reply's, whatever
		// the event's owner; the reader keeps the thread's gate on the present comments.ask_id.
		owners:    func(row string) string { return row + ".payload->>'id' is not null" },
		keys:      []string{"id"},
		oldShadow: oldShadowAsks,
		seed:      seedAsks,
		eventOf: func(eventType string) historyWrite {
			if eventType == "comment.created" || eventType == "comment.answered" {
				return historyWrite{issueOwned(asksIssue), eventType, commentPayload(askReply(seededAsk(questionAskID), firstReplyID, sessionActor("s-2"), historyCommitAt))}
			}
			return historyWrite{issueOwned(asksIssue), eventType, askPayload(seededAsk(questionAskID))}
		},
		commits: []historyCommitRow{
			{
				name: "a reply in an ask's thread records its creating event, which writes no asks row",
				write: historyWrite{issueOwned(asksIssue), "comment.created",
					commentPayload(askReply(seededAsk(approvalAskID), firstReplyID, sessionActor("s-2"), historyCommitAt))},
				recorded: true,
				columns:  map[string]any{"item_id": firstReplyID, "question": nil, "state": nil, "options": nil, "block_artifact_id": nil},
			},
			{
				name:     "an answer records the ask as its payload left it",
				write:    historyWrite{issueOwned(asksIssue), "ask.answered", askPayload(askAnswered(seededAsk(questionAskID), asksClock("10:00:00")))},
				recorded: true,
				columns: map[string]any{"item_id": questionAskID, "question": "Ship it?", "state": "answered", "urgency": "med",
					"multiple": "false", "block_id": nil, "asked_of": nil},
			},
			{
				name: "a delivery receipt of a reply records nothing",
				write: historyWrite{issueOwned(asksIssue), "comment.delivery", model.CommentDeliveryEventPayload{
					CommentID: firstReplyID, Target: "session:s-3", Attempt: 1, Delivery: "btw", State: "sent",
				}},
			},
			{
				name:  "an ask event whose payload names no ask records nothing",
				write: historyWrite{issueOwned(asksIssue), "ask.opened", map[string]any{"question": "Ship it?"}},
			},
			{
				name: "an ask event whose payload holds values no cast reads commits with those columns null",
				write: historyWrite{issueOwned(asksIssue), "ask.edited", map[string]any{
					"id": questionAskID, "question": "Ship it?", "multiple": "maybe", "edited_at": "not yet",
					"block_artifact": map[string]any{"id": "handbook"}, "asked_of_at": "tomorrow 10:00",
				}},
				recorded: true,
				columns:  map[string]any{"item_id": questionAskID, "question": "Ship it?", "multiple": nil, "edited_at": nil, "block_artifact_id": nil, "asked_of_at": nil},
			},
			{
				// The shadow compared the payload's id with the ask's as text, and so does the reader
				// with the text the history keeps: an id in upper case names no ask in either.
				name:     "an ask event whose payload id is in upper case records that text, which names no ask",
				write:    historyWrite{issueOwned(asksIssue), "ask.edited", map[string]any{"id": strings.ToUpper(questionAskID), "question": "Ship it?"}},
				recorded: true,
				columns:  map[string]any{"item_id": strings.ToUpper(questionAskID), "question": "Ship it?"},
				filled:   true,
			},
		},
		reads: []historyReadRow{
			{"the question of the ask's newest state event at the cut", func(w world) historyRead {
				id := askEvent(w, "ask.edited", askEdited(seededAsk(questionAskID), "Ship it now?", asksClock("10:00:00")), asksClock("10:00:00"))
				return historyRead{
					event: id, change: `update asks_history set question = 'Ship it from the history?' where event_id = $1`,
					cut: "2026-11-12T10:30:00Z", read: `select question from asks where id = $1`, args: []any{questionAskID},
					payload: "Ship it now?", history: "Ship it from the history?",
				}
			}},
			{"the state of the ask's newest state event at the cut", func(w world) historyRead {
				id := askEvent(w, "ask.answered", askAnswered(seededAsk(questionAskID), asksClock("10:00:00")), asksClock("10:00:00"))
				return historyRead{
					event: id, change: `update asks_history set state = 'open' where event_id = $1`,
					cut: "2026-11-12T10:30:00Z", read: `select state from asks where id = $1`, args: []any{questionAskID},
					payload: "answered", history: "open",
				}
			}},
			{"the reply the newest hand-back at the cut names", func(w world) historyRead {
				approval := seededAsk(approvalAskID)
				reply := replyTo(w, approval, firstReplyID, "comment.created", sessionActor("s-2"), asksClock("09:10:00"))
				handBack(w, approval, firstReplyID, asksClock("09:30:00"))
				return historyRead{
					event: reply, change: `update asks_history set item_id = '` + thirdReplyID + `' where event_id = $1`,
					cut: "2026-11-12T10:00:00Z", read: `select handed_back_reply_id::text from asks where id = $1`, args: []any{approvalAskID},
					payload: firstReplyID, history: nil,
				}
			}},
		},
		workload: asksWorkload(),
		rules:    asksRules(),
		shapes: map[string][]historyShapeColumn{
			"ask.opened":           askShapeColumns,
			"ask.answered":         askShapeColumns,
			"ask.edited":           askShapeColumns,
			"ask.resolved":         askShapeColumns,
			"ask.handed_back":      askShapeColumns,
			"ask.asked_of":         askShapeColumns,
			"ask.anchor_refreshed": askShapeColumns,
			"comment.created":      {{"item_id", []string{"id"}}},
			"comment.answered":     {{"item_id", []string{"id"}}},
		},
	})
	registerHistory(historyEntity{
		table: "ask_followers",
		// The shadow tests ask.opened alone of the ask's state events, so the other six state types
		// decide no follower and are left out; a reply in the thread follows from its creating event.
		types: []string{"ask.opened", "ask.follower_added", "ask.follower_removed", "comment.created", "comment.answered"},
		// The opening and the replies are read by the id in their payload, the follows by the ask's
		// id in theirs (ask_id).
		owners: func(row string) string {
			return row + ".payload->>'id' is not null or " + row + ".payload->>'ask_id' is not null"
		},
		keys:      []string{"ask_id", "session_id"},
		oldShadow: oldShadowAskFollowers,
		seed:      seedAsks,
		eventOf: func(eventType string) historyWrite {
			switch eventType {
			case "ask.follower_added", "ask.follower_removed":
				return historyWrite{issueOwned(asksIssue), eventType, followPayload(questionAskID, "s-4")}
			case "comment.created", "comment.answered":
				return historyWrite{issueOwned(asksIssue), eventType, commentPayload(askReply(seededAsk(questionAskID), firstReplyID, sessionActor("s-2"), historyCommitAt))}
			}
			return historyWrite{issueOwned(asksIssue), eventType, askPayload(seededAsk(questionAskID))}
		},
		commits: []historyCommitRow{
			{
				name:     "a follow records the ask and the session",
				write:    historyWrite{issueOwned(asksIssue), "ask.follower_added", followPayload(questionAskID, "s-4")},
				recorded: true,
				columns:  map[string]any{"ask_id": questionAskID, "session_id": "s-4", "item_id": nil, "author_kind": nil, "author_id": nil},
			},
			{
				name:     "an ask's opening records its author",
				write:    historyWrite{issueOwned(asksIssue), "ask.opened", askPayload(seededAsk(questionAskID))},
				recorded: true,
				columns:  map[string]any{"item_id": questionAskID, "author_kind": "session", "author_id": "s-1", "ask_id": nil, "session_id": nil},
			},
			{
				name: "a reply records its author, and not the ask its payload names",
				write: historyWrite{issueOwned(asksIssue), "comment.created",
					commentPayload(askReply(seededAsk(questionAskID), firstReplyID, sessionActor("s-2"), historyCommitAt))},
				recorded: true,
				columns:  map[string]any{"item_id": firstReplyID, "author_kind": "session", "author_id": "s-2", "ask_id": nil, "session_id": nil},
			},
			{
				name:  "an answer records nothing",
				write: historyWrite{issueOwned(asksIssue), "ask.answered", askPayload(askAnswered(seededAsk(questionAskID), asksClock("10:00:00")))},
			},
			{
				name:  "a follow whose payload names no ask records nothing",
				write: historyWrite{issueOwned(asksIssue), "ask.follower_added", map[string]any{"session_id": "s-4"}},
			},
			{
				// The shadow compared the payload's ask_id with the ask's as text, and so does the
				// reader with the text the history keeps: an id in upper case names no ask in either.
				name:     "a follow whose ask id is in upper case records that text, which names no ask",
				write:    historyWrite{issueOwned(asksIssue), "ask.follower_added", followPayload(strings.ToUpper(questionAskID), "s-4")},
				recorded: true,
				columns:  map[string]any{"ask_id": strings.ToUpper(questionAskID), "session_id": "s-4"},
				filled:   true,
			},
		},
		reads: []historyReadRow{
			{"the session a follow names", func(w world) historyRead {
				id := followAsk(w, questionAskID, "s-4", true, asksClock("09:20:00"))
				return historyRead{
					event: id, change: `update ask_followers_history set session_id = 's-history' where event_id = $1`,
					cut: "2026-11-12T10:00:00Z", read: askFollowersRead, args: []any{questionAskID},
					payload: "s-1@09:00:00,s-4@09:20:00", history: "s-1@09:00:00,s-history@09:20:00",
				}
			}},
			{"the author of a reply in the thread", func(w world) historyRead {
				id := replyTo(w, seededAsk(questionAskID), firstReplyID, "comment.created", sessionActor("s-2"), asksClock("09:10:00"))
				return historyRead{
					event: id, change: `update ask_followers_history set author_id = 's-history' where event_id = $1`,
					cut: "2026-11-12T10:00:00Z", read: askFollowersRead, args: []any{questionAskID},
					payload: "s-1@09:00:00,s-2@09:10:00", history: "s-1@09:00:00,s-history@09:10:00",
				}
			}},
			{"the author of the ask's opening", func(w world) historyRead {
				var id int64
				if err := w.database.Pool.QueryRow(w.t.Context(),
					`select id from events where type = 'ask.opened' and payload->>'id' = $1`, questionAskID).Scan(&id); err != nil {
					w.t.Fatalf("read the question's opening: %v", err)
				}
				return historyRead{
					event: id, change: `update ask_followers_history set author_kind = 'user' where event_id = $1`,
					cut: "2026-11-12T10:00:00Z", read: askFollowersRead, args: []any{questionAskID},
					payload: "s-1@09:00:00", history: "",
				}
			}},
		},
		workload: askFollowersWorkload(),
		rules:    askFollowersRules(),
		shapes: map[string][]historyShapeColumn{
			"ask.opened":           askAuthorShapeColumns,
			"ask.follower_added":   askFollowShapeColumns,
			"ask.follower_removed": askFollowShapeColumns,
			"comment.created":      askAuthorShapeColumns,
			"comment.answered":     askAuthorShapeColumns,
		},
	})
}

// askShapeColumns are the typed columns the asks history takes from an ask state payload; its
// times, which to_jsonb writes in another form than the payload, are held by the frozen-oracle
// comparison instead.
var askShapeColumns = []historyShapeColumn{
	{"item_id", []string{"id"}}, {"question", []string{"question"}}, {"options", []string{"options"}},
	{"multiple", []string{"multiple"}}, {"urgency", []string{"urgency"}}, {"anchor", []string{"anchor"}},
	{"state", []string{"state"}}, {"answer", []string{"answer"}}, {"resolution", []string{"resolution"}},
	{"approval", []string{"approval"}}, {"block_id", []string{"block_id"}},
	{"block_artifact_id", []string{"block_artifact", "id"}}, {"asked_of", []string{"asked_of"}},
	{"asked_of_by", []string{"asked_of_by"}},
}

var (
	askAuthorShapeColumns = []historyShapeColumn{
		{"item_id", []string{"id"}}, {"author_kind", []string{"author", "kind"}}, {"author_id", []string{"author", "id"}},
	}
	askFollowShapeColumns = []historyShapeColumn{{"ask_id", []string{"ask_id"}}, {"session_id", []string{"session_id"}}}
)

// asksClock is a time of 2026-11-12, the day of the asks' rows, in UTC.
func asksClock(clock string) time.Time {
	at, err := time.Parse(time.RFC3339, "2026-11-12T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

// asksApproval is what an approval request on the handbook names, at its first version.
var asksApproval = model.AskApproval{
	ArtifactID: asksHandbook, Name: "handbook.md", Version: 1, RequestedVersion: 1,
	Documents: []model.AskApprovalDocument{{ArtifactID: asksHandbook, Name: "handbook.md", Version: 1, RequestedVersion: 1}},
}

// seededAsk is the ask id as its opening's payload carries it (model.Ask), opened by the session
// s-1 at 09:00: ASKS-1's question, ASKS-1's approval request, or the handbook's.
func seededAsk(id string) model.Ask {
	ask := model.Ask{ID: id, Author: sessionActor("s-1"), Kind: "question", Question: "Ship it?",
		Options: []model.AskOption{{Label: "yes"}, {Label: "no"}}, Urgency: "med", State: "open", CreatedAt: asksClock("09:00:00")}
	if id == handbookAskID {
		document := asksHandbook
		ask.ArtifactID = &document
	} else {
		issue := asksIssue
		ask.IssueKey = &issue
	}
	if id != questionAskID {
		approval := asksApproval
		ask.Kind, ask.Approval = "approval", &approval
	}
	return ask
}

func askOwner(ask model.Ask) owner {
	if ask.IssueKey != nil {
		return issueOwned(*ask.IssueKey)
	}
	return artifactOwned(*ask.ArtifactID)
}

func askPayload(ask model.Ask) model.AskEventPayload {
	return model.NewAskEventPayload(ask, model.ReferenceChanges{}, "")
}

func askAnswered(ask model.Ask, at time.Time) model.Ask {
	ask.State, ask.Answer = "answered", &model.AskAnswer{User: "alice", Selected: []string{"yes"}, At: at}
	return ask
}

func askResolved(ask model.Ask, kind string, at time.Time) model.Ask {
	ask.State, ask.Answer = "resolved", nil
	ask.Resolution = &model.AskResolution{Kind: kind, Reason: "Done.", Actor: alice, At: at}
	return ask
}

func askEdited(ask model.Ask, question string, at time.Time) model.Ask {
	edited := at.Format(time.RFC3339Nano)
	ask.Question, ask.EditedAt = question, &edited
	return ask
}

func askAskedOf(ask model.Ask, person string, at time.Time) model.Ask {
	by := "alice"
	ask.AskedOf, ask.AskedOfBy, ask.AskedOfAt = &person, &by, &at
	return ask
}

func askAnchored(ask model.Ask, quote string) model.Ask {
	ask.Anchor = &model.Anchor{ArtifactID: asksHandbook, MarkID: "m-1", Version: 1, Quote: quote}
	return ask
}

// askReply is a reply in ask's thread as its creating event carries it (model.Comment), on the
// ask's owner.
func askReply(ask model.Ask, id string, author model.Actor, at time.Time) model.Comment {
	return model.Comment{ID: id, IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID, Author: author, Body: "Shipped.",
		CreatedAt: at, AskID: &ask.ID, Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{}}
}

func followPayload(askID, session string) model.AskFollowerEventPayload {
	return model.AskFollowerEventPayload{AskID: askID, SessionID: session, By: sessionActor(session)}
}

// seedAsks writes the project ASKS, its issues ASKS-1 and ASKS-2 and its handbook at 08:00, each
// with its event, and at 09:00 ASKS-1's question and approval request (openAsk).
func seedAsks(w world) {
	w.t.Helper()
	made := asksClock("08:00:00")
	w.project(asksProject, "carol", made)
	for number, key := range []string{asksIssue, asksOtherIssue} {
		issue := newIssue(key, asksProject, number+1, "Asks", made)
		w.insertIssue(issue)
		w.issueEvent("issue.created", issue, made)
	}
	w.exec(`insert into artifacts (id, project_key, slug, name, kind, created_by, created_at)
		values ($1, $2, 'handbook', 'handbook.md', 'doc', $3, $4)`, asksHandbook, asksProject, w.encode(alice), made)
	w.event(artifactOwned(asksHandbook), "artifact.created", alice, map[string]any{"artifact_id": asksHandbook}, made)
	openAsk(w, seededAsk(questionAskID))
	openAsk(w, seededAsk(approvalAskID))
}

// openAsk writes the ask's row and its ask.opened, then the follow of its author, a session, as
// the ask's write does (asks.FollowAuthor).
func openAsk(w world, ask model.Ask) int64 {
	w.t.Helper()
	var approval any
	if ask.Approval != nil {
		approval = w.encode(ask.Approval)
	}
	w.exec(`insert into asks (id, issue_key, artifact_id, author, kind, question, options, approval, created_at)
		values ($1, $2, $3::uuid, $4, $5, $6, $7, $8, $9)`,
		ask.ID, ask.IssueKey, ask.ArtifactID, w.encode(ask.Author), ask.Kind, ask.Question, w.encode(ask.Options), approval, ask.CreatedAt)
	id := askEvent(w, "ask.opened", ask, ask.CreatedAt)
	w.exec(`insert into ask_followers (ask_id, session_id, since) values ($1, $2, $3) on conflict do nothing`, ask.ID, ask.Author.ID, ask.CreatedAt)
	return id
}

// askEvent appends an ask state event whose payload is ask as the write left it.
func askEvent(w world, kind string, ask model.Ask, at time.Time) int64 {
	w.t.Helper()
	return w.event(askOwner(ask), kind, ask.Author, askPayload(ask), at)
}

// replyTo writes a reply in ask's thread as the comment route writes it (queueCommentRow,
// queueCommentCreated): the row, its creating event (comment.created, or the comment.answered a
// delivery callback's reply is created with), then the follow of its author where that is a
// session.
func replyTo(w world, ask model.Ask, id, kind string, author model.Actor, at time.Time) int64 {
	w.t.Helper()
	reply := askReply(ask, id, author, at)
	w.exec(`insert into comments (id, issue_key, artifact_id, author, body, ask_id, created_at) values ($1, $2, $3::uuid, $4, $5, $6, $7)`,
		id, reply.IssueKey, reply.ArtifactID, w.encode(author), reply.Body, ask.ID, at.Add(time.Millisecond))
	event := w.event(askOwner(ask), kind, author, commentPayload(reply), at)
	if author.Kind == "session" {
		w.exec(`insert into ask_followers (ask_id, session_id, since) values ($1, $2, $3) on conflict do nothing`, ask.ID, author.ID, at)
	}
	return event
}

// handBack is handBackApprovalAsk (api/reviews.go): the row names the thread's newest reply, then
// ask.handed_back with the ask as the hand-back left it.
func handBack(w world, ask model.Ask, reply string, at time.Time) int64 {
	w.t.Helper()
	w.exec(`update asks set handed_back_reply_id = $2 where id = $1`, ask.ID, reply)
	return askEvent(w, "ask.handed_back", ask, at)
}

// followAsk is a follow or an unfollow of ASKS-1's ask by a session: its row written or removed,
// then ask.follower_added or ask.follower_removed.
func followAsk(w world, askID, session string, follows bool, at time.Time) int64 {
	w.t.Helper()
	kind := "ask.follower_removed"
	if follows {
		kind = "ask.follower_added"
		w.exec(`insert into ask_followers (ask_id, session_id, since) values ($1, $2, $3) on conflict do nothing`, askID, session, at)
	} else {
		w.exec(`delete from ask_followers where ask_id = $1 and session_id = $2`, askID, session)
	}
	return w.event(issueOwned(asksIssue), kind, sessionActor(session), followPayload(askID, session), at)
}

// receiveReply is the delivery receipt of a reply's mention (comment.delivery), which names the
// reply as comment_id and is no event of either history.
func receiveReply(w world, reply string, at time.Time) {
	w.t.Helper()
	askID, session := questionAskID, "s-3"
	w.event(issueOwned(asksIssue), "comment.delivery", sessionActor("s-2"), model.CommentDeliveryEventPayload{
		CommentID: reply, AskID: &askID, Target: "session:s-3", Attempt: 1, Delivery: "btw", SessionID: &session, State: "sent",
	}, at)
}

func asking(kind string, ask model.Ask, clock string) historyStep {
	return func(w world) { askEvent(w, kind, ask, asksClock(clock)) }
}

func replying(ask model.Ask, id, kind string, author model.Actor, clock string) historyStep {
	return func(w world) { replyTo(w, ask, id, kind, author, asksClock(clock)) }
}

func handingBack(ask model.Ask, reply, clock string) historyStep {
	return func(w world) { handBack(w, ask, reply, asksClock(clock)) }
}

func following(askID, session string, follows bool, clock string) historyStep {
	return func(w world) { followAsk(w, askID, session, follows, asksClock(clock)) }
}

func receiving(reply, clock string) historyStep {
	return func(w world) { receiveReply(w, reply, asksClock(clock)) }
}

func askPin(clock, read, id string, want any) historyPin {
	return historyPin{cut: "2026-11-12T" + clock + "Z", read: read, args: []any{id}, want: want}
}

func askAt(clock, column, id string, want any) historyPin {
	return askPin(clock, `select `+column+` from asks where id = $1`, id, want)
}

// askFollowersRead answers an ask's followers as session@since, in session order.
const askFollowersRead = `select coalesce(string_agg(session_id || '@' || to_char(since at time zone 'UTC', 'HH24:MI:SS'), ',' order by session_id), '')
	from ask_followers where ask_id = $1`

func followersAt(clock, id string, want any) historyPin {
	return askPin(clock, askFollowersRead, id, want)
}

// requireAskHistoryRows fails w's test unless history holds want rows of the events that where
// selects (alias e).
func requireAskHistoryRows(w world, history, what, where string, want int) {
	w.t.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.t.Context(),
		`select count(*) from public.`+history+` h join public.events e on e.id = h.event_id where `+where).Scan(&count); err != nil {
		w.t.Fatalf("count the %s rows of %s: %v", history, what, err)
	}
	if count != want {
		w.t.Errorf("%s holds %d rows of %s, want %d", history, count, what, want)
	}
}

// No stored payload makes the asks history's trigger or its fill raise: an ask event whose payload
// holds values its columns' types cannot read, or a time read off the clock, commits, appended
// twice in one transaction so that the trigger's plan is used again on one connection, and each
// history row holds those columns null and the others the payload's; the fill over the same
// events writes the same rows.
func TestAnAskPayloadNoCastReadsCommitsAndFills(t *testing.T) {
	w := newWorld(t)
	seedAsks(w)
	ctx := t.Context()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	payload := map[string]any{
		"id": questionAskID, "question": "Ship it?", "multiple": "maybe", "edited_at": "not yet",
		"block_artifact": map[string]any{"id": "handbook"}, "asked_of_at": "tomorrow 10:00",
	}
	ids := []int64{
		w.eventThrough(tx, issueOwned(asksIssue), "ask.edited", alice, payload, asksClock("10:00:00")),
		w.eventThrough(tx, issueOwned(asksIssue), "ask.edited", alice, payload, asksClock("10:00:00")),
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the ask's edits: %v", err)
	}
	entity := historyEntities["asks"]
	fill, err := store.MigrationText(entity.version(historyFillsBlock))
	if err != nil {
		t.Fatalf("read the asks history's fill: %v", err)
	}
	triggered := map[int64]map[string]any{}
	for _, id := range ids {
		triggered[id] = historyRow(t, w.database.Pool, entity, id)
		w.exec(`delete from asks_history where event_id = $1`, id)
	}
	w.exec(fill)
	for _, id := range ids {
		filled := historyRow(t, w.database.Pool, entity, id)
		if !reflect.DeepEqual(filled, triggered[id]) {
			t.Errorf("the fill writes %v of event %d, the trigger %v", filled, id, triggered[id])
		}
		for column, want := range map[string]any{"question": "Ship it?", "multiple": nil, "edited_at": nil, "block_artifact_id": nil, "asked_of_at": nil} {
			if got := asText(filled[column]); got != want {
				t.Errorf("the history row of event %d holds %s %s, want %s", id, column, shown(got), shown(want))
			}
		}
	}
}

// asksWorkload are the design's workload rows that apply to asks: 5, 6, 7, 8 and 11, and 1's order
// of commits.
func asksWorkload() []historyWorkloadRow {
	question, approval, handbook := seededAsk(questionAskID), seededAsk(approvalAskID), seededAsk(handbookAskID)
	answeredApproval := askAnswered(approval, asksClock("10:02:00"))
	editedApproval := askEdited(answeredApproval, "Ship it now?", asksClock("10:03:00"))
	handedBack := editedApproval
	handedBack.State, handedBack.Answer = "open", nil
	askedOf := askAskedOf(handedBack, "bob", asksClock("10:06:00"))
	anchored := askAnchored(askedOf, "the plan")
	answeredQuestion := askAnswered(question, asksClock("10:00:00"))
	editedQuestion := askEdited(question, "Ship it today?", asksClock("10:10:00"))
	replyOf := func(id string) string {
		return `e.type in ('comment.created', 'comment.answered') and e.payload->>'id' = '` + id + `'`
	}
	return []historyWorkloadRow{
		{
			// Row 5: the replies and the receipt write no asks row, and the hand-back names the
			// thread's last reply before it, by event id.
			name: "replies and a delivery receipt in an approval request's thread around its hand-back",
			steps: []historyStep{
				seedAsks,
				replying(approval, firstReplyID, "comment.created", sessionActor("s-2"), "09:10:00"),
				replying(approval, secondReplyID, "comment.answered", sessionActor("s-3"), "09:20:00"),
				receiving(firstReplyID, "09:21:00"),
				handingBack(approval, secondReplyID, "09:30:00"),
				replying(approval, thirdReplyID, "comment.created", sessionActor("s-2"), "09:40:00"),
			},
			pins: []historyPin{
				askAt("09:25:00", "handed_back_reply_id::text", approvalAskID, nil),
				askAt("09:30:00", "handed_back_reply_id::text", approvalAskID, secondReplyID),
				askAt("09:45:00", "handed_back_reply_id::text", approvalAskID, secondReplyID),
			},
			check: func(w world) {
				requireAskHistoryRows(w, "asks_history", "the delivery receipt", `e.type = 'comment.delivery'`, 0)
				requireAskHistoryRows(w, "asks_history", "the thread's replies", `e.type in ('comment.created', 'comment.answered')`, 3)
			},
		},
		{
			// Row 5: the comment route queues comment.created before the follow it writes.
			name:  "a reply whose comment.created comes before its follower row",
			steps: []historyStep{seedAsks, replying(question, firstReplyID, "comment.created", sessionActor("s-2"), "09:10:00")},
			pins:  []historyPin{askAt("09:15:00", "state", questionAskID, "open"), askAt("09:15:00", "question", questionAskID, "Ship it?")},
			check: func(w world) {
				requireAskHistoryRows(w, "asks_history", "the reply", replyOf(firstReplyID), 1)
			},
		},
		{
			// Row 6: every type of the when list, and the two undated writes of an ask, which append
			// no event: the restore of a decided ask's wording and the backfill of an anchor's block.
			name: "an event of each type of the when list, and the undated writes",
			steps: []historyStep{
				seedAsks,
				replying(approval, firstReplyID, "comment.created", sessionActor("s-2"), "10:01:00"),
				asking("ask.answered", answeredApproval, "10:02:00"),
				asking("ask.edited", editedApproval, "10:03:00"),
				replying(approval, secondReplyID, "comment.answered", sessionActor("s-3"), "10:04:00"),
				handingBack(handedBack, secondReplyID, "10:05:00"),
				asking("ask.asked_of", askedOf, "10:06:00"),
				asking("ask.anchor_refreshed", anchored, "10:07:00"),
				func(w world) {
					w.exec(`update asks set question = 'Ship it?', options = '[{"label":"yes"},{"label":"no"}]' where id = $1`, approvalAskID)
				},
				func(w world) {
					w.exec(`update asks set anchor = $2 where id = $1`, approvalAskID,
						`{"artifact_id":"`+asksHandbook+`","block_id":"b-1","mark_id":"m-1","version":1,"quote":"the plan","orphaned":false}`)
				},
				asking("ask.resolved", askResolved(anchored, "withdrawn", asksClock("10:08:00")), "10:08:00"),
			},
			straddle: 6,
			pins: []historyPin{
				askAt("10:02:00", "state", approvalAskID, "answered"),
				askAt("10:03:00", "question", approvalAskID, "Ship it now?"),
				askAt("10:05:00", "handed_back_reply_id::text", approvalAskID, secondReplyID),
				askAt("10:06:00", "asked_of", approvalAskID, "bob"),
				askAt("10:07:00", "anchor->>'block_id'", approvalAskID, nil),
				askAt("10:07:00", "anchor->>'quote'", approvalAskID, "the plan"),
				askAt("10:08:00", "resolution->>'kind'", approvalAskID, "withdrawn"),
				askAt("10:08:00", "question", approvalAskID, "Ship it now?"),
			},
		},
		{
			// Row 7: written after the trigger, each write is the release before's, the row and its
			// event, which writes no history row; the trigger alone records it.
			name: "an answer and a resolution as the release before writes them",
			steps: []historyStep{
				seedAsks,
				func(w world) {
					w.exec(`update asks set state = 'answered', answer = $2 where id = $1`, questionAskID, w.encode(answeredQuestion.Answer))
					askEvent(w, "ask.answered", answeredQuestion, asksClock("10:00:00"))
				},
				func(w world) {
					resolved := askResolved(answeredQuestion, "answered_elsewhere", asksClock("11:00:00"))
					w.exec(`update asks set state = 'resolved', answer = null, resolution = $2 where id = $1`, questionAskID, w.encode(resolved.Resolution))
					askEvent(w, "ask.resolved", resolved, asksClock("11:00:00"))
				},
			},
			pins: []historyPin{
				askAt("09:59:59", "state", questionAskID, "open"),
				askAt("10:30:00", "state", questionAskID, "answered"), askAt("10:30:00", "answer->>'user'", questionAskID, "alice"),
				askAt("11:00:00", "state", questionAskID, "resolved"), askAt("11:00:00", "resolution->>'kind'", questionAskID, "answered_elsewhere"),
			},
		},
		{
			// Row 8: one transaction start, two events, the second written after the trigger in the
			// straddling run.
			name: "two events of one ask at one created_at",
			steps: []historyStep{
				seedAsks,
				asking("ask.edited", askEdited(question, "Ship it today?", asksClock("10:00:00")), "10:00:00"),
				asking("ask.answered", askAnswered(askEdited(question, "Ship it today?", asksClock("10:00:00")), asksClock("10:00:00")), "10:00:00"),
			},
			straddle: 2,
			pins: []historyPin{
				askAt("09:59:59", "state", questionAskID, "open"),
				askAt("10:00:00", "state", questionAskID, "answered"), askAt("10:00:00", "question", questionAskID, "Ship it today?"),
			},
			check: func(w world) {
				requireAskHistoryRows(w, "asks_history", "the two events at 10:00",
					`e.payload->>'id' = '`+questionAskID+`' and e.created_at = '2026-11-12T10:00:00Z'`, 2)
			},
		},
		{
			// Row 1's order of commits: the answer that began at 10:30 commits first, the edit that
			// began at 10:10 second, so from 10:10 on the newest state by event id is the edit's.
			name: "an answer that began later and committed first, then an edit",
			steps: []historyStep{
				seedAsks,
				asking("ask.answered", answeredQuestion, "10:30:00"),
				asking("ask.edited", editedQuestion, "10:10:00"),
			},
			straddle: 2,
			pins: []historyPin{
				askAt("10:05:00", "question", questionAskID, "Ship it?"),
				askAt("10:20:00", "question", questionAskID, "Ship it today?"),
				askAt("10:40:00", "state", questionAskID, "open"),
				askAt("11:00:00", "question", questionAskID, "Ship it today?"),
			},
		},
		{
			// The hand-back's reply is the thread's last by event id before the hand-back: a reply
			// that began before the hand-back and committed after it is not the one it names.
			name: "a reply that began before the hand-back and committed after it",
			steps: []historyStep{
				seedAsks,
				replying(approval, firstReplyID, "comment.created", sessionActor("s-2"), "09:10:00"),
				handingBack(approval, firstReplyID, "09:30:00"),
				replying(approval, secondReplyID, "comment.created", sessionActor("s-3"), "09:25:00"),
			},
			straddle: 3,
			pins: []historyPin{
				askAt("09:29:00", "handed_back_reply_id::text", approvalAskID, nil),
				askAt("09:30:00", "handed_back_reply_id::text", approvalAskID, firstReplyID),
				askAt("10:00:00", "handed_back_reply_id::text", approvalAskID, firstReplyID),
			},
		},
		{
			// At a cut after two hand-backs, the newest by event id names the reply before it.
			name: "two hand-backs of one approval request",
			steps: []historyStep{
				seedAsks,
				replying(approval, firstReplyID, "comment.created", sessionActor("s-2"), "09:10:00"),
				handingBack(approval, firstReplyID, "09:30:00"),
				replying(approval, secondReplyID, "comment.created", sessionActor("s-3"), "09:40:00"),
				handingBack(approval, secondReplyID, "09:50:00"),
			},
			pins: []historyPin{
				askAt("09:45:00", "handed_back_reply_id::text", approvalAskID, firstReplyID),
				askAt("10:00:00", "handed_back_reply_id::text", approvalAskID, secondReplyID),
			},
		},
		{
			// The reply read holds no cut: a reply whose transaction began after the hand-back's and
			// appended its event first is the one the hand-back names, at a cut between the two
			// starts too.
			name: "a reply that began after the hand-back and appended its event first",
			steps: []historyStep{
				seedAsks,
				replying(approval, firstReplyID, "comment.created", sessionActor("s-2"), "10:05:00"),
				handingBack(approval, firstReplyID, "10:00:00"),
			},
			pins: []historyPin{
				askAt("09:59:00", "handed_back_reply_id::text", approvalAskID, nil),
				askAt("10:02:00", "handed_back_reply_id::text", approvalAskID, firstReplyID),
			},
		},
		{
			// Row 11: comment.created is the issue's on an issue's ask and the document's own on a
			// project document's ask; the asks read both, by the reply's id.
			name: "replies on an issue's approval request and on a project document's",
			steps: []historyStep{
				seedAsks,
				func(w world) { openAsk(w, handbook) },
				replying(approval, firstReplyID, "comment.created", sessionActor("s-2"), "10:00:00"),
				replying(handbook, handbookReplyID, "comment.created", sessionActor("s-2"), "10:00:01"),
				handingBack(approval, firstReplyID, "10:30:00"),
				handingBack(handbook, handbookReplyID, "10:30:01"),
			},
			pins: []historyPin{
				askAt("10:31:00", "handed_back_reply_id::text", approvalAskID, firstReplyID),
				askAt("10:31:00", "handed_back_reply_id::text", handbookAskID, handbookReplyID),
				askAt("10:30:00", "handed_back_reply_id::text", handbookAskID, nil),
			},
			check: func(w world) {
				requireAskHistoryRows(w, "asks_history", "the issue's reply", `e.issue_key = '`+asksIssue+`' and `+replyOf(firstReplyID), 1)
				requireAskHistoryRows(w, "asks_history", "the document's reply", `e.artifact_id = '`+asksHandbook+`' and `+replyOf(handbookReplyID), 1)
			},
		},
	}
}

// asksRules are the rules of the asks shadow that read a source other than the events, each source
// set after the fill, where the history reader still reads it live.
func asksRules() []historyRuleRow {
	nothing := func(world) {}
	seedResolvedWithAnswer := func(w world) {
		seedAsks(w)
		resolved := askAnswered(seededAsk(questionAskID), asksClock("09:30:00"))
		resolved.State = "resolved"
		resolved.Resolution = &model.AskResolution{Kind: "withdrawn", Reason: "Done.", Actor: alice, At: asksClock("10:00:00")}
		askEvent(w, "ask.resolved", resolved, asksClock("10:00:00"))
	}
	seedHandedBack := func(w world) {
		seedAsks(w)
		approval := seededAsk(approvalAskID)
		replyTo(w, approval, firstReplyID, "comment.created", sessionActor("s-2"), asksClock("09:10:00"))
		handBack(w, approval, firstReplyID, asksClock("09:30:00"))
	}
	return []historyRuleRow{
		{
			name: "an ask removed since is in no shadow",
			seed: seedAsks, cut: "2026-11-12T10:00:00Z",
			read: `select count(*)::text from asks where id = $1`, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "kept", vary: nothing, want: "1"},
				{name: "removed", vary: func(w world) { w.exec(`delete from asks where id = $1`, questionAskID) }, want: "0"},
			},
		},
		{
			name: "every column no write changes after the insert is the row's",
			seed: seedAsks, cut: "2026-11-12T10:00:00Z",
			read: `select concat_ws('|', coalesce(issue_key, '-'), author->>'id', to_char(created_at at time zone 'UTC', 'HH24:MI:SS'),
					coalesce(artifact_id::text, '-'), kind, coalesce(written_version::text, '-'))
				from asks where id = $1`,
			args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "ASKS-1|s-1|09:00:00|-|question|-"},
				{name: "changed with no event", vary: func(w world) {
					w.exec(`update asks set issue_key = null, artifact_id = $2, author = '{"kind":"session","id":"s-9"}',
						created_at = '2026-11-12T08:30:00Z', written_version = 7 where id = $1`, questionAskID, asksHandbook)
				}, want: "-|s-9|08:30:00|" + asksHandbook + "|question|7"},
				{name: "moved to another issue with no event", vary: func(w world) {
					w.exec(`update asks set issue_key = $2 where id = $1`, questionAskID, asksOtherIssue)
				}, want: "ASKS-2|s-1|09:00:00|-|question|-"},
				{name: "made an approval request with no event", vary: func(w world) {
					w.exec(`update asks set kind = 'approval', approval = $2 where id = $1`, questionAskID, w.encode(asksApproval))
				}, want: "ASKS-1|s-1|09:00:00|-|approval|-"},
			},
		},
		{
			name: "the answer is the payload's unless the row names its node and the ask is not answered",
			seed: seedResolvedWithAnswer, cut: "2026-11-12T10:30:00Z",
			read: `select answer->>'user' from asks where id = $1`, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "the row names no node", vary: nothing, want: "alice"},
				{name: "the row names its node", vary: func(w world) {
					w.exec(`update asks set node_kind = 'ask' where id = $1`, questionAskID)
				}, want: nil},
			},
		},
		{
			name: "the resolution is the payload's unless the row names its node and the ask is not resolved",
			seed: func(w world) {
				seedAsks(w)
				answered := askAnswered(seededAsk(questionAskID), asksClock("10:00:00"))
				answered.Resolution = &model.AskResolution{Kind: "withdrawn", Reason: "Reopened.", Actor: alice, At: asksClock("09:30:00")}
				askEvent(w, "ask.answered", answered, asksClock("10:00:00"))
			},
			cut:  "2026-11-12T10:30:00Z",
			read: `select resolution->>'kind' from asks where id = $1`, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "the row names no node", vary: nothing, want: "withdrawn"},
				{name: "the row names its node", vary: func(w world) {
					w.exec(`update asks set node_kind = 'ask' where id = $1`, questionAskID)
				}, want: nil},
			},
		},
		{
			name: "block_artifact_id is the row's where the payload carries no block_artifact",
			seed: seedAsks, cut: "2026-11-12T10:00:00Z",
			read: `select block_artifact_id::text from asks where id = $1`, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "the row names none", vary: nothing, want: nil},
				{name: "the row names the handbook", vary: func(w world) {
					w.exec(`update asks set block_artifact_id = $2 where id = $1`, questionAskID, asksHandbook)
				}, want: asksHandbook},
			},
		},
		{
			name: "block_artifact_id is the payload's where it carries a block_artifact, whatever the row names",
			seed: func(w world) {
				seedAsks(w)
				ask := seededAsk(questionAskID)
				w.event(askOwner(ask), "ask.edited", ask.Author, map[string]any{"id": questionAskID, "question": "Ship it?",
					"block_artifact": map[string]any{"id": movedBlockDocument}}, asksClock("09:30:00"))
			},
			cut:  "2026-11-12T10:00:00Z",
			read: `select block_artifact_id::text from asks where id = $1`, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "the row names none", vary: nothing, want: movedBlockDocument},
				{name: "the row names the handbook", vary: func(w world) {
					w.exec(`update asks set block_artifact_id = $2 where id = $1`, questionAskID, asksHandbook)
				}, want: movedBlockDocument},
			},
		},
		{
			name: "the hand-back reply is read only of an approval request",
			seed: seedHandedBack, cut: "2026-11-12T10:00:00Z",
			read: `select handed_back_reply_id::text from asks where id = $1`, args: []any{approvalAskID},
			variants: []historyRuleVariant{
				{name: "an approval request", vary: nothing, want: firstReplyID},
				{name: "a question", vary: func(w world) {
					w.exec(`update asks set kind = 'question', approval = null, handed_back_reply_id = null where id = $1`, approvalAskID)
				}, want: nil},
			},
		},
		{
			name: "the hand-back reply is a reply of the ask's thread",
			seed: seedHandedBack, cut: "2026-11-12T10:00:00Z",
			read: `select handed_back_reply_id::text from asks where id = $1`, args: []any{approvalAskID},
			variants: []historyRuleVariant{
				{name: "in the thread", vary: nothing, want: firstReplyID},
				{name: "out of the thread", vary: func(w world) {
					w.exec(`update comments set ask_id = null where id = $1`, firstReplyID)
				}, want: nil},
			},
		},
		{
			name: "node_kind and node_address name no node",
			seed: seedAsks, cut: "2026-11-12T10:00:00Z",
			read: `select concat_ws('|', coalesce(node_kind, '-'), coalesce(node_address, '-')) from asks where id = $1`,
			args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "the row names none", vary: nothing, want: "-|-"},
				{name: "the row names its node", vary: func(w world) {
					w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
						values ('ask', $1, 'ask', 'project', 'live', $2, $3, 0)`, questionAskID, asksClock("09:00:00"), w.encode(alice))
					w.exec(`update asks set node_kind = 'ask', node_address = $1 where id = $1`, questionAskID)
				}, want: "-|-"},
			},
		},
	}
}

// askFollowersWorkload are the design's workload rows that apply to an ask's followers: 5, 6, 7, 8
// and 11, and 1's order of commits.
func askFollowersWorkload() []historyWorkloadRow {
	question, handbook := seededAsk(questionAskID), seededAsk(handbookAskID)
	return []historyWorkloadRow{
		{
			// Row 5: a session's reply follows from its creating event; a person's follows not, and
			// the receipt is no follow.
			name: "replies and a delivery receipt in a question's thread",
			steps: []historyStep{
				seedAsks,
				replying(question, firstReplyID, "comment.created", sessionActor("s-2"), "09:10:00"),
				replying(question, secondReplyID, "comment.answered", sessionActor("s-3"), "09:20:00"),
				receiving(firstReplyID, "09:21:00"),
				replying(question, thirdReplyID, "comment.created", alice, "09:30:00"),
			},
			pins: []historyPin{
				followersAt("09:15:00", questionAskID, "s-1@09:00:00,s-2@09:10:00"),
				followersAt("09:35:00", questionAskID, "s-1@09:00:00,s-2@09:10:00,s-3@09:20:00"),
			},
			check: func(w world) {
				requireAskHistoryRows(w, "ask_followers_history", "the delivery receipt", `e.type = 'comment.delivery'`, 0)
				requireAskHistoryRows(w, "ask_followers_history", "the thread's replies", `e.type in ('comment.created', 'comment.answered')`, 3)
			},
		},
		{
			// Row 5: the comment route queues comment.created before the follower row it writes.
			name:  "a reply whose comment.created comes before its follower row",
			steps: []historyStep{seedAsks, replying(question, firstReplyID, "comment.created", sessionActor("s-2"), "09:10:00")},
			pins: []historyPin{
				followersAt("09:09:59", questionAskID, "s-1@09:00:00"),
				followersAt("09:10:00", questionAskID, "s-1@09:00:00,s-2@09:10:00"),
			},
		},
		{
			// The followers group a session's follows: one row of a session that follows by its
			// opening, its replies and a follow, and its unfollow ends all three.
			name: "a session that opens, replies and follows is one follower",
			steps: []historyStep{
				seedAsks,
				replying(question, firstReplyID, "comment.created", sessionActor("s-1"), "09:10:00"),
				following(questionAskID, "s-1", true, "09:20:00"),
				following(questionAskID, "s-1", false, "09:30:00"),
				replying(question, secondReplyID, "comment.created", sessionActor("s-1"), "09:40:00"),
			},
			pins: []historyPin{
				followersAt("09:20:00", questionAskID, "s-1@09:00:00"),
				followersAt("09:30:00", questionAskID, ""),
				followersAt("09:40:00", questionAskID, "s-1@09:40:00"),
			},
		},
		{
			// Row 6: every type of the when list; an unfollow ends a follow, and a later follow
			// starts again.
			name: "an event of each type of the when list",
			steps: []historyStep{
				seedAsks,
				following(questionAskID, "s-4", true, "10:00:00"),
				replying(question, firstReplyID, "comment.created", sessionActor("s-2"), "10:01:00"),
				replying(question, secondReplyID, "comment.answered", sessionActor("s-3"), "10:02:00"),
				following(questionAskID, "s-4", false, "10:03:00"),
				following(questionAskID, "s-4", true, "10:04:00"),
			},
			pins: []historyPin{
				followersAt("10:00:00", questionAskID, "s-1@09:00:00,s-4@10:00:00"),
				followersAt("10:03:00", questionAskID, "s-1@09:00:00,s-2@10:01:00,s-3@10:02:00"),
				followersAt("10:04:00", questionAskID, "s-1@09:00:00,s-2@10:01:00,s-3@10:02:00,s-4@10:04:00"),
			},
		},
		{
			// Row 7: written after the trigger, each write is the release before's, its row and its
			// event, which writes no history row; the trigger alone records it.
			name: "a follow and an unfollow as the release before writes them",
			steps: []historyStep{
				seedAsks,
				following(questionAskID, "s-4", true, "10:00:00"),
				following(questionAskID, "s-4", false, "11:00:00"),
			},
			pins: []historyPin{
				followersAt("10:30:00", questionAskID, "s-1@09:00:00,s-4@10:00:00"),
				followersAt("11:00:00", questionAskID, "s-1@09:00:00"),
			},
		},
		{
			// Row 8: one transaction start, a follow and an unfollow, the second written after the
			// trigger in the straddling run.
			name: "a follow and an unfollow at one created_at",
			steps: []historyStep{
				seedAsks,
				following(questionAskID, "s-4", true, "10:00:00"),
				following(questionAskID, "s-4", false, "10:00:00"),
			},
			straddle: 2,
			pins:     []historyPin{followersAt("10:00:00", questionAskID, "s-1@09:00:00")},
			check: func(w world) {
				requireAskHistoryRows(w, "ask_followers_history", "the two events at 10:00",
					`e.payload->>'session_id' = 's-4' and e.created_at = '2026-11-12T10:00:00Z'`, 2)
			},
		},
		{
			// Row 1's order of commits: the unfollow that began at 10:30 commits first, the follow
			// that began at 10:10 second, so the follow is the session's last word by event id.
			name: "an unfollow that began later and committed first, then a follow",
			steps: []historyStep{
				seedAsks,
				following(questionAskID, "s-4", false, "10:30:00"),
				following(questionAskID, "s-4", true, "10:10:00"),
			},
			straddle: 2,
			pins: []historyPin{
				followersAt("10:20:00", questionAskID, "s-1@09:00:00,s-4@10:10:00"),
				followersAt("11:00:00", questionAskID, "s-1@09:00:00,s-4@10:10:00"),
			},
		},
		{
			// Row 11: comment.created is the issue's on an issue's ask and the document's own on a
			// project document's ask; the followers read both, by the reply's id.
			name: "replies on an issue's question and on a project document's approval request",
			steps: []historyStep{
				seedAsks,
				func(w world) { openAsk(w, handbook) },
				replying(question, firstReplyID, "comment.created", sessionActor("s-2"), "10:00:00"),
				replying(handbook, handbookReplyID, "comment.created", sessionActor("s-3"), "10:00:01"),
			},
			pins: []historyPin{
				followersAt("10:01:00", questionAskID, "s-1@09:00:00,s-2@10:00:00"),
				followersAt("10:01:00", handbookAskID, "s-1@09:00:00,s-3@10:00:01"),
			},
			check: func(w world) {
				requireAskHistoryRows(w, "ask_followers_history", "the issue's reply",
					`e.issue_key = '`+asksIssue+`' and e.type = 'comment.created' and e.payload->>'id' = '`+firstReplyID+`'`, 1)
				requireAskHistoryRows(w, "ask_followers_history", "the document's reply",
					`e.artifact_id = '`+asksHandbook+`' and e.type = 'comment.created' and e.payload->>'id' = '`+handbookReplyID+`'`, 1)
			},
		},
	}
}

// askFollowersRules are the rules of the ask_followers shadow that read a source other than the
// events, each source set after the fill, where the history reader still reads it live.
func askFollowersRules() []historyRuleRow {
	nothing := func(world) {}
	return []historyRuleRow{
		{
			name: "an ask removed since has no follower in the shadow",
			seed: func(w world) {
				seedAsks(w)
				followAsk(w, questionAskID, "s-4", true, asksClock("09:20:00"))
			},
			cut:  "2026-11-12T10:00:00Z",
			read: `select count(*)::text from ask_followers where ask_id = $1`, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "kept", vary: nothing, want: "2"},
				{name: "removed", vary: func(w world) { w.exec(`delete from asks where id = $1`, questionAskID) }, want: "0"},
			},
		},
		{
			name: "a reply follows only in the ask's thread",
			seed: func(w world) {
				seedAsks(w)
				replyTo(w, seededAsk(questionAskID), firstReplyID, "comment.created", sessionActor("s-2"), asksClock("09:10:00"))
			},
			cut:  "2026-11-12T10:00:00Z",
			read: askFollowersRead, args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "in the thread", vary: nothing, want: "s-1@09:00:00,s-2@09:10:00"},
				{name: "out of the thread", vary: func(w world) {
					w.exec(`update comments set ask_id = null where id = $1`, firstReplyID)
				}, want: "s-1@09:00:00"},
			},
		},
		{
			name: "the present follower rows and their nodes change nothing",
			seed: seedAsks, cut: "2026-11-12T10:00:00Z",
			read: `select coalesce(string_agg(session_id || '|' || coalesce(node_kind, '-') || '|' || coalesce(node_address, '-'), ',' order by session_id), '')
				from ask_followers where ask_id = $1`,
			args: []any{questionAskID},
			variants: []historyRuleVariant{
				{name: "as written", vary: nothing, want: "s-1|-|-"},
				{name: "rewritten with no event", vary: func(w world) {
					w.exec(`delete from ask_followers where ask_id = $1`, questionAskID)
					w.exec(`insert into ask_followers (ask_id, session_id, since, node_kind) values ($1, 's-8', $2, 'follower')`,
						questionAskID, asksClock("09:30:00"))
				}, want: "s-1|-|-"},
			},
		},
	}
}
