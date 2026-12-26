package api

// thread_pages_v2_test.go holds the three /api/v2 thread routes of an issue: GET
// /api/v2/issues/{key}/comment-threads, /message-threads and
// /ask-threads, the successors of the order=activity pages that GET /api/v1/issues/{key}/comments,
// /messages and /asks answer. Each answers the threads its /api/v1 page answers, in the same
// order, through the same statements, takes each filter that page takes under the name and the
// values of its /api/v2 field, and answers a log: {items, total, limit, offset}, read by after and
// before in the position `<last_activity_at>,<id>`. Every test builds one issue
// (newThreadsV2Fixture) whose threads hold what the pages tell apart: threads that share their
// last activity, the Legion daemon's own, threads with and without a person, an ask answered and
// an ask declined. An answer is held to the committed /api/v2 document (newTourContract), as the
// route tour holds each of its steps.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// threadsRoute is one of the three issue thread lists: its /api/v1 list, whose order=activity page
// the /api/v2 route answers, and that route, the page's successor.
type threadsRoute struct {
	name string // the /api/v1 list: comments, messages or asks
	v2   string // the /api/v2 route: comment-threads, message-threads or ask-threads
}

var threadsRoutes = []threadsRoute{{"comments", "comment-threads"}, {"messages", "message-threads"}, {"asks", "ask-threads"}}

func (route threadsRoute) v1Target(key string) string {
	return "/api/v1/issues/" + key + "/" + route.name
}

func (route threadsRoute) v2Target(key string) string {
	return "/api/v2/issues/" + key + "/" + route.v2
}

func (route threadsRoute) v2Pattern() string { return "/api/v2/issues/{key}/" + route.v2 }

// threadRef is a thread by its position: the time of its newest entry as the pages write it, and
// the id of its first entry.
type threadRef struct{ id, at string }

func (ref threadRef) position() string { return ref.at + "," + ref.id }

// newerThan reports whether ref stands above other in the order the pages read: its last activity
// later, or the same with the larger id. A time is written with six fixed digits and an id in
// lower case, so the text orders as the database does.
func (ref threadRef) newerThan(other threadRef) bool {
	return ref.at > other.at || (ref.at == other.at && ref.id > other.id)
}

func refIDs(refs []threadRef) []string {
	ids := make([]string, len(refs))
	for index, ref := range refs {
		ids[index] = ref.id
	}
	return ids
}

func requireThreads(t *testing.T, what string, got, want []threadRef) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s: threads\n %v\nwant\n %v", what, refIDs(got), refIDs(want))
	}
}

// joinQuery is the parts that say something, joined as a query.
func joinQuery(parts ...string) string {
	return strings.Join(slices.DeleteFunc(slices.Clone(parts), func(part string) bool { return part == "" }), "&")
}

// threadsV2Page is a page of a /api/v2 thread route, its items undecoded.
type threadsV2Page struct {
	Items  []map[string]any `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

func (page threadsV2Page) refs(t *testing.T) []threadRef {
	t.Helper()
	refs := make([]threadRef, len(page.Items))
	for index, row := range page.Items {
		id, _ := row["id"].(string)
		at, _ := row["last_activity_at"].(string)
		if id == "" || at == "" {
			t.Fatalf("item %d of the page holds no id or last_activity_at: %.300v", index, row)
		}
		refs[index] = threadRef{id, at}
	}
	return refs
}

// personMember is the with_person member of an item as the filter of the same name spells its
// values: true or false, and none for the null a thread the Legion daemon started carries.
func personMember(row map[string]any) string {
	switch value := row["with_person"].(type) {
	case nil:
		return "none"
	case bool:
		return strconv.FormatBool(value)
	default:
		return fmt.Sprintf("%v", value)
	}
}

// threadsV2Fixture is one issue with the threads of the three pages, on one server.
type threadsV2Fixture struct {
	handler  http.Handler
	database *store.Store
	served   *server
	contract *tourContract
	routes   map[string]apiRoute
	// key is the issue, and document its spec, the one document a comment thread is anchored in.
	key, document string
	// member is, of the threads of comments and of messages by the id of their first entry, the
	// with_person member each carries: true where a person is in the thread (a person's entry, an
	// anchored root, a stored reply quote, or on a message thread a root with no target), false
	// where none is, and none for a message thread the issue's Legion daemon started.
	member map[string]map[string]string
}

// newThreadsV2Fixture writes the threads. Comment threads: a person's, one a person answered, an
// anchored one, one whose reply quotes words, three agents' that share their last activity, one
// an agent answered and three more. Message threads: two the Legion daemon started (one answered
// by a person), another project's daemon's, an untargeted agent's, a role's, a session's that a
// person answered, a person's, three that share their last activity and three more. Asks: three
// open, one a person replied in, one answered, one declined, three that share their last
// activity, a person's and two more.
func newThreadsV2Fixture(t *testing.T) *threadsV2Fixture {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "PROJ", "Threads on /api/v2", "A spec with selected words.")
	f := &threadsV2Fixture{
		handler: handler, database: database, served: served, contract: newTourContract(t),
		routes: map[string]apiRoute{}, key: issue.Key, document: issue.PrimaryArtifactID,
		member: map[string]map[string]string{"comments": {}, "messages": {}},
	}
	f.seedComments(t)
	f.seedMessages(t)
	f.seedAsks(t)
	return f
}

// writeComment writes a comment of the issue as login, or as the session of the tests where login
// is empty, at the n-th fixture second, answering its id.
func (f *threadsV2Fixture) writeComment(t *testing.T, body, login string, input map[string]any, n int) string {
	t.Helper()
	if input == nil {
		input = map[string]any{}
	}
	input["body"] = body
	if login == "" && input["actor"] == nil {
		input["actor"] = sessionActor()
	}
	id := createThreadComment(t, f.handler, f.key, input, login).ID
	timeFixtureEntry(t, f.database, "comments", id, n)
	return id
}

func (f *threadsV2Fixture) seedComments(t *testing.T) {
	t.Helper()
	member := f.member["comments"]
	replier := model.Actor{Kind: "session", ID: "agent-replier"}
	person := f.writeComment(t, "A person's root", "alice", nil, 1)
	answered := f.writeComment(t, "An agent's root", "", nil, 2)
	f.writeComment(t, "A person's reply", "alice", map[string]any{"reply_to": answered}, 3)
	anchored := f.writeComment(t, "On the spec", "", map[string]any{"anchor": map[string]any{"artifact": "spec", "quote": "selected words"}}, 4)
	quoted := f.writeComment(t, "An agent's quoted words", "", nil, 5)
	f.writeComment(t, "On the words", "", withQuote(map[string]any{"reply_to": quoted, "actor": replier}, "reply_to_block", "b1", "quoted words", 0), 6)
	for _, id := range []string{person, answered, anchored, quoted} {
		member[id] = "true"
	}
	for i := range 3 {
		member[f.writeComment(t, fmt.Sprintf("An agent's tie %d", i), "", nil, 7)] = "false"
	}
	answeredByAgent := f.writeComment(t, "An agent's root with an agent's reply", "", nil, 8)
	f.writeComment(t, "An agent's reply", "", map[string]any{"reply_to": answeredByAgent, "actor": replier}, 9)
	member[answeredByAgent] = "false"
	for i := range 3 {
		member[f.writeComment(t, fmt.Sprintf("A late agent comment %d", i), "", nil, 10+i)] = "false"
	}
	// A comment of an ask's thread is an entry of the ask, and no comment thread.
	ask := createPartAsk(t, f.handler, f.key, "An ask among the comments?")
	timeFixtureEntry(t, f.database, "asks", ask.ID, 1)
	askReply := createThreadComment(t, f.handler, f.key, map[string]any{"body": "Only in the ask thread", "ask_id": ask.ID}, "alice")
	timeFixtureEntry(t, f.database, "comments", askReply.ID, 90)
}

func (f *threadsV2Fixture) seedMessages(t *testing.T) {
	t.Helper()
	member := f.member["messages"]
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:PROJ"}
	other := model.Actor{Kind: "session", ID: "legion-daemon:OTHER"}
	agent := model.Actor{Kind: "session", ID: authorSession()}
	person := model.Actor{Kind: "user", ID: "alice"}
	write := func(author model.Actor, parent, target *string, n int, with string) string {
		t.Helper()
		id := seedPageMessage(t, f.database, f.key, author, parent, target, n)
		if with != "" {
			member[id] = with
		}
		return id
	}
	write(daemon, nil, nil, 1, "none")
	answeredDaemon := write(daemon, nil, nil, 2, "none")
	write(person, &answeredDaemon, nil, 3, "")
	write(other, nil, nil, 4, "true")
	write(agent, nil, nil, 5, "true")
	role := write(agent, nil, new("role:reviewer"), 6, "false")
	write(agent, &role, nil, 7, "")
	session := write(agent, nil, new("session:another"), 8, "true")
	child := write(agent, &session, nil, 9, "")
	write(person, &child, nil, 10, "")
	write(person, nil, new("session:another"), 11, "true")
	for range 3 {
		write(agent, nil, new("role:reviewer"), 12, "false")
	}
	for i := range 3 {
		write(agent, nil, new("session:another"), 13+i, "false")
	}
}

func (f *threadsV2Fixture) seedAsks(t *testing.T) {
	t.Helper()
	ask := func(n int) string {
		t.Helper()
		id := createPartAsk(t, f.handler, f.key, fmt.Sprintf("Question %d?", n)).ID
		timeFixtureEntry(t, f.database, "asks", id, n)
		return id
	}
	for n := 1; n <= 3; n++ {
		ask(n)
	}
	replied := ask(4)
	reply := createThreadComment(t, f.handler, f.key, map[string]any{"body": "A person's reply", "ask_id": replied}, "alice")
	timeFixtureEntry(t, f.database, "comments", reply.ID, 5)
	answered := ask(6)
	answerSearchAsk(t, f.handler, answered, map[string]any{"text": "The answer."})
	setAskActivity(t, f.database, answered, "answer", fixtureTime(7))
	declined := ask(8)
	declinePageAsk(t, f.handler, declined)
	setAskActivity(t, f.database, declined, "resolution", fixtureTime(9))
	for range 3 {
		ask(10)
	}
	byPerson := createdID(t, dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.key+"/asks", map[string]any{"question": "A person's question?"}, "alice"))
	timeFixtureEntry(t, f.database, "asks", byPerson, 11)
	ask(12)
	ask(13)
}

// route is the mounted /api/v2 row of a thread route, which an answer is held to the document by.
func (f *threadsV2Fixture) route(t *testing.T, route threadsRoute) apiRoute {
	t.Helper()
	if held, ok := f.routes[route.v2]; ok {
		return held
	}
	for _, mounted := range f.served.routes() {
		if mounted.Method == http.MethodGet && mounted.Pattern == route.v2Pattern() {
			f.routes[route.v2] = mounted
			return mounted
		}
	}
	t.Fatalf("the server mounts no GET %s", route.v2Pattern())
	return apiRoute{}
}

// v2Read is one GET of a thread route as alice, answered however the server answers it.
func (f *threadsV2Fixture) v2Read(t *testing.T, route threadsRoute, query string, options listReadOptions) *httptest.ResponseRecorder {
	t.Helper()
	target := route.v2Target(f.key)
	if query != "" {
		target += "?" + query
	}
	return listRead(t, f.handler, target, options)
}

// v2Page is a page the route answers 200, held to the committed document, in the four members of
// a list's envelope and no other.
func (f *threadsV2Fixture) v2Page(t *testing.T, route threadsRoute, query string) threadsV2Page {
	t.Helper()
	return f.v2PageWith(t, route, query, listReadOptions{})
}

func (f *threadsV2Fixture) v2PageWith(t *testing.T, route threadsRoute, query string, options listReadOptions) threadsV2Page {
	t.Helper()
	response := f.v2Read(t, route, query, options)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s: status=%d body=%.300s, want 200", route.v2Target(f.key), query, response.Code, response.Body.String())
	}
	f.contract.hold(t, f.route(t, route), response)
	var members map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil || len(members) != 4 ||
		members["items"] == nil || members["total"] == nil || members["limit"] == nil || members["offset"] == nil {
		t.Fatalf("GET %s?%s answered the members %v (%v), want items, total, limit and offset", route.v2Target(f.key), query, slices.Sorted(maps.Keys(members)), err)
	}
	var page threadsV2Page
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the page of %s?%s: %v", route.v2Target(f.key), query, err)
	}
	return page
}

// v1Walk is every thread the /api/v1 page of route answers under query, which is empty or opens
// with &, newest first, read a page of limit threads at a time from the position from, where there
// is one.
func (f *threadsV2Fixture) v1Walk(t *testing.T, route threadsRoute, query string, limit int, from string) []threadRef {
	t.Helper()
	var refs []threadRef
	before := from
	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatalf("the /api/v1 %s page under %q has no end after %d pages", route.name, query, pages)
		}
		cursor := ""
		if before != "" {
			cursor = "&before=" + url.QueryEscape(before)
		}
		page := pageJSON(t, f.handler, route.v1Target(f.key), query+"&limit="+strconv.Itoa(limit)+cursor)
		for _, row := range page.Threads {
			refs = append(refs, threadRef{pageThreadID(route.name, row), row["last_activity_at"].(string)})
		}
		if page.Before == nil {
			return refs
		}
		before = *page.Before
	}
}

// v2Walk is every thread the /api/v2 route answers under query, newest first, read a page of limit
// threads at a time, each page's before written from the last item of the page before it, from the
// position from, where there is one.
func (f *threadsV2Fixture) v2Walk(t *testing.T, route threadsRoute, query string, limit int, from string) []threadRef {
	t.Helper()
	var refs []threadRef
	before := from
	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatalf("GET %s?%s has no end after %d pages", route.v2Target(f.key), query, pages)
		}
		cursor := ""
		if before != "" {
			cursor = "before=" + url.QueryEscape(before)
		}
		items := f.v2Page(t, route, joinQuery(query, "limit="+strconv.Itoa(limit), cursor)).refs(t)
		refs = append(refs, items...)
		if len(items) < limit {
			return refs
		}
		before = items[len(items)-1].position()
	}
}

// threadsSet is one selection both versions make: the /api/v1 page's query, which opens with &,
// and the /api/v2 query that selects the same threads.
type threadsSet struct{ v1, v2 string }

// sets are the selections of route that the two versions make alike, filter by filter and in the
// combinations the pages read them in. The fourth is a filter that narrows each route's threads.
func (f *threadsV2Fixture) sets(route threadsRoute) []threadsSet {
	session := authorSession()
	switch route.name {
	case "comments":
		return []threadsSet{
			{"", ""},
			{"&author=alice", "author=alice"},
			{"&author=" + session, "author=" + session},
			{"&person=in", "with_person=true"},
			{"&person=in&author=alice", "with_person=true&author=alice"},
			{"&artifact=" + f.document, "artifact=" + f.document},
			{"&artifact=" + f.document + "&person=in", "artifact=" + f.document + "&with_person=true"},
		}
	case "messages":
		return []threadsSet{
			{"", ""},
			{"&author=alice", "author=alice"},
			{"&author=" + session, "author=" + session},
			{"&person=in", "with_person=true"},
			{"&person=none", "with_person=false"},
			{"&person=in&author=alice", "with_person=true&author=alice"},
			{"&person=none&author=" + session, "with_person=false&author=" + session},
		}
	}
	return []threadsSet{
		{"", ""},
		{"&state=open", "state=open"},
		{"&state=answered", "state=answered"},
		{"&author=alice", "author=alice"},
		{"&author=" + session, "author=" + session},
		{"&state=open&author=alice", "state=open&author=alice"},
		{"&thread=1", "include=thread"},
		{"&state=open&thread=1", "state=open&include=thread"},
	}
}

// pageTimeForm is how a thread route writes a last_activity_at, which a position takes back.
var pageTimeForm = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$`)

// threadPageKeys are the query keys parseThreadPage reads, which every /api/v1 order=activity page
// takes (thread_pages.go).
var threadPageKeys = []string{"order", "limit", "before", "author", "person"}

// threadFilter is one pair of a query key and its value that an /api/v1 order=activity page reads,
// and the /api/v2 key and value that answer the same selection. "{pos}" stands for the position
// of one thread of the route's threads, and "{doc}" for the issue's spec document.
type threadFilter struct {
	// v1 is the pair as /api/v1 reads it, and v2 the pair as the thread route reads it; v2 is
	// empty where the route has no key for it: order=activity is the page itself.
	v1, v2 string
	// narrows says the pair selects some of the threads, and not none or all of them.
	narrows bool
	// v1Code and v2Code, where the pair selects nothing in either version, are the codes the
	// two versions refuse it with.
	v1Code, v2Code string
}

// threadFilters is every query key and value each /api/v1 order=activity page reads, written out
// and not read from the handlers, with the /api/v2 pair that answers it: the keys of
// parseThreadPage (order, limit, before, author, and person with the values each route passes it,
// in on comments, in and none on messages, and none on asks) and the keys each route's own handler
// reads beside them (artifact on comments, state and thread on asks). So a key that a page gains
// is one decision made here.
var threadFilters = map[string][]threadFilter{
	"comments": {
		{v1: "order=activity"},
		{v1: "limit=3", v2: "limit=3"},
		{v1: "before={pos}", v2: "before={pos}", narrows: true},
		{v1: "author=alice", v2: "author=alice", narrows: true},
		{v1: "person=in", v2: "with_person=true", narrows: true},
		{v1: "person=none", v2: "with_person=none", v1Code: "INVALID_QUERY", v2Code: "INVALID_QUERY"},
		{v1: "artifact={doc}", v2: "artifact={doc}", narrows: true},
	},
	"messages": {
		{v1: "order=activity"},
		{v1: "limit=3", v2: "limit=3"},
		{v1: "before={pos}", v2: "before={pos}", narrows: true},
		{v1: "author=alice", v2: "author=alice", narrows: true},
		{v1: "person=in", v2: "with_person=true", narrows: true},
		{v1: "person=none", v2: "with_person=false", narrows: true},
	},
	"asks": {
		{v1: "order=activity"},
		{v1: "limit=3", v2: "limit=3"},
		{v1: "before={pos}", v2: "before={pos}", narrows: true},
		{v1: "author=alice", v2: "author=alice", narrows: true},
		{v1: "person=in", v2: "person=in", v1Code: "INVALID_QUERY", v2Code: "QUERY_KEY_UNKNOWN"},
		{v1: "state=open", v2: "state=open", narrows: true},
		{v1: "state=answered", v2: "state=answered", narrows: true},
		{v1: "thread=1", v2: "include=thread"},
	},
}

// TestEachThreadRouteTakesEachFilterItsV1PageTakes holds each /api/v2 thread route to the filters
// of its /api/v1 order=activity page: the keys parseThreadPage reads are the five this file lists,
// and each pair of key and value that a page reads (threadFilters) is sent to both versions at its
// /api/v2 key and value, and selects the same threads in the same order, page by page, or is
// refused by both: person=none on comments, which /api/v1 refuses and /api/v2 has no value for,
// and person on asks, which neither version takes.
func TestEachThreadRouteTakesEachFilterItsV1PageTakes(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile("thread_pages.go")
	if err != nil {
		t.Fatalf("read thread_pages.go: %v", err)
	}
	read := regexp.MustCompile(`for _, key := range \[\]string\{([^}]*)\}`).FindStringSubmatch(string(source))
	if read == nil {
		t.Fatal("thread_pages.go holds no loop over the keys parseThreadPage reads")
	}
	var keys []string
	for _, quoted := range regexp.MustCompile(`"([a-z]+)"`).FindAllStringSubmatch(read[1], -1) {
		keys = append(keys, quoted[1])
	}
	if !slices.Equal(keys, threadPageKeys) {
		t.Fatalf("parseThreadPage reads the keys %v, and this test lists %v: decide each new key for /api/v2 in threadFilters", keys, threadPageKeys)
	}
	for route, filters := range threadFilters {
		for _, key := range threadPageKeys {
			if !slices.ContainsFunc(filters, func(filter threadFilter) bool { return strings.HasPrefix(filter.v1, key+"=") }) {
				t.Errorf("the %s page reads %s, and threadFilters holds no pair of it", route, key)
			}
		}
	}

	f := newThreadsV2Fixture(t)
	for _, route := range threadsRoutes {
		all := f.v1Walk(t, route, "", 3, "")
		if len(all) < 10 {
			t.Fatalf("the fixture's %s page holds %d threads, want 10 or more", route.name, len(all))
		}
		requireThreads(t, "positions issued by v2", f.v2Page(t, route, "limit=100").refs(t), all)
		replace := strings.NewReplacer("{pos}", all[4].position(), "{doc}", f.document)
		for _, filter := range threadFilters[route.name] {
			t.Run(route.name+" "+filter.v1, func(t *testing.T) {
				v1, v2 := replace.Replace(filter.v1), replace.Replace(filter.v2)
				if filter.v1Code != "" {
					refused := listRead(t, f.handler, route.v1Target(f.key)+"?order=activity&"+v1, listReadOptions{})
					if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != filter.v1Code {
						t.Errorf("/api/v1 %s?%s answered %d %s %s, want 400 %s", route.name, v1, refused.Code, code, text, filter.v1Code)
					}
					refused = f.v2Read(t, route, v2, listReadOptions{})
					if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != filter.v2Code {
						t.Errorf("GET %s?%s answered %d %s %s, want 400 %s", route.v2Target(f.key), v2, refused.Code, code, text, filter.v2Code)
					}
					return
				}
				key, value, _ := strings.Cut(v1, "=")
				switch key {
				case "limit":
					var want []threadRef
					for _, row := range pageJSON(t, f.handler, route.v1Target(f.key), "&"+v1).Threads {
						want = append(want, threadRef{pageThreadID(route.name, row), row["last_activity_at"].(string)})
					}
					requireThreads(t, v2, f.v2Page(t, route, v2).refs(t), want)
				case "before":
					want := f.v1Walk(t, route, "", 3, value)
					requireThreads(t, v2, f.v2Walk(t, route, "", 3, value), want)
					if len(want) == 0 || len(want) >= len(all) {
						t.Errorf("%s selects %d of the %d threads, want some of them", v1, len(want), len(all))
					}
				default:
					query := ""
					if key != "order" {
						query = "&" + v1
					}
					want := f.v1Walk(t, route, query, 3, "")
					requireThreads(t, v2, f.v2Walk(t, route, v2, 3, ""), want)
					if filter.narrows && (len(want) == 0 || len(want) >= len(all)) {
						t.Errorf("%s selects %d of the %d threads, want some of them", v1, len(want), len(all))
					}
				}
			})
		}
	}
}

// itemRead is the /api/v2 read of the thread whose first entry is id, as its own route answers
// it: a comment or a message with its replies beside it, and an ask as the issue's list of asks
// answers it with its thread, which asks holds by id.
func (f *threadsV2Fixture) itemRead(t *testing.T, route threadsRoute, id string, asks map[string]map[string]any) map[string]any {
	t.Helper()
	if route.name == "asks" {
		row, held := asks[id]
		if !held {
			t.Fatalf("GET /api/v2/issues/%s/asks?include=thread lists no ask %s", f.key, id)
		}
		return row
	}
	var read map[string]any
	target := "/api/v2/" + route.name + "/" + id
	if err := json.Unmarshal(treesRequest(t, f.handler, target, true).Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET %s: %v", target, err)
	}
	// The read of one comment also places the block its anchor names (anchor_block), as the read of
	// one ask places its anchor, which no list of comments, no thread page and no list of asks does.
	delete(read, "anchor_block")
	return read
}

// TestTheV2ThreadRoutesAnswerTheV1ActivityPagesThreads: each thread route answers the threads, and
// the order, that the /api/v1 page of its list answers under the same filters, page by page with
// before, however many threads a page holds; the /api/v1 page takes no after, so a route's after,
// and its after with a before, keep the threads that walk answers strictly above the position, and
// strictly between the two; with_person=none on messages and with_person=false on comments, which
// /api/v1 does not offer, keep the threads of the unfiltered walk whose item carries that value,
// and the filter takes the value true where /api/v1's person=in keeps the thread and false where
// person=none does; the daemon's own message threads carry null; the first entry and the replies
// of each item equal the /api/v2 read of that comment, message or ask. Each answer is held to the
// committed /api/v2 document, as the route tour holds one.
func TestTheV2ThreadRoutesAnswerTheV1ActivityPagesThreads(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	for _, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			all := f.v1Walk(t, route, "", 100, "")
			ties := 0
			for index := 1; index < len(all); index++ {
				if all[index].at == all[index-1].at {
					ties++
				}
			}
			if len(all) < 10 || ties < 2 {
				t.Fatalf("the fixture's %s page holds %d threads and %d ties of their last activity, want 10 or more and 2 or more", route.name, len(all), ties)
			}
			sets := f.sets(route)

			t.Run("the same threads in the same order under every filter", func(t *testing.T) {
				for _, set := range sets {
					want := f.v1Walk(t, route, set.v1, 2, "")
					if set.v1 != "" && set.v1 != "&thread=1" && (len(want) == 0 || len(want) >= len(all)) {
						t.Errorf("%s selects %d of the %d threads, want some of them", set.v1, len(want), len(all))
					}
					for _, limit := range []int{2, 4, 100} {
						requireThreads(t, fmt.Sprintf("%s %s at %d a page", route.name, set.v2, limit), f.v2Walk(t, route, set.v2, limit, ""), want)
					}
				}
			})

			t.Run("after, and after with a before, under no filter and under one", func(t *testing.T) {
				requireThreads(t, "positions issued by v2", f.v2Page(t, route, "limit=100").refs(t), all)
				for _, set := range []threadsSet{sets[0], sets[3]} {
					filtered := f.v1Walk(t, route, set.v1, 100, "")
					for _, older := range []int{0, 3, 5, 8} {
						var want []threadRef
						for _, ref := range filtered {
							if ref.newerThan(all[older]) {
								want = append(want, ref)
							}
						}
						after := joinQuery(set.v2, "after="+url.QueryEscape(all[older].position()))
						requireThreads(t, route.name+" "+after, f.v2Walk(t, route, after, 3, ""), want)
					}
					for _, window := range [][2]int{{1, 4}, {0, 9}, {3, 5}} {
						newer, older := all[window[0]], all[window[1]]
						var want []threadRef
						for _, ref := range filtered {
							if ref.newerThan(older) && newer.newerThan(ref) {
								want = append(want, ref)
							}
						}
						after := joinQuery(set.v2, "after="+url.QueryEscape(older.position()))
						requireThreads(t, route.name+" "+after+" before "+newer.position(), f.v2Walk(t, route, after, 2, newer.position()), want)
					}
				}
			})

			if route.name == "asks" {
				t.Run("an ask carries no with_person", func(t *testing.T) {
					for _, row := range f.v2Page(t, route, "limit=100").Items {
						if _, held := row["with_person"]; held {
							t.Fatalf("the ask %v carries a with_person member", row["id"])
						}
					}
				})
			} else {
				t.Run("with_person is the member the filter selects by", func(t *testing.T) {
					page := f.v2Page(t, route, "limit=100")
					members := map[string]string{}
					for _, row := range page.Items {
						id := row["id"].(string)
						if _, held := row["with_person"]; !held {
							t.Fatalf("thread %s carries no with_person member: %.300v", id, row)
						}
						members[id] = personMember(row)
						if want := f.member[route.name][id]; members[id] != want {
							t.Errorf("thread %s carries with_person %s, want %s", id, members[id], want)
						}
					}
					values := []string{"true", "false"}
					if route.name == "messages" {
						values = append(values, "none")
					}
					for _, value := range values {
						// The filter keeps the threads of the unfiltered walk whose item carries the value.
						var want []threadRef
						for _, ref := range all {
							if members[ref.id] == value {
								want = append(want, ref)
							}
						}
						if len(want) == 0 {
							t.Fatalf("the fixture holds no %s thread with with_person %s", route.name, value)
						}
						requireThreads(t, "with_person="+value, f.v2Walk(t, route, "with_person="+value, 3, ""), want)
					}
					// The values /api/v1 offers keep the threads that carry true and false.
					requireThreads(t, "person=in", f.v1Walk(t, route, "&person=in", 100, ""), f.v2Walk(t, route, "with_person=true", 100, ""))
					if route.name == "messages" {
						requireThreads(t, "person=none", f.v1Walk(t, route, "&person=none", 100, ""), f.v2Walk(t, route, "with_person=false", 100, ""))
					}
				})
			}

			t.Run("each item is the /api/v2 read of its thread", func(t *testing.T) {
				include := ""
				asks := map[string]map[string]any{}
				if route.name == "asks" {
					include = "include=thread"
					listed := treesRequest(t, f.handler, "/api/v2/issues/"+f.key+"/asks?include=thread&limit=20", true)
					var read struct {
						Items []map[string]any `json:"items"`
					}
					if err := json.Unmarshal(listed.Body.Bytes(), &read); err != nil {
						t.Fatalf("decode the issue's asks: %v", err)
					}
					for _, row := range read.Items {
						asks[row["id"].(string)] = row
					}
				}
				page := f.v2PageWith(t, route, joinQuery("limit=100", include), listReadOptions{trees: true})
				if len(page.Items) != len(all) {
					t.Fatalf("the page holds %d threads, want %d", len(page.Items), len(all))
				}
				for _, row := range page.Items {
					id := row["id"].(string)
					if at, _ := row["last_activity_at"].(string); !pageTimeForm.MatchString(at) {
						t.Errorf("thread %s carries last_activity_at %q, want UTC with six fractional digits", id, at)
					}
					got := maps.Clone(row)
					delete(got, "last_activity_at")
					delete(got, "with_person")
					if want := f.itemRead(t, route, id, asks); !reflect.DeepEqual(got, want) {
						gotJSON, _ := json.Marshal(got)
						wantJSON, _ := json.Marshal(want)
						t.Errorf("thread %s\n got: %.1500s\nwant: %.1500s", id, gotJSON, wantJSON)
					}
				}
				if route.name == "asks" {
					for _, member := range []string{"opened_event_id", "ref"} {
						if _, held := page.Items[0][member]; !held {
							t.Errorf("an ask of the page carries no %s", member)
						}
					}
					without := f.v2Page(t, route, "limit=1").Items[0]
					if _, held := without["thread"]; held {
						t.Error("an ask of a page without include=thread carries a thread")
					}
				}
			})
		})
	}
}

// TestTheV2ThreadRouteTotalCountsTheSelectedThreads: total is the count of the threads the filters
// and the position select, whatever limit and offset the page holds: under each filter, before each
// thread and after each thread and between two, under a filter and a position together, with an
// offset inside the selection and past its end, and with a before at the oldest thread (an empty
// page and total 0). limit and offset are the page's own, and an offset applies after the filters
// and the position.
func TestTheV2ThreadRouteTotalCountsTheSelectedThreads(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	for _, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			all := f.v1Walk(t, route, "", 100, "")
			requireThreads(t, "positions issued by v2", f.v2Page(t, route, "limit=100").refs(t), all)
			n := len(all)
			sets := f.sets(route)
			total := func(what, query string, want []threadRef, limit, offset int) {
				t.Helper()
				page := f.v2Page(t, route, joinQuery(query, "limit="+strconv.Itoa(limit), "offset="+strconv.Itoa(offset)))
				start := min(offset, len(want))
				requireThreads(t, what, page.refs(t), want[start:min(start+limit, len(want))])
				if page.Total != len(want) || page.Limit != limit || page.Offset != offset {
					t.Errorf("%s: total %d, limit %d, offset %d, want %d, %d, %d", what, page.Total, page.Limit, page.Offset, len(want), limit, offset)
				}
			}

			for _, set := range sets {
				total("under "+set.v2, set.v2, f.v1Walk(t, route, set.v1, 100, ""), 2, 0)
			}
			for index, ref := range all {
				newer, older := all[:index], all[index+1:]
				total("before thread "+strconv.Itoa(index), "before="+url.QueryEscape(ref.position()), older, 1, 0)
				total("after thread "+strconv.Itoa(index), "after="+url.QueryEscape(ref.position()), newer, 1, 0)
			}
			for _, window := range [][2]int{{0, n - 1}, {1, 4}, {3, 5}, {4, 4}, {6, 2}} {
				query := joinQuery("after="+url.QueryEscape(all[window[1]].position()), "before="+url.QueryEscape(all[window[0]].position()))
				var want []threadRef
				if window[0] < window[1] {
					want = all[window[0]+1 : window[1]]
				}
				total("between "+strconv.Itoa(window[0])+" and "+strconv.Itoa(window[1]), query, want, 2, 0)
			}
			for _, set := range []threadsSet{sets[0], sets[3]} {
				filtered := f.v1Walk(t, route, set.v1, 100, "")
				if len(filtered) < 4 {
					t.Fatalf("%s selects %d threads, want 4 or more", set.v1, len(filtered))
				}
				middle := filtered[len(filtered)/2]
				before := slices.DeleteFunc(slices.Clone(filtered), func(ref threadRef) bool { return !middle.newerThan(ref) })
				after := slices.DeleteFunc(slices.Clone(filtered), func(ref threadRef) bool { return !ref.newerThan(middle) })
				total(set.v2+" before a thread", joinQuery(set.v2, "before="+url.QueryEscape(middle.position())), before, 2, 0)
				total(set.v2+" after a thread", joinQuery(set.v2, "after="+url.QueryEscape(middle.position())), after, 2, 0)
				total(set.v2+" before a thread, from an offset", joinQuery(set.v2, "before="+url.QueryEscape(middle.position())), before, 2, 1)
			}
			for _, offset := range []int{0, 1, 2, n - 1, n, n + 4} {
				total("offset "+strconv.Itoa(offset), "", all, 3, offset)
			}
			total("an offset past the end of a filter", sets[3].v2, f.v1Walk(t, route, sets[3].v1, 100, ""), 3, n)

			nothing := f.v2Page(t, route, "before="+url.QueryEscape(all[n-1].position()))
			if len(nothing.Items) != 0 || nothing.Total != 0 || nothing.Items == nil {
				t.Errorf("a before at the oldest thread answered %d items and total %d, want an empty list and total 0", len(nothing.Items), nothing.Total)
			}
		})
	}
}

// refusedAs fails t unless response is the refusal status with code, whose text names each of
// mentions.
func refusedAs(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string, mentions ...string) {
	t.Helper()
	got, text := refusalOf(t, response)
	if response.Code != status || got != code {
		t.Errorf("%s answered %d %s %s, want %d %s", what, response.Code, got, text, status, code)
		return
	}
	for _, mention := range mentions {
		if !strings.Contains(text, mention) {
			t.Errorf("%s answered %q, which does not name %q", what, text, mention)
		}
	}
}

func TestV2ThreadPagesRejectFabricatedPositions(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	other := createInteractionIssue(t, f.handler, "OTHR", "Another issue with thread routes", "A second visible issue.")
	for index, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			page := f.v2Page(t, route, "limit=3").refs(t)
			if len(page) != 3 || !page[0].newerThan(page[1]) || !page[1].newerThan(page[2]) {
				t.Fatalf("need three distinct positions in descending order, got %v", page)
			}
			issued := page[1]
			stamp, err := time.Parse(threadActivityTime, issued.at)
			if err != nil {
				t.Fatalf("parse served timestamp %q: %v", issued.at, err)
			}
			wrongRoute := threadsRoutes[(index+1)%len(threadsRoutes)]
			foreign := f.v2Page(t, wrongRoute, "limit=1").refs(t)[0]
			fabricated := map[string]string{
				"unknown ID below newest": issued.at + ",00000000-0000-0000-0000-000000000001",
				"wrong time for real ID":  stamp.Add(-time.Microsecond).Format(threadActivityTime) + "," + issued.id,
				"position of other route": foreign.position(),
			}
			for _, param := range []string{"before", "after"} {
				t.Run(param, func(t *testing.T) {
					query := param + "=" + url.QueryEscape(issued.position())
					accepted := f.v2Page(t, route, query).refs(t)
					if len(accepted) == 0 {
						t.Fatalf("issuing route returned an empty page for %s", query)
					}
					want := page[0]
					if param == "before" {
						want = page[2]
					}
					if accepted[0] != want {
						t.Errorf("%s starts with %v, want %v", query, accepted[0], want)
					}
					for name, position := range fabricated {
						query := param + "=" + url.QueryEscape(position)
						for _, options := range []listReadOptions{{}, {etag: "*"}} {
							response := f.v2Read(t, route, query, options)
							if response.Code != http.StatusBadRequest {
								t.Errorf("%s with If-None-Match %q answered %d, want 400", name, options.etag, response.Code)
								continue
							}
							refusedAs(t, name, response, http.StatusBadRequest, "POSITION_INVALID", param, "last_activity_at,id")
							if etag := response.Header().Get("ETag"); etag != "" {
								t.Errorf("%s answered an ETag %q for an invalid position", name, etag)
							}
						}
					}
					crossed := listRead(t, f.handler, route.v2Target(other.Key)+"?"+query, listReadOptions{})
					refusedAs(t, "position of other issue", crossed, http.StatusBadRequest, "POSITION_INVALID", param, "last_activity_at,id")
				})
			}
		})
	}
}

func TestV2AskThreadPositionSurvivesAnswerReplacement(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	route := threadsRoute{"asks", "ask-threads"}
	ask := createPartAsk(t, f.handler, f.key, "May an answer be replaced?")
	original := answerSearchAsk(t, f.handler, ask.ID, map[string]any{"text": "First answer."})
	written := f.v2Page(t, route, "limit=1").refs(t)[0]
	if written.id != ask.ID || written.at != original.At.UTC().Format(threadActivityTime) {
		t.Fatalf("route wrote %v, want the answer time of ask %s", written, ask.ID)
	}
	answerSearchAsk(t, f.handler, ask.ID, map[string]any{
		"text": "Replacement answer.", "expected_answer_at": original.At,
	})
	moved := f.v2Page(t, route, "limit=1").refs(t)[0]
	if moved.id != ask.ID || !moved.newerThan(written) {
		t.Fatalf("route wrote %v after replacement, want ask %s above %v", moved, ask.ID, written)
	}
	page := f.v2Page(t, route, "after="+url.QueryEscape(written.position()))
	requireThreads(t, "page above the replaced answer", page.refs(t), []threadRef{moved})
}

func TestV2PostThreadPositionsSurviveSoftDelete(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	posts := []struct {
		route threadsRoute
		id    string
	}{
		{threadsRoute{"comments", "comment-threads"}, f.writeComment(t, "A comment to delete", "alice", nil, 200)},
		{threadsRoute{"messages", "message-threads"}, seedPageMessage(t, f.database, f.key, alice, nil, nil, 200)},
	}
	for _, post := range posts {
		t.Run(post.route.name, func(t *testing.T) {
			written := f.v2Page(t, post.route, "limit=1").refs(t)[0]
			if written.id != post.id {
				t.Fatalf("route wrote %v, want the post %s", written, post.id)
			}
			response := dispatchRequest(t, f.handler, http.MethodDelete, "/api/v2/"+post.route.name+"/"+post.id, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("soft delete: %d %s, want 200", response.Code, response.Body.String())
			}
			current := f.v2Page(t, post.route, "limit=100").refs(t)
			if len(current) < 2 || current[0] != written {
				t.Fatalf("the deleted post lost its position %v: %v", written, current)
			}
			page := f.v2Page(t, post.route, "limit=100&before="+url.QueryEscape(written.position()))
			requireThreads(t, "page below the deleted post", page.refs(t), current[1:])
		})
	}
}

func TestV2ThreadPagesHidePrivateIssues(t *testing.T) {
	t.Parallel()
	fixture := newSightFixture(t)
	for _, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			target := route.v2Target(fixture.hidden.issue)
			visible := dispatchRequest(t, fixture.rig.handler, http.MethodGet, target, nil, sightControl)
			etag := listETagOf(t, visible, target)
			hidden := listRead(t, fixture.rig.handler, target, listReadOptions{login: sightOutsider, etag: etag})
			refusedAs(t, target, hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
			if hidden.Header().Get("ETag") != "" || strings.Contains(hidden.Body.String(), `"items"`) {
				t.Fatalf("hidden issue answered page metadata: %d %s", hidden.Code, hidden.Body.String())
			}
		})
	}
}

// TestTheV2ThreadRoutesRefuseWhatTheyCannotAnswer: a limit of 0 and of 101 is 400 INVALID_LIMIT
// naming the bound; a position that is no time and lower-case id the route wrote, in before and in
// after, is 400 POSITION_INVALID naming the parameter and last_activity_at,id; an after above the
// newest thread of the issue on the route, whatever the filters select, is the same refusal, and one
// the route wrote for a thread that has since left what a filter selects is answered 200; a
// with_person that is no value of the route is 400 INVALID_QUERY naming its values, and with_person
// on ask-threads, person, thread and order everywhere and the keys another route takes are 400
// QUERY_KEY_UNKNOWN; an empty author and a repeated one are 400 INVALID_QUERY; a missing issue is
// 404 ISSUE_NOT_FOUND. As_of is 400 QUERY_KEY_UNKNOWN, and a read-only token that carries a cut is
// 403 AS_OF_TOKEN_NOT_SERVED, as every /api/v2 read that answers no cut refuses them, at the head
// of the route's chain (asOfGate, refuseLimitedToken), and neither request runs a statement of
// the route's handler, as TestAPastTimeThreadListRefusesAPageOfThreads counts them.
func TestTheV2ThreadRoutesRefuseWhatTheyCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	for _, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			all := f.v2Page(t, route, "limit=100").refs(t)
			newest := all[0]
			refuse := func(what, query string, status int, code string, mentions ...string) {
				t.Helper()
				refusedAs(t, "GET "+route.v2Target(f.key)+"?"+query+" ("+what+")", f.v2Read(t, route, query, listReadOptions{}), status, code, mentions...)
			}
			unknownKey := func(key string) {
				t.Helper()
				response := f.v2Read(t, route, key+"=1", listReadOptions{})
				if body := decodeBody[queryKeyUnknownBody](t, response); response.Code != http.StatusBadRequest || body.Code != "QUERY_KEY_UNKNOWN" || body.Key != key {
					t.Errorf("GET %s?%s=1 answered %d %s, want 400 QUERY_KEY_UNKNOWN naming %s", route.v2Target(f.key), key, response.Code, response.Body.String(), key)
				}
			}

			for _, limit := range []string{"0", "101"} {
				refuse("a limit outside 1 to 100", "limit="+limit, http.StatusBadRequest, "INVALID_LIMIT", "1 to 100")
			}
			stamp, id := all[3].at, all[3].id
			for _, param := range []string{"before", "after"} {
				for what, position := range map[string]string{
					"a time and no id":        stamp,
					"a time and a comma":      stamp + ",",
					"an upper-case id":        stamp + "," + strings.ToUpper(id),
					"text after the position": stamp + "," + id + ",extra",
					"an id and no time":       id,
					"no position":             "",
					"a word":                  "yesterday",
					"a position's id first":   id + "," + stamp,
					"a urn for the id":        stamp + ",urn:uuid:" + id,
				} {
					refuse(what+" in "+param, param+"="+url.QueryEscape(position), http.StatusBadRequest, "POSITION_INVALID", param, "last_activity_at,id")
				}
			}

			// An after above the newest thread, which no position the route wrote is.
			future := "2099-01-01T00:00:00.000000Z," + id
			refuse("an after in the future", "after="+url.QueryEscape(future), http.StatusBadRequest, "POSITION_INVALID", "after", "last_activity_at,id")
			refuse("an after at the newest time with a larger id", "after="+url.QueryEscape(newest.at+",ffffffff-ffff-ffff-ffff-ffffffffffff"),
				http.StatusBadRequest, "POSITION_INVALID", "after")
			refuse("an after in the future, under a filter", joinQuery(f.sets(route)[1].v2, "after="+url.QueryEscape(future)),
				http.StatusBadRequest, "POSITION_INVALID", "after")
			refuse("an after in the future beside a before", "before="+url.QueryEscape(all[2].position())+"&after="+url.QueryEscape(future),
				http.StatusBadRequest, "POSITION_INVALID", "after")
			if atNewest := f.v2Page(t, route, "after="+url.QueryEscape(newest.position())); len(atNewest.Items) != 0 || atNewest.Total != 0 {
				t.Errorf("an after at the newest thread answered %d items and total %d, want none: the route wrote that position", len(atNewest.Items), atNewest.Total)
			}

			refuse("a before in the future", "before="+url.QueryEscape(future), http.StatusBadRequest, "POSITION_INVALID", "before", "last_activity_at,id")

			refuse("an empty author", "author=", http.StatusBadRequest, "INVALID_QUERY", "author")
			refuse("a repeated author", "author=alice&author=bob", http.StatusBadRequest, "INVALID_QUERY", "author")
			for _, key := range []string{"person", "thread", "order", "zz_undeclared"} {
				unknownKey(key)
			}
			switch route.name {
			case "comments":
				refuse("with_person that is no value", "with_person=maybe", http.StatusBadRequest, "INVALID_QUERY", "with_person", "true", "false")
				refuse("with_person=none, which a comment thread has no value for", "with_person=none", http.StatusBadRequest, "INVALID_QUERY", "with_person")
				refuse("with_person twice", "with_person=true&with_person=false", http.StatusBadRequest, "INVALID_QUERY", "with_person")
				for _, key := range []string{"state", "include"} {
					unknownKey(key)
				}
			case "messages":
				refuse("with_person that is no value", "with_person=maybe", http.StatusBadRequest, "INVALID_QUERY", "with_person", "true", "false", "none")
				for _, key := range []string{"artifact", "state", "include"} {
					unknownKey(key)
				}
			case "asks":
				for _, key := range []string{"with_person", "artifact"} {
					unknownKey(key)
				}
				refuse("a state the route has no value for", "state=resolved", http.StatusBadRequest, "INVALID_QUERY", "state")
				refuse("an include the route has no value for", "include=mark", http.StatusBadRequest, "INVALID_QUERY", "include")
			}

			missing := listRead(t, f.handler, "/api/v2/issues/NOPE-404/"+route.v2, listReadOptions{})
			refusedAs(t, "GET /api/v2/issues/NOPE-404/"+route.v2, missing, http.StatusNotFound, "ISSUE_NOT_FOUND")
			missing = listRead(t, f.handler, "/api/v2/issues/NOPE-404/"+route.v2+"?limit=1&after="+url.QueryEscape(future), listReadOptions{})
			refusedAs(t, "GET /api/v2/issues/NOPE-404/"+route.v2+" with an after in the future", missing, http.StatusNotFound, "ISSUE_NOT_FOUND")
		})
	}

	t.Run("a position the route wrote for a thread that has left a filter's set", func(t *testing.T) {
		f := newThreadsV2Fixture(t)
		leave := map[string]struct {
			filter string
			change func(id string)
		}{
			"comments": {"with_person=false", func(id string) { f.writeComment(t, "A person's reply", "alice", map[string]any{"reply_to": id}, 200) }},
			"messages": {"with_person=false", func(id string) {
				seedPageMessage(t, f.database, f.key, model.Actor{Kind: "user", ID: "alice"}, &id, nil, 200)
			}},
			"asks": {"state=open", func(id string) { answerSearchAsk(t, f.handler, id, map[string]any{"text": "Answered."}) }},
		}
		for _, route := range threadsRoutes {
			filtered := f.v2Page(t, route, joinQuery(leave[route.name].filter, "limit=1"))
			if len(filtered.Items) != 1 {
				t.Fatalf("%s selects no thread of the fixture", leave[route.name].filter)
			}
			written := filtered.refs(t)[0]
			leave[route.name].change(written.id)
			nowSelected := f.v2Page(t, route, leave[route.name].filter+"&limit=100").refs(t)
			if slices.ContainsFunc(nowSelected, func(ref threadRef) bool { return ref.id == written.id }) {
				t.Fatalf("thread %s is still selected by %s after the entry that takes it out of the set", written.id, leave[route.name].filter)
			}
			for _, ref := range nowSelected {
				if ref.newerThan(written) {
					t.Fatalf("a thread %s of %s stands above the position %s, which the case needs to be the newest it selects", ref.id, leave[route.name].filter, written.position())
				}
			}
			after := f.v2Page(t, route, joinQuery(leave[route.name].filter, "after="+url.QueryEscape(written.position())))
			if len(after.Items) != 0 || after.Total != 0 {
				t.Errorf("%s with the after of a thread that left it answered %d items and total %d, want 200 and none", leave[route.name].filter, len(after.Items), after.Total)
			}
			before := f.v2Page(t, route, joinQuery(leave[route.name].filter, "limit=100", "before="+url.QueryEscape(written.position())))
			requireThreads(t, "before the thread that left the filter", before.refs(t), nowSelected)
		}
	})

	t.Run("a past time", func(t *testing.T) {
		database := storetest.Open(t)
		counter := &roundTrips{}
		traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
			store: traced,
			// The caller's identity is resolved on the untraced pool, so the count is the request's
			// own statements and not the sign-in lookup every request makes.
			identity: headerIdentity(database),
			settle:   time.Hour,
		})
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASOP", "name": "The thread routes"}, "alice")
		issue := asOfIssue(t, handler, map[string]any{"project": "ASOP", "title": "An issue whose threads are paged"})
		safeHorizon(t, served)
		cut := databaseCut(t, database)
		for _, route := range threadsRoutes {
			target := route.v2Target(issue.Key)
			if present := listRead(t, handler, target, listReadOptions{}); present.Code != http.StatusOK {
				t.Fatalf("GET %s at the present: status=%d body=%s, want 200", target, present.Code, present.Body.String())
			}
			counter.take()
			past := listRead(t, handler, withAsOf(t, target, cut), listReadOptions{counted: true})
			counted := counter.take()
			if body := decodeBody[queryKeyUnknownBody](t, past); past.Code != http.StatusBadRequest || body.Code != "QUERY_KEY_UNKNOWN" || body.Key != asOfParameter {
				t.Errorf("GET %s as of the cut: status=%d body=%s, want 400 QUERY_KEY_UNKNOWN naming as_of", target, past.Code, past.Body.String())
			}
			if ran := slices.DeleteFunc(counted, func(statement string) bool { return strings.TrimSpace(statement) == "select now()" }); len(ran) > 0 {
				t.Errorf("GET %s as of the cut ran %d statements, want none: the handler read before it refused the cut:\n%s",
					target, len(ran), strings.Join(roundTripLines(ran), "\n"))
			}
		}
	})

	t.Run("a read-only token that carries a cut", func(t *testing.T) {
		database := storetest.Open(t)
		counter := &roundTrips{}
		traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
		rig := newBrokerTokenRigOn(t, testServerOptions{store: traced, identity: headerIdentity(database), settle: time.Hour})
		asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASOT", "name": "The thread routes"}, "alice")
		issue := asOfIssue(t, rig.handler, map[string]any{"project": "ASOT", "title": "An issue whose threads are read at a cut"})
		caller := newBrokerCaller(t)
		cut := asof.CutAt(databaseClock(t, rig.database).Add(-time.Hour))
		const token = "a-cut-token-at-the-thread-routes"
		sayCutToken(t, rig, caller, token, cut)
		const uncut = "the-same-token-with-no-cut-at-the-thread-routes"
		control := ciphertokentest.NarrowedAnswers(t, caller.jkt, brokerTestSession, time.Now().Add(time.Hour).Unix())["machine-login"]
		control.Person = brokerTestPerson
		rig.broker.Says(uncut, control)
		for _, route := range threadsRoutes {
			target := route.v2Target(issue.Key)
			counted := func(token string) (*httptest.ResponseRecorder, []string) {
				request := caller.presenting(t, http.MethodGet, target, token, nil)
				request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
				counter.take()
				response := rig.serve(request)
				return response, slices.DeleteFunc(counter.take(), func(statement string) bool { return proofInsert.MatchString(statement) })
			}
			response, ran := counted(token)
			if why := cutTokenRefusalDifference(response, cut, "GET "+route.v2Pattern()); why != "" {
				t.Errorf("GET %s under a token cut at %s %s, want 403 %s %q", target, cut, why, apicode.AsOfTokenNotServed.Name(), cutTokenRefusal(cut, "GET "+route.v2Pattern()))
			}
			if len(ran) > 0 {
				t.Errorf("GET %s under a token cut at %s ran %d statements besides the spending of its proof, want none:\n%s", target, cut, len(ran), strings.Join(roundTripLines(ran), "\n"))
			}
			// The same token with no cut reads the route: the cut is what refuses it.
			if response, _ := counted(uncut); response.Code != http.StatusOK {
				t.Errorf("GET %s under the token with no cut: status=%d body=%s, want 200", target, response.Code, response.Body.String())
			}
		}
	})
}

// TestTheV2ThreadRoutesAnswer304OnTheirETag: each route answers its page under an ETag that each
// parameter moves (limit, offset, before, after, author, and the route's with_person, artifact,
// state and include), that a new thread and a new reply in an old one move, and that a reader
// who repeats the request holding it is answered 304 for, with no body, the ETag and the Vary lines
// again. The validator of another request answers the whole page under its own. A comment
// thread's validator moves with a delivery claim that appends no event, as the comment list's does,
// and none of the three is the validator of the other's reading with or without display trees.
func TestTheV2ThreadRoutesAnswer304OnTheirETag(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	for _, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			all := f.v2Page(t, route, "limit=100").refs(t)
			position := url.QueryEscape(all[4].position())
			common := []string{"limit=3", "offset=1", "before=" + position, "after=" + position, "author=alice"}
			var own []string
			switch route.name {
			case "comments":
				own = []string{"with_person=true", "with_person=false", "artifact=" + f.document}
			case "messages":
				own = []string{"with_person=true", "with_person=false", "with_person=none"}
			default:
				own = []string{"state=open", "state=answered", "include=thread"}
			}
			queries := append([]string{""}, append(common, own...)...)
			etags := map[string]string{}
			bodies := map[string]string{}
			seen := map[string]string{}
			trees := listReadOptions{trees: true}
			for _, query := range queries {
				response := f.v2Read(t, route, query, trees)
				etag := listETagOf(t, response, query)
				if other, shared := seen[etag]; shared {
					t.Errorf("%q and %q share the ETag %s", query, other, etag)
				}
				seen[etag], etags[query], bodies[query] = query, etag, response.Body.String()
				requireListVary(t, response, query)
				repeated := f.v2Read(t, route, query, listReadOptions{trees: true, etag: etag})
				requireNotModified(t, repeated, etag, "GET "+route.v2Target(f.key)+"?"+query+" holding its ETag")
				requireListVary(t, repeated, query+" holding its ETag")
				if gzipped := f.v2Read(t, route, query, listReadOptions{trees: true, gzip: true}); gzipped.Header().Get("ETag") != etag {
					t.Errorf("%q answers the ETag %s to a reader that takes gzip, and %s to one that takes none", query, gzipped.Header().Get("ETag"), etag)
				}
				if query == "" {
					continue
				}
				// The validator of another request is no validator of this one.
				other := f.v2Read(t, route, query, listReadOptions{trees: true, etag: etags[""]})
				if other.Code != http.StatusOK || other.Header().Get("ETag") != etag || other.Body.String() != bodies[query] {
					t.Errorf("%q holding the ETag of the unparameterised page: status=%d ETag %s, want its own page under %s", query, other.Code, other.Header().Get("ETag"), etag)
				}
			}
			if plain := listETagOf(t, f.v2Read(t, route, "", listReadOptions{}), "the page with no display trees"); plain == etags[""] {
				t.Errorf("the page read with and without display trees carries one ETag, %s", plain)
			}

			target := route.v2Target(f.key)
			etag := etags[""]
			switch route.name {
			case "comments":
				root := f.writeComment(t, "A new thread", "alice", nil, 50)
				etag = requireMovedValidator(t, f.handler, target, etag, "a new comment")
				f.writeComment(t, "A reply to an old thread", "alice", map[string]any{"reply_to": all[3].id}, 51)
				etag = requireMovedValidator(t, f.handler, target, etag, "a new reply")
				seq := issueLastSeq(t, f.database, f.key)
				legionExec(t, f.database, `insert into comment_deliveries (comment_id,target,attempt,delivery,session_id,state,claimed_at)
  values ($1,'session:s1',1,'steer','s1','pending',now())`, root)
				if issueLastSeq(t, f.database, f.key) != seq {
					t.Fatal("the delivery claim appended an event")
				}
				requireMovedValidator(t, f.handler, target, etag, "a comment delivery claim")
			case "messages":
				seedPageMessage(t, f.database, f.key, model.Actor{Kind: "session", ID: authorSession()}, nil, nil, 50)
				etag = requireMovedValidator(t, f.handler, target, etag, "a new message")
				seedPageMessage(t, f.database, f.key, model.Actor{Kind: "user", ID: "alice"}, &all[3].id, nil, 51)
				requireMovedValidator(t, f.handler, target, etag, "a new reply")
			default:
				written := createPartAsk(t, f.handler, f.key, "A new question?").ID
				timeFixtureEntry(t, f.database, "asks", written, 50)
				etag = requireMovedValidator(t, f.handler, target, etag, "a new ask")
				reply := createThreadComment(t, f.handler, f.key, map[string]any{"body": "A reply in an old ask", "ask_id": all[3].id}, "alice")
				timeFixtureEntry(t, f.database, "comments", reply.ID, 51)
				requireMovedValidator(t, f.handler, target, etag, "a new reply")
			}
		})
	}
}

// TestAThreadRoutesNextPageIsReadFromItsLastItem: on each route, the before written from the last
// item of a page's last_activity_at and id, as they stand in the answer, reads the next page, to
// the end of the issue's threads, each thread once and each page's total the threads that follow
// the page before it; last_activity_at is written with six fractional digits and a Z, and the same
// time written with three fractional digits, or with an offset other than Z, is no position the
// route wrote, in before and in after: 400 POSITION_INVALID.
func TestAThreadRoutesNextPageIsReadFromItsLastItem(t *testing.T) {
	t.Parallel()
	f := newThreadsV2Fixture(t)
	for _, route := range threadsRoutes {
		t.Run(route.name, func(t *testing.T) {
			want := f.v1Walk(t, route, "", 100, "")
			const limit = 3
			page := f.v2Page(t, route, "limit=3")
			total := page.Total
			first := page
			var seen []threadRef
			for pages := 0; ; pages++ {
				if pages > len(want) {
					t.Fatalf("the walk has no end after %d pages", pages)
				}
				items := page.refs(t)
				for _, item := range items {
					if !pageTimeForm.MatchString(item.at) {
						t.Errorf("thread %s carries last_activity_at %q, want UTC with six fractional digits and Z", item.id, item.at)
					}
					if item.id != strings.ToLower(item.id) {
						t.Errorf("thread %s carries an id that is not in lower case", item.id)
					}
				}
				seen = append(seen, items...)
				if page.Total != total-(len(seen)-len(items)) {
					t.Errorf("the page after %d threads carries total %d, want the %d that follow them", len(seen)-len(items), page.Total, total-(len(seen)-len(items)))
				}
				if len(items) < limit {
					break
				}
				last := page.Items[len(page.Items)-1]
				before := last["last_activity_at"].(string) + "," + last["id"].(string)
				page = f.v2Page(t, route, "limit=3&before="+url.QueryEscape(before))
			}
			requireThreads(t, route.name+" read from each page's last item", seen, want)

			last := first.refs(t)[limit-1]
			parsed, err := time.Parse(threadActivityTime, last.at)
			if err != nil {
				t.Fatalf("last_activity_at %q is no time in the position's own form: %v", last.at, err)
			}
			threeDigits := last.at[:strings.LastIndex(last.at, ".")+4] + "Z"
			zone := parsed.In(time.FixedZone("", 2*3600)).Format("2006-01-02T15:04:05.000000-07:00")
			noOffset := parsed.Format("2006-01-02T15:04:05.000000") + "+00:00"
			for _, param := range []string{"before", "after"} {
				for what, written := range map[string]string{
					"three fractional digits": threeDigits,
					"another offset":          zone,
					"a +00:00 offset":         noOffset,
					"no fraction":             last.at[:strings.LastIndex(last.at, ".")] + "Z",
				} {
					refusedAs(t, param+" with "+what, f.v2Read(t, route, param+"="+url.QueryEscape(written+","+last.id), listReadOptions{}),
						http.StatusBadRequest, "POSITION_INVALID", param, "last_activity_at,id")
				}
			}
		})
	}
}
