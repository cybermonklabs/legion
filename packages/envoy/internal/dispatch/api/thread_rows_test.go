package api

import (
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The thread reads' additions of dispatch://INFRA-6935 (S9 and S10): one test per parameter, each
// with the answer the request without it gives, which the addition leaves as it was.

// rowFormMembers are the members a row answers under replies=row alone (threadRowSummary).
var rowFormMembers = []string{"reply_count", "authors"}

// replyWindowMembers are the members a read of one thread answers under replies_limit alone
// (replyWindowAnswer).
var replyWindowMembers = []string{"replies_before", "replies_remaining", "reply_parents", "authors", "thread_writers"}

// replyIDsOf is the id of each reply of a decoded replies member, in order.
func replyIDsOf(replies any) []string {
	list, _ := replies.([]any)
	ids := make([]string, 0, len(list))
	for _, reply := range list {
		fields, _ := reply.(map[string]any)
		id, _ := fields["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// decodedActorNames is each decoded actor of actors as kind:id, in order.
func decodedActorNames(actors any) []string {
	list, _ := actors.([]any)
	names := make([]string, 0, len(list))
	for _, actor := range list {
		fields, _ := actor.(map[string]any)
		names = append(names, fields["kind"].(string)+":"+fields["id"].(string))
	}
	return names
}

// repliesAt is the replies member a row holds at path: ["replies"] for a comment or a message
// thread's row, ["thread", "replies"] for an ask's row read with thread=1.
func repliesAt(row map[string]any, path []string) any {
	var value any = row
	for _, key := range path {
		fields, _ := value.(map[string]any)
		value = fields[key]
	}
	return value
}

// withRepliesAt is a copy of row whose replies member at path is replies, every map on the way
// copied, row itself unchanged.
func withRepliesAt(row map[string]any, path []string, replies any) map[string]any {
	copied := maps.Clone(row)
	if len(path) == 1 {
		copied[path[0]] = replies
		return copied
	}
	inner, _ := row[path[0]].(map[string]any)
	copied[path[0]] = withRepliesAt(inner, path[1:], replies)
	return copied
}

// requireRowForm reads the page of target under query with and without replies=row, and holds
// the row of thread on each. Without replies=row the row holds every reply of want, oldest first,
// and neither reply_count nor authors, as the page answered before S9. With it the row holds the
// newest threadRowReplies of them, reply_count is their number and authors is authors (kind:id,
// in the order of each one's first entry), and every other member is the row without it.
func requireRowForm(t *testing.T, h http.Handler, target, route, query, thread string, path []string, want, authors []string) {
	t.Helper()
	plain := pageRowsByID(route, filteredPage(t, h, target, query))[thread]
	row := pageRowsByID(route, filteredPage(t, h, target, query+"&replies=row"))[thread]
	if plain == nil || row == nil {
		t.Fatalf("%s?%s: the thread %s is on no page (without replies=row %v, with it %v)", target, query, thread, plain != nil, row != nil)
	}
	for _, member := range rowFormMembers {
		if _, held := plain[member]; held {
			t.Errorf("%s?%s: without replies=row the row of %s carries %s: %v", target, query, thread, member, plain[member])
		}
	}
	if got := replyIDsOf(repliesAt(plain, path)); !slices.Equal(got, want) {
		t.Fatalf("%s?%s: without replies=row the row of %s holds the replies %v, want every reply %v", target, query, thread, got, want)
	}
	newest := want[max(0, len(want)-threadRowReplies):]
	if got := replyIDsOf(repliesAt(row, path)); !slices.Equal(got, newest) {
		t.Errorf("%s?%s&replies=row: the row of %s holds the replies %v, want the newest %v", target, query, thread, got, newest)
	}
	if count, counted := row["reply_count"].(float64); !counted || int(count) != len(want) {
		t.Errorf("%s?%s&replies=row: the row of %s carries reply_count %v, want %d", target, query, thread, row["reply_count"], len(want))
	}
	if got := decodedActorNames(row["authors"]); !slices.Equal(got, authors) {
		t.Errorf("%s?%s&replies=row: the row of %s carries the authors %v, want %v", target, query, thread, got, authors)
	}
	rest := maps.Clone(row)
	for _, member := range rowFormMembers {
		delete(rest, member)
	}
	plainReplies, _ := repliesAt(plain, path).([]any)
	if cut := withRepliesAt(plain, path, plainReplies[len(want)-len(newest):]); !reflect.DeepEqual(rest, cut) {
		t.Errorf("%s?%s&replies=row: the row of %s differs from the row without it beside its replies and its summary\n got: %#v\nwant: %#v", target, query, thread, rest, cut)
	}
}

// S9: replies=row answers each thread of a page in its row's form, in place of every reply: its
// newest five replies, reply_count and authors. A thread with no reply answers reply_count 0 and
// its first entry's author. The page without replies=row answers every reply and neither member,
// as it did before the parameter; the comment page's ETag tells the two forms apart, so a reader
// that holds one form's validator is never answered 304 for the other.
func TestThreadPageRepliesRowAnswersEachThreadInItsRowsForm(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "ROWS", "Rows of long threads", "A spec")
	session := "session:" + authorSession()

	t.Run("comments", func(t *testing.T) {
		target := commentListOf(issue.Key)
		write := func(login, parent string, n int) string {
			input := map[string]any{"body": "Comment " + string(rune('a'+n))}
			if parent != "" {
				input["reply_to"] = parent
			}
			if login == "" {
				input["actor"] = sessionActor()
			}
			id := createThreadComment(t, h, issue.Key, input, login).ID
			timeFixtureEntry(t, db, "comments", id, n)
			return id
		}
		root := write("alice", "", 1)
		var replies []string
		for n, login := range []string{"bob", "", "alice", "bob", "alice", "", "bob"} {
			replies = append(replies, write(login, root, n+2))
		}
		alone := write("bob", "", 9)
		requireRowForm(t, h, target, "comments", "order=activity", root, []string{"replies"}, replies,
			[]string{"user:alice", "user:bob", session})
		requireRowForm(t, h, target, "comments", "order=activity", alone, []string{"replies"}, []string{}, []string{"user:bob"})

		plain := listRead(t, h, target+"?order=activity", listReadOptions{})
		rows := listRead(t, h, target+"?order=activity&replies=row", listReadOptions{})
		if plain.Header().Get("ETag") == "" || plain.Header().Get("ETag") == rows.Header().Get("ETag") {
			t.Errorf("the page's ETag is %q without replies=row and %q with it, want two validators", plain.Header().Get("ETag"), rows.Header().Get("ETag"))
		}
		if held := listRead(t, h, target+"?order=activity&replies=row", listReadOptions{etag: plain.Header().Get("ETag")}); held.Code != http.StatusOK {
			t.Errorf("replies=row with the validator of the page without it: status %d, want 200 and the rows", held.Code)
		}
		if again := listRead(t, h, target+"?order=activity", listReadOptions{etag: plain.Header().Get("ETag")}); again.Code != http.StatusNotModified {
			t.Errorf("the page without replies=row with its own validator: status %d, want 304", again.Code)
		}
	})

	t.Run("messages", func(t *testing.T) {
		target := "/api/v1/issues/" + issue.Key + "/messages"
		alice := model.Actor{Kind: "user", ID: "alice"}
		bob := model.Actor{Kind: "user", ID: "bob"}
		agent := model.Actor{Kind: "session", ID: authorSession()}
		root := seedPageMessage(t, db, issue.Key, alice, nil, nil, 1)
		// The replies stand at every depth: each answers the root or an earlier reply.
		var replies []string
		for n, step := range []struct {
			author model.Actor
			parent int // the reply it answers, by its place in replies; -1 for the root
		}{{agent, -1}, {alice, 0}, {bob, -1}, {agent, 1}, {alice, -1}, {bob, 3}, {agent, -1}} {
			parent := root
			if step.parent >= 0 {
				parent = replies[step.parent]
			}
			replies = append(replies, seedPageMessage(t, db, issue.Key, step.author, &parent, nil, n+2))
		}
		alone := seedPageMessage(t, db, issue.Key, bob, nil, nil, 9)
		requireRowForm(t, h, target, "messages", "order=activity", root, []string{"replies"}, replies,
			[]string{"user:alice", session, "user:bob"})
		requireRowForm(t, h, target, "messages", "order=activity", alone, []string{"replies"}, []string{}, []string{"user:bob"})
	})

	t.Run("asks", func(t *testing.T) {
		target := "/api/v1/issues/" + issue.Key + "/asks"
		ask := createPartAsk(t, h, issue.Key, "Which day do we ship?").ID
		timeFixtureEntry(t, db, "asks", ask, 1)
		var replies []string
		for n, login := range []string{"bob", "", "bob", "", "bob", "", "bob"} {
			input := map[string]any{"body": "Reply " + string(rune('a'+n)), "ask_id": ask}
			if login == "" {
				input["actor"] = sessionActor()
			}
			id := createThreadComment(t, h, issue.Key, input, login).ID
			timeFixtureEntry(t, db, "comments", id, n+2)
			replies = append(replies, id)
		}
		// The answer is an entry of the ask's thread, written after every reply: its person is
		// the thread's last new author.
		answerSearchAsk(t, h, ask, map[string]any{"text": "Monday."})
		alone := createPartAsk(t, h, issue.Key, "Is anyone here?").ID
		requireRowForm(t, h, target, "asks", "order=activity&thread=1", ask, []string{"thread", "replies"}, replies,
			[]string{session, "user:bob", "user:alice"})
		requireRowForm(t, h, target, "asks", "order=activity&thread=1", alone, []string{"thread", "replies"}, []string{}, []string{session})
		// Without thread=1 a row holds no thread, and replies=row adds its summary alone.
		row := pageRowsByID("asks", filteredPage(t, h, target, "order=activity&replies=row"))[ask]
		if _, held := row["thread"]; held {
			t.Errorf("replies=row without thread=1 answers the ask's thread %v, want none", row["thread"])
		}
		if count, _ := row["reply_count"].(float64); int(count) != len(replies) {
			t.Errorf("replies=row without thread=1 answers reply_count %v, want %d", row["reply_count"], len(replies))
		}
	})
}

// replyPage is one page a read of one thread answers under replies_limit: the ids of its
// replies, oldest first, how many stand before it, and the author of each parent it does not
// hold, by the parent's id, as kind:id.
type replyPage struct {
	ids       []string
	remaining int
	parents   map[string]string
}

// requireReplyPages reads target whole, then page by page under replies_limit=limit from the
// newest, each page from the replies_before of the one above it, and holds each page to pages.
// The whole read answers every reply of want and none of replyWindowMembers, as the read did
// before S10. Each page holds its ids, replies_remaining, replies_before (the position of its
// oldest reply, at gives each reply's time, and absent where nothing stands before it) and
// reply_parents (absent where it names none), and every other member - the thread's first entry
// and each reply - is what the whole read answers. The pages together are the whole read's
// replies.
func requireReplyPages(t *testing.T, h http.Handler, target string, limit int, want []string, at func(id string) string, pages []replyPage, authors []string, writers ...[]string) {
	t.Helper()
	read := func(query string) map[string]any {
		t.Helper()
		response := dispatchRequest(t, h, http.MethodGet, target+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s", target, query, response.Code, response.Body.String())
		}
		return decodeBody[map[string]any](t, response)
	}
	wantWriters := []string{}
	for _, author := range authors {
		if strings.HasPrefix(author, "user:") {
			wantWriters = append(wantWriters, author)
		}
	}
	if len(writers) > 0 {
		wantWriters = writers[0]
	}
	whole := read("")
	for _, member := range replyWindowMembers {
		if _, held := whole[member]; held {
			t.Errorf("GET %s without replies_limit carries %s: %v", target, member, whole[member])
		}
	}
	if got := replyIDsOf(whole["replies"]); !slices.Equal(got, want) {
		t.Fatalf("GET %s without replies_limit holds the replies %v, want every reply %v", target, got, want)
	}
	wholeRest := maps.Clone(whole)
	delete(wholeRest, "replies")
	var paged []any
	before := ""
	for index, page := range pages {
		query := "?replies_limit=" + strconv.Itoa(limit) + before
		got := read(query)
		if ids := replyIDsOf(got["replies"]); !slices.Equal(ids, page.ids) {
			t.Fatalf("GET %s%s (page %d) holds the replies %v, want %v", target, query, index+1, ids, page.ids)
		}
		if remaining, held := got["replies_remaining"].(float64); !held || int(remaining) != page.remaining {
			t.Errorf("GET %s%s answers replies_remaining %v, want %d", target, query, got["replies_remaining"], page.remaining)
		}
		if gotAuthors := decodedActorNames(got["authors"]); !slices.Equal(gotAuthors, authors) {
			t.Errorf("GET %s%s answers authors %v, want every author in first-entry order %v", target, query, gotAuthors, authors)
		}
		if gotWriters := decodedActorNames(got["thread_writers"]); !slices.Equal(gotWriters, wantWriters) {
			t.Errorf("GET %s%s answers thread_writers %v, want personal read-mark writers %v", target, query, gotWriters, wantWriters)
		}
		cursor := at(page.ids[0]) + "," + page.ids[0]
		if position, held := got["replies_before"]; page.remaining > 0 && position != cursor {
			t.Errorf("GET %s%s answers replies_before %v, want its oldest reply's position %s", target, query, position, cursor)
		} else if page.remaining == 0 && held {
			t.Errorf("GET %s%s answers replies_before %v with no reply before it, want none", target, query, position)
		}
		parents := map[string]string{}
		if named, held := got["reply_parents"].(map[string]any); held {
			if len(named) == 0 {
				t.Errorf("GET %s%s answers an empty reply_parents, want it absent", target, query)
			}
			for id, actor := range named {
				parents[id] = decodedActorNames([]any{actor})[0]
			}
		}
		if !maps.Equal(parents, page.parents) {
			t.Errorf("GET %s%s answers reply_parents %v, want %v", target, query, parents, page.parents)
		}
		rest := maps.Clone(got)
		for _, member := range append(slices.Clone(replyWindowMembers), "replies") {
			delete(rest, member)
		}
		if !reflect.DeepEqual(rest, wholeRest) {
			t.Errorf("GET %s%s differs from the whole read beside its replies\n got: %#v\nwant: %#v", target, query, rest, wholeRest)
		}
		pageReplies, _ := got["replies"].([]any)
		paged = append(slices.Clone(pageReplies), paged...)
		before = "&replies_before=" + url.QueryEscape(cursor)
	}
	if !reflect.DeepEqual(paged, whole["replies"]) {
		t.Errorf("GET %s: the pages' replies together differ from the whole read's\n got: %#v\nwant: %#v", target, paged, whole["replies"])
	}
}

// requireReplyWindowRefusals holds target's refusals of a reply window it cannot answer: each
// 400 INVALID_QUERY naming the parameter and the values it takes, and at a cut 400
// AS_OF_NOT_SERVED naming replies_limit.
func requireReplyWindowRefusals(t *testing.T, h http.Handler, target, cutQuery string) {
	t.Helper()
	const (
		limit  = "replies_limit must be one integer from 1 to 200"
		before = "replies_before must be one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID"
		alone  = "replies_before must be absent without replies_limit; with it, one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID"
	)
	position := url.QueryEscape("2025-01-01T00:00:00.000000Z,ab000000-0000-4000-8000-000000000001")
	for query, message := range map[string]string{
		"replies_limit=0":                          limit,
		"replies_limit=201":                        limit,
		"replies_limit=abc":                        limit,
		"replies_limit=3&replies_limit=3":          limit,
		"replies_before=" + position:               alone,
		"replies_limit=3&replies_before=yesterday": before,
		"replies_limit=3&replies_before=" + position + "&replies_before=" + position: before,
	} {
		response := dispatchRequest(t, h, http.MethodGet, target+"?"+query, nil, "alice")
		refusal := decodeBody[map[string]any](t, response)
		if response.Code != http.StatusBadRequest || refusal["code"] != "INVALID_QUERY" || refusal["error"] != message {
			t.Errorf("GET %s?%s: status=%d body=%v, want 400 INVALID_QUERY saying %q", target, query, response.Code, refusal, message)
		}
	}
	response := dispatchRequest(t, h, http.MethodGet, cutQuery, nil, "alice")
	refusal := decodeBody[map[string]any](t, response)
	if message, _ := refusal["error"].(string); response.Code != http.StatusBadRequest || refusal["code"] != contracts.DispatchAsOfNotServed || !strings.HasPrefix(message, "replies_limit: ") {
		t.Errorf("GET %s: status=%d body=%v, want 400 %s naming replies_limit", cutQuery, response.Code, refusal, contracts.DispatchAsOfNotServed)
	}
}

// S10: replies_limit on a read of one thread answers its newest replies up to the limit, oldest
// first within the page, how many stand before them, the position the page before it is read
// from, and the author of each parent a reply of the page answers that the page does not hold.
// Read page by page, the pages are the thread's whole replies. The read without replies_limit
// answers every reply and none of those members, as it did before the parameter.
func TestThreadReadRepliesLimitAnswersAPageOfTheNewestReplies(t *testing.T) {
	t.Parallel()
	h, db := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, h, "PAGE", "Pages of a thread's replies", "A spec")
	at := func(n int) string { return fixtureTime(n).Format(walkTimeLayout) }

	// Each thread holds seven replies, r1 to r7, written at 2 to 8: r2 answers r1, r4 answers r2
	// and r6 answers r4 (a message) or r1 (a comment and an ask's comment); the others answer the
	// thread's first entry. Read three at a time from the newest: r5 to r7, with r6's parent
	// outside the page; r2 to r4, with r2's parent outside it; and r1 alone.
	pagesOf := func(r []string, sixth, sixthAuthor, firstAuthor string) []replyPage {
		return []replyPage{
			{ids: r[4:7], remaining: 4, parents: map[string]string{sixth: sixthAuthor}},
			{ids: r[1:4], remaining: 1, parents: map[string]string{r[0]: firstAuthor}},
			{ids: r[0:1], remaining: 0, parents: map[string]string{}},
		}
	}

	t.Run("comments", func(t *testing.T) {
		times := map[string]string{}
		write := func(login, parent string, n int) string {
			id := createThreadComment(t, h, issue.Key, map[string]any{"body": "Comment " + at(n), "reply_to": parent}, login).ID
			timeFixtureEntry(t, db, "comments", id, n)
			times[id] = at(n)
			return id
		}
		root := createThreadComment(t, h, issue.Key, map[string]any{"body": "The first comment."}, "alice").ID
		timeFixtureEntry(t, db, "comments", root, 1)
		var r []string
		for n, step := range []struct {
			login  string
			parent int
		}{{"bob", -1}, {"old-only", 0}, {"bob", -1}, {"alice", 1}, {"bob", -1}, {"alice", 0}, {"bob", -1}} {
			parent := root
			if step.parent >= 0 {
				parent = r[step.parent]
			}
			r = append(r, write(step.login, parent, n+2))
		}
		target := "/api/v1/comments/" + root
		requireReplyPages(t, h, target, 3, r, func(id string) string { return times[id] }, pagesOf(r, r[0], "user:bob", "user:bob"), []string{"user:alice", "user:bob", "user:old-only"})
		requireReplyWindowRefusals(t, h, target, withAsOf(t, target+"?replies_limit=3", databaseCut(t, db)))
	})

	t.Run("messages", func(t *testing.T) {
		alice := model.Actor{Kind: "user", ID: "alice"}
		bob := model.Actor{Kind: "user", ID: "bob"}
		agent := model.Actor{Kind: "session", ID: authorSession()}
		root := seedPageMessage(t, db, issue.Key, alice, nil, nil, 1)
		times := map[string]string{}
		var r []string
		for n, step := range []struct {
			author model.Actor
			parent int
		}{{agent, -1}, {model.Actor{Kind: "user", ID: "old-only"}, 0}, {bob, -1}, {agent, 1}, {alice, -1}, {bob, 3}, {agent, -1}} {
			parent := root
			if step.parent >= 0 {
				parent = r[step.parent]
			}
			id := seedPageMessage(t, db, issue.Key, step.author, &parent, nil, n+2)
			times[id] = at(n + 2)
			r = append(r, id)
		}
		session := "session:" + authorSession()
		pages := pagesOf(r, r[3], session, session)
		requireReplyPages(t, h, "/api/v1/messages/"+root, 3, r, func(id string) string { return times[id] }, pages, []string{"user:alice", session, "user:old-only", "user:bob"})
		// The conversation is read by any message id in it, and pages the same way.
		requireReplyPages(t, h, "/api/v1/messages/"+r[2], 3, r, func(id string) string { return times[id] }, pages, []string{"user:alice", session, "user:old-only", "user:bob"})
		target := "/api/v1/messages/" + root
		requireReplyWindowRefusals(t, h, target, withAsOf(t, target+"?replies_limit=3", databaseCut(t, db)))
	})

	t.Run("asks", func(t *testing.T) {
		ask := createPartAsk(t, h, issue.Key, "Which day do we ship?").ID
		timeFixtureEntry(t, db, "asks", ask, 1)
		times := map[string]string{}
		var r []string
		for n, step := range []struct {
			login  string
			parent int
		}{{"bob", -1}, {"old-only", 0}, {"bob", -1}, {"alice", 1}, {"bob", -1}, {"alice", 0}, {"bob", -1}} {
			input := map[string]any{"body": "Reply " + at(n+2)}
			if step.parent >= 0 {
				input["reply_to"] = r[step.parent]
			} else {
				input["ask_id"] = ask
			}
			id := createThreadComment(t, h, issue.Key, input, step.login).ID
			timeFixtureEntry(t, db, "comments", id, n+2)
			times[id] = at(n + 2)
			r = append(r, id)
		}
		target := "/api/v1/asks/" + ask
		requireReplyPages(t, h, target, 3, r, func(id string) string { return times[id] }, pagesOf(r, r[0], "user:bob", "user:bob"), []string{"session:" + authorSession(), "user:bob", "user:old-only", "user:alice"})
		requireReplyWindowRefusals(t, h, target, withAsOf(t, target+"?replies_limit=3", databaseCut(t, db)))
	})

	t.Run("ask answer and resolution authors", func(t *testing.T) {
		for _, kind := range []string{"answer", "resolve"} {
			ask := createPartAsk(t, h, issue.Key, "Who settled this "+kind+"?").ID
			timeFixtureEntry(t, db, "asks", ask, 1)
			reply := createThreadComment(t, h, issue.Key, map[string]any{"ask_id": ask, "body": "An earlier writer."}, "old-only").ID
			timeFixtureEntry(t, db, "comments", reply, 2)
			body := map[string]any{"text": "Settled."}
			if kind == "resolve" {
				body = map[string]any{"kind": "resolved", "reason": "Settled."}
			}
			response := dispatchRequest(t, h, http.MethodPost, "/api/v1/asks/"+ask+"/"+kind, body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s the ask: status=%d body=%s", kind, response.Code, response.Body.String())
			}
			writers := []string{"user:old-only"}
			if kind == "answer" {
				writers = append(writers, "user:alice")
			}
			requireReplyPages(t, h, "/api/v1/asks/"+ask, 3, []string{reply}, func(string) string { return at(2) },
				[]replyPage{{ids: []string{reply}, remaining: 0, parents: map[string]string{}}},
				[]string{"session:" + authorSession(), "user:old-only", "user:alice"}, writers)
		}
	})
}
