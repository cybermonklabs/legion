package api

import (
	"bytes"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The thread pages' additions of dispatch://INFRA-6935 (S1 to S8): one test per parameter, each
// with the page the request without it answers, which the additions leave as it was.

// filteredPage is one page of an issue's thread route read with query whole, its order included.
func filteredPage(t *testing.T, h http.Handler, target, query string) threadPageJSON {
	t.Helper()
	response := listRead(t, h, target+"?"+query, listReadOptions{})
	return decodeThreadPage(t, response.Body.Bytes(), response.Code, target+"?"+query)
}

// requireFilteredIDs walks the pages of target under query, limit threads a page, from the first
// page to the last by each page's before, and holds them to want in order and each page's
// remaining to the threads after it.
func requireFilteredIDs(t *testing.T, h http.Handler, target, route, query string, limit int, want ...string) {
	t.Helper()
	before := ""
	for start := 0; ; {
		page := filteredPage(t, h, target, query+"&limit="+strconv.Itoa(limit)+before)
		end := min(start+limit, len(want))
		if ids := pageIDs(route, page); !slices.Equal(ids, want[start:end]) || page.Remaining != len(want)-end {
			t.Fatalf("%s?%s%s: ids %v remaining %d; want %v remaining %d", target, query, before, ids, page.Remaining, want[start:end], len(want)-end)
		}
		if end == len(want) {
			if page.Before != nil {
				t.Fatalf("%s?%s: the last page's before = %q, want null", target, query, *page.Before)
			}
			return
		}
		if page.Before == nil {
			t.Fatalf("%s?%s: no cursor for the next page", target, query)
		}
		before = "&before=" + url.QueryEscape(*page.Before)
		start = end
	}
}

// pageRowsByID is a page's rows by their thread's id.
func pageRowsByID(route string, page threadPageJSON) map[string]map[string]any {
	rows := make(map[string]map[string]any, len(page.Threads))
	for _, row := range page.Threads {
		rows[pageThreadID(route, row)] = row
	}
	return rows
}

// seedTextMessage writes one issue message with body, dated fixtureTime(n), as seedPageMessage
// writes it; the messages_search trigger keeps its search vector.
func seedTextMessage(t *testing.T, db *store.Store, key string, author model.Actor, parent *string, body string, n int) string {
	t.Helper()
	var id string
	if err := db.Pool.QueryRow(t.Context(), `insert into messages (issue_key, author, body, in_reply_to, created_at)
  values ($1, $2, $3, $4, $5) returning id::text`, key, author, body, parent, fixtureTime(n)).Scan(&id); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	return id
}

// S1: ?q= keeps each thread one of whose entries holds the words, whichever entry it is - a root,
// a reply at any depth, an ask's question, options or answer, or a comment of the ask - pages it
// by before and counts it in remaining. A kept thread's row is the row the page without q answers
// it, and the page without q holds every thread as it did. The words are read as a person writes
// them: the phrase and OR forms, and a word full-text search drops matches nothing.
func TestThreadPageSearchKeepsEachThreadAnEntryOfWhichHoldsTheWords(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "SRCH", "Searching thread pages", "A spec")
	requireSearch := func(t *testing.T, target, route string, all []string, searches map[string][]string) {
		t.Helper()
		requireFilteredIDs(t, h, target, route, "order=activity", 1, all...)
		rows := pageRowsByID(route, filteredPage(t, h, target, "order=activity&limit=100"))
		for q, want := range searches {
			query := "order=activity&q=" + url.QueryEscape(q)
			requireFilteredIDs(t, h, target, route, query, 1, want...)
			for id, row := range pageRowsByID(route, filteredPage(t, h, target, query+"&limit=100")) {
				if !reflect.DeepEqual(row, rows[id]) {
					t.Errorf("%s?%s: the row of %s differs from the page without q\n got: %#v\nwant: %#v", target, query, id, row, rows[id])
				}
			}
		}
	}

	t.Run("comments", func(t *testing.T) {
		write := func(body, parent string, n int) string {
			input := map[string]any{"body": body}
			if parent != "" {
				input["reply_to"] = parent
			}
			id := createThreadComment(t, h, issue.Key, input, "alice").ID
			timeFixtureEntry(t, db, "comments", id, n)
			return id
		}
		inRoot := write("The lighthouse keeper writes the log.", "", 1)
		inReply := write("A note on the harbour wall.", "", 2)
		write("The lighthouses stand on the rocks.", inReply, 7)
		neither := write("A note on the tide tables.", "", 3)
		write("Another note on the tides.", neither, 5)
		phrase := write("The keeper of the light house.", "", 6)
		requireSearch(t, commentListOf(issue.Key), "comments", []string{inReply, phrase, neither, inRoot}, map[string][]string{
			"lighthouse":         {inReply, inRoot},
			`"light house"`:      {phrase},
			"lighthouse OR tide": {inReply, neither, inRoot},
			"the":                {},
		})
	})

	t.Run("messages", func(t *testing.T) {
		person := model.Actor{Kind: "user", ID: "alice"}
		agent := model.Actor{Kind: "session", ID: authorSession()}
		inRoot := seedTextMessage(t, db, issue.Key, person, nil, "The lighthouse keeper writes the log.", 1)
		deep := seedTextMessage(t, db, issue.Key, person, nil, "A note on the harbour wall.", 2)
		child := seedTextMessage(t, db, issue.Key, agent, &deep, "Seen.", 3)
		seedTextMessage(t, db, issue.Key, person, &child, "The lighthouses stand on the rocks.", 7)
		neither := seedTextMessage(t, db, issue.Key, person, nil, "A note on the tide tables.", 4)
		seedTextMessage(t, db, issue.Key, agent, &neither, "Noted.", 5)
		requireSearch(t, "/api/v1/issues/"+issue.Key+"/messages", "messages", []string{deep, neither, inRoot}, map[string][]string{
			"lighthouse": {deep, inRoot},
			"the":        {},
		})
	})

	t.Run("asks", func(t *testing.T) {
		ask := func(question string, n int, options ...map[string]string) string {
			id := createPartAsk(t, h, issue.Key, question, options...).ID
			timeFixtureEntry(t, db, "asks", id, n)
			return id
		}
		inQuestion := ask("Is the lighthouse lit?", 1)
		inOption := ask("Which lamp burns tonight?", 2, map[string]string{"label": "The lighthouse lamp"}, map[string]string{"label": "The harbour lamp"})
		inAnswer := ask("What stands on the rocks?", 3)
		answerSearchAsk(t, h, inAnswer, map[string]any{"text": "A lighthouse stands there."})
		setAskActivity(t, db, inAnswer, "answer", fixtureTime(4))
		inComment := ask("Who keeps the log?", 5)
		reply := createThreadComment(t, h, issue.Key, map[string]any{"body": "The lighthouse keeper does.", "ask_id": inComment}, "alice")
		timeFixtureEntry(t, db, "comments", reply.ID, 6)
		neither := ask("Is the tide high?", 7)
		requireSearch(t, "/api/v1/issues/"+issue.Key+"/asks", "asks", []string{neither, inComment, inAnswer, inOption, inQuestion}, map[string][]string{
			"lighthouse": {inComment, inAnswer, inOption, inQuestion},
			"the":        {},
		})
	})
}

// orderedThreads writes three threads on route of the issue key and answers their ids: a, begun
// first and written in last (1, then 10); b, begun second with no other entry (2); and c, begun
// last with an entry between (3, then 5). By last activity they stand a, c, b; by start c, b, a.
func orderedThreads(t *testing.T, h http.Handler, db *store.Store, key, route string) (a, b, c string) {
	t.Helper()
	switch route {
	case "comments":
		write := func(parent string, n int) string {
			input := map[string]any{"body": "Comment " + strconv.Itoa(n)}
			if parent != "" {
				input["reply_to"] = parent
			}
			id := createThreadComment(t, h, key, input, "alice").ID
			timeFixtureEntry(t, db, "comments", id, n)
			return id
		}
		a, b, c = write("", 1), write("", 2), write("", 3)
		write(a, 10)
		write(c, 5)
	case "messages":
		person := model.Actor{Kind: "user", ID: "alice"}
		write := func(parent *string, n int) string {
			return seedTextMessage(t, db, key, person, parent, "Message "+strconv.Itoa(n), n)
		}
		a, b, c = write(nil, 1), write(nil, 2), write(nil, 3)
		write(&a, 10)
		write(&c, 5)
	case "asks":
		ask := func(n int) string {
			id := createPartAsk(t, h, key, "Question "+strconv.Itoa(n)+"?").ID
			timeFixtureEntry(t, db, "asks", id, n)
			return id
		}
		reply := func(id string, n int) {
			row := createThreadComment(t, h, key, map[string]any{"body": "Reply " + strconv.Itoa(n), "ask_id": id}, "alice")
			timeFixtureEntry(t, db, "comments", row.ID, n)
		}
		a, b, c = ask(1), ask(2), ask(3)
		reply(a, 10)
		reply(c, 5)
	}
	return a, b, c
}

// S6: order=started sorts the threads by the time their first entry was written, newest first, and
// pages them by that time: before carries it, and each row's last_activity_at stays the thread's
// newest entry. order=activity sorts them by their newest entry as it did.
func TestThreadPageStartedOrderSortsByEachThreadsFirstEntry(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "SORT", "Thread pages by start", "A spec")
	for _, route := range []string{"comments", "messages", "asks"} {
		t.Run(route, func(t *testing.T) {
			target := "/api/v1/issues/" + issue.Key + "/" + route
			a, b, c := orderedThreads(t, h, db, issue.Key, route)
			requireFilteredIDs(t, h, target, route, "order=activity", 1, a, c, b)
			requireFilteredIDs(t, h, target, route, "order=started", 1, c, b, a)
			first := filteredPage(t, h, target, "order=started&limit=1")
			if at, want := first.Threads[0]["last_activity_at"], fixtureTime(5).Format(walkTimeLayout); at != want {
				t.Errorf("order=started: the first row's last_activity_at = %v, want its newest entry's %s", at, want)
			}
			if want := fixtureTime(3).Format(walkTimeLayout) + "," + c; first.Before == nil || *first.Before != want {
				t.Errorf("order=started: before = %q, want the first entry's time and the id, %q", deref(first.Before), want)
			}
		})
	}
}

// S7: dir=asc puts the oldest first under either order, and pages the same way; dir=desc, and no
// dir at all, answer the page as it was, byte for byte.
func TestThreadPageAscendingDirectionPutsTheOldestFirst(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "ASCD", "Thread pages oldest first", "A spec")
	for _, route := range []string{"comments", "messages", "asks"} {
		t.Run(route, func(t *testing.T) {
			target := "/api/v1/issues/" + issue.Key + "/" + route
			a, b, c := orderedThreads(t, h, db, issue.Key, route)
			requireFilteredIDs(t, h, target, route, "order=activity&dir=asc", 1, b, c, a)
			requireFilteredIDs(t, h, target, route, "order=started&dir=asc", 1, a, b, c)
			requireFilteredIDs(t, h, target, route, "order=activity&dir=desc", 1, a, c, b)
			plain := listRead(t, h, target+"?order=activity", listReadOptions{})
			desc := listRead(t, h, target+"?order=activity&dir=desc", listReadOptions{})
			if plain.Code != http.StatusOK || !bytes.Equal(plain.Body.Bytes(), desc.Body.Bytes()) {
				t.Errorf("dir=desc answers %d %s, and the page without dir %s: want the same page", desc.Code, desc.Body, plain.Body)
			}
		})
	}
}

// S2: the ask page's ?kind= keeps the asks of the kinds it names, given once for each kind, as the
// ask card names them: an approval request, a decision (a question that carries its block and the
// block's document), and every other question. Without kind the page holds every ask.
func TestAskThreadPageKindKeepsTheAsksOfTheKindsItNames(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "KIND", "Asks by kind", "A spec")
	target := "/api/v1/issues/" + issue.Key + "/asks"
	question := createPartAsk(t, h, issue.Key, "Which way?").ID
	timeFixtureEntry(t, db, "asks", question, 1)
	decision := createPartAsk(t, h, issue.Key, "Which region takes the first wave?").ID
	timeFixtureEntry(t, db, "asks", decision, 2)
	// A question a document's decision block wrote carries the block and its document, the two
	// columns the block's write stores.
	legionExec(t, db, `update asks set block_id = 'wave', block_artifact_id = $2 where id = $1`, decision, issue.PrimaryArtifactID)
	approval := openApprovalAsk(t, h, issue.PrimaryArtifactID)
	timeFixtureEntry(t, db, "asks", approval, 3)

	requireFilteredIDs(t, h, target, "asks", "order=activity", 1, approval, decision, question)
	for query, want := range map[string][]string{
		"kind=question":                             {question},
		"kind=approval":                             {approval},
		"kind=decision":                             {decision},
		"kind=decision&kind=question":               {decision, question},
		"kind=question&kind=approval&kind=decision": {approval, decision, question},
	} {
		requireFilteredIDs(t, h, target, "asks", "order=activity&"+query, 1, want...)
	}
	rows := pageRowsByID("asks", filteredPage(t, h, target, "order=activity&kind=decision&kind=approval"))
	if row := rows[decision]; row["block_id"] != "wave" || row["block_artifact"] == nil {
		t.Errorf("the decision's row carries block_id %v and block_artifact %v, want the block and its document", row["block_id"], row["block_artifact"])
	}
	if row := rows[approval]; row["kind"] != "approval" {
		t.Errorf("the approval request's row carries kind %v, want approval", row["kind"])
	}
}

// S3: the comment page's ?on_text=true keeps the threads on text - a first comment with an anchor,
// or a reply that stores a quote - and ?on_text=false every other thread. Without on_text the
// page holds them all.
func TestCommentThreadPageOnTextKeepsOrLeavesTheThreadsOnText(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "TEXT", "Threads on text", "A spec with selected words.")
	target := commentListOf(issue.Key)
	write := func(input map[string]any, login string, n int) string {
		if login == "" && input["actor"] == nil {
			input["actor"] = sessionActor()
		}
		id := createThreadComment(t, h, issue.Key, input, login).ID
		timeFixtureEntry(t, db, "comments", id, n)
		return id
	}
	plain := write(map[string]any{"body": "A note on the issue."}, "alice", 1)
	anchored := write(map[string]any{"body": "On the words.", "anchor": map[string]any{"artifact": "spec", "quote": "selected words"}}, "alice", 2)
	answered := write(map[string]any{"body": "Another note."}, "alice", 3)
	write(map[string]any{"body": "A reply.", "reply_to": answered}, "alice", 4)
	quoted := write(map[string]any{"body": "An agent's quoted words"}, "", 5)
	replier := model.Actor{Kind: "session", ID: "agent-replier"}
	write(withQuote(map[string]any{"body": "On the words", "reply_to": quoted, "actor": replier}, "reply_to_block", "b1", "quoted words", 0), "", 6)

	requireFilteredIDs(t, h, target, "comments", "order=activity", 1, quoted, answered, anchored, plain)
	requireFilteredIDs(t, h, target, "comments", "order=activity&on_text=true", 1, quoted, anchored)
	requireFilteredIDs(t, h, target, "comments", "order=activity&on_text=false", 1, answered, plain)
}

// S4: the message page's ?target=agent keeps the threads whose root targets an agent, a role or a
// session, and ?target=none the threads whose root targets nobody. Without target the page holds
// them all, and target narrows the person filter's pages as every filter does.
func TestMessageThreadPageTargetKeepsTheThreadsByTheirRootsTarget(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "TRGT", "Threads by target", "A spec")
	target := "/api/v1/issues/" + issue.Key + "/messages"
	agent := model.Actor{Kind: "session", ID: authorSession()}
	person := model.Actor{Kind: "user", ID: "alice"}
	note := seedPageMessage(t, db, issue.Key, agent, nil, nil, 1)
	role := seedPageMessage(t, db, issue.Key, agent, nil, new("role:reviewer"), 2)
	session := seedPageMessage(t, db, issue.Key, person, nil, new("session:another"), 3)
	seedPageMessage(t, db, issue.Key, agent, &session, nil, 4)
	untargeted := seedPageMessage(t, db, issue.Key, person, nil, nil, 5)

	requireFilteredIDs(t, h, target, "messages", "order=activity", 1, untargeted, session, role, note)
	requireFilteredIDs(t, h, target, "messages", "order=activity&target=agent", 1, session, role)
	requireFilteredIDs(t, h, target, "messages", "order=activity&target=none", 1, untargeted, note)
	requireFilteredIDs(t, h, target, "messages", "order=activity&person=in&target=agent", 1, session)
}

// S5: ?state=resolved keeps the asks closed without an answer - a person's decline and the asking
// session's withdrawal - on the issue's ask list and on its page. Without state each answers every
// ask, and the other states answer as they did.
func TestAskStateResolvedKeepsTheAsksClosedWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "RSLV", "Asks closed without an answer", "A spec")
	target := "/api/v1/issues/" + issue.Key + "/asks"
	ask := func(question string, n int) string {
		id := createPartAsk(t, h, issue.Key, question).ID
		timeFixtureEntry(t, db, "asks", id, n)
		return id
	}
	open := ask("Still open?", 1)
	answered := ask("Answered?", 2)
	answerSearchAsk(t, h, answered, map[string]any{"text": "Yes."})
	setAskActivity(t, db, answered, "answer", fixtureTime(3))
	declined := ask("Declined?", 4)
	declinePageAsk(t, h, declined)
	setAskActivity(t, db, declined, "resolution", fixtureTime(5))
	withdrawn := ask("Withdrawn?", 6)
	if response := sessionRequest(t, h, http.MethodPost, "/api/v1/asks/"+withdrawn+"/resolve", map[string]any{
		"kind": "resolved", "reason": "Settled elsewhere.", "actor": sessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("withdraw the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	setAskActivity(t, db, withdrawn, "resolution", fixtureTime(7))

	listed := func(query string) []string {
		t.Helper()
		response := dispatchRequest(t, h, http.MethodGet, target+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s", target, query, response.Code, response.Body.String())
		}
		var ids []string
		for _, row := range decodeBody[[]map[string]any](t, response) {
			ids = append(ids, pageThreadID("asks", row))
		}
		return ids
	}
	for query, want := range map[string][]string{
		"":                {open, answered, declined, withdrawn},
		"?state=resolved": {declined, withdrawn},
		"?state=open":     {open},
		"?state=answered": {answered},
	} {
		if got := listed(query); !slices.Equal(got, want) {
			t.Errorf("GET %s%s lists %v, want %v", target, query, got, want)
		}
	}
	requireFilteredIDs(t, h, target, "asks", "order=activity", 1, withdrawn, declined, answered, open)
	requireFilteredIDs(t, h, target, "asks", "order=activity&state=resolved", 1, withdrawn, declined)
}

// S8: each anchored comment of the comment page, and of one comment's read, answers
// anchor.block_deleted: true where the block its anchor names is gone from its document, false
// where the block stands though the anchor's mark is gone (its text changed), and false for an
// anchor that names no block. Every other member of the comment, and of the anchor on the read,
// is what the list answers, and the list carries no block_deleted.
func TestAnAnchorsBlockDeletedSaysWhetherItsBlockLeftTheDocument(t *testing.T) {
	t.Parallel()
	h, db := blockIndexHandler(t)
	issue := createInteractionIssue(t, h, "GONE", "Anchors on kept and deleted blocks",
		"# Spec\n\nThe kept passage stays.\n\nThe doomed passage goes.\n")
	doomedBlock := blockIDsByText(t, h, issue.PrimaryArtifactID)["The doomed passage goes."]
	if doomedBlock == "" {
		t.Fatal("no block of the spec holds the doomed passage")
	}
	anchored := func(body, quote string) model.Comment {
		return createThreadComment(t, h, issue.Key, map[string]any{
			"body": body, "anchor": map[string]any{"artifact": "spec", "quote": quote},
		}, "alice")
	}
	kept := anchored("On the kept passage.", "kept passage")
	doomed := anchored("On the doomed passage.", "doomed passage")
	nameless := anchored("On the passage's end.", "stays")
	plain := createThreadComment(t, h, issue.Key, map[string]any{"body": "A note with no anchor."}, "alice")
	for _, comment := range []model.Comment{kept, doomed, nameless} {
		if comment.Anchor == nil || anchorNamesNoBlock(comment.Anchor) {
			t.Fatalf("the comment %s's anchor %+v names no block", comment.ID, comment.Anchor)
		}
	}
	editSpec(t, h, issue.Key, []map[string]any{{"op": "delete", "block": doomedBlock}})
	requireIndexedAt(t, db, issue.PrimaryArtifactID, 2)
	// The two anchors are orphaned as the anchor refresh records a mark gone, the one key it
	// writes; the third names no block, as an anchor a release before block ids wrote.
	legionExec(t, db, `update comments set anchor = jsonb_set(anchor, '{orphaned}', 'true') where id = any($1::uuid[])`, []string{kept.ID, doomed.ID})
	legionExec(t, db, `update comments set anchor = anchor - 'block_id' where id = $1`, nameless.ID)

	list := map[string]map[string]any{}
	for _, row := range decodeBody[[]map[string]any](t, dispatchRequest(t, h, http.MethodGet, commentListOf(issue.Key), nil, "alice")) {
		list[row["id"].(string)] = row
	}
	page := pageRowsByID("comments", filteredPage(t, h, commentListOf(issue.Key), "order=activity"))
	if comment, _ := page[plain.ID]["comment"].(map[string]any); comment == nil || comment["anchor"] != nil {
		t.Errorf("the page gives the comment with no anchor %v, want a null anchor", comment)
	}
	for id, want := range map[string]bool{kept.ID: false, doomed.ID: true, nameless.ID: false} {
		listed := list[id]
		listedAnchor, _ := listed["anchor"].(map[string]any)
		if _, held := listedAnchor["block_deleted"]; listedAnchor == nil || held {
			t.Fatalf("the list gives the comment %s the anchor %v, want one with no block_deleted", id, listed["anchor"])
		}
		comment, _ := page[id]["comment"].(map[string]any)
		rest := requireBlockDeleted(t, "the page's comment "+id, comment, want, listedAnchor)
		if !reflect.DeepEqual(rest, listed) {
			t.Errorf("the page's comment %s differs from the list's beside block_deleted\n got: %#v\nwant: %#v", id, rest, listed)
		}
		read := decodeBody[map[string]any](t, dispatchRequest(t, h, http.MethodGet, "/api/v1/comments/"+id, nil, "alice"))
		readComment, _ := read["comment"].(map[string]any)
		requireBlockDeleted(t, "the read of comment "+id, readComment, want, listedAnchor)
	}
}

// requireBlockDeleted holds comment's anchor to block_deleted want and its other members to
// listed, and answers the comment with that anchor less block_deleted.
func requireBlockDeleted(t *testing.T, what string, comment map[string]any, want bool, listed map[string]any) map[string]any {
	t.Helper()
	anchor, _ := comment["anchor"].(map[string]any)
	if deleted, ok := anchor["block_deleted"].(bool); !ok || deleted != want {
		t.Errorf("%s gives the anchor %v, want block_deleted %t", what, comment["anchor"], want)
	}
	rest := maps.Clone(anchor)
	delete(rest, "block_deleted")
	if !reflect.DeepEqual(rest, listed) {
		t.Errorf("%s gives the anchor %v beside block_deleted, want the list's %v", what, rest, listed)
	}
	withRest := maps.Clone(comment)
	withRest["anchor"] = rest
	return withRest
}
