//go:build testhooks

package issues_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	cvPerson = `{"kind":"user","id":"alice"}`
	cvAgent  = `{"kind":"session","id":"conversation-agent"}`

	cvPersonBySession = `{"kind":"user","id":"alice","act":{"session":"conversation-agent"}}`

	cvLongText = "We need a nightly export of the order table.\n\n" +
		"- one file per day\n- kept for a week\n- readable by the reporting job\n\n" +
		"```sh\nexport-orders --since yesterday --format csv\n```\n\n" +
		"The reporting job reads the files at 07:00."
)

var (
	cvAgentActor = model.Actor{Kind: "session", ID: "conversation-agent"}
	cvStart      = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
)

func cvAt(minute int) time.Time { return cvStart.Add(time.Duration(minute) * time.Minute) }

type cvSeed struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	project  string
	issue    string
}

func newCVSeed(t *testing.T, project, title string) cvSeed {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, project)
	return cvSeed{t: t, handler: handler, database: database, project: project, issue: apitest.CreateAtCutIssue(t, handler, project, title, nil)}
}

func (c cvSeed) comment(author, body string, at time.Time, replyTo string) string {
	c.t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(c.t, c.database, "a comment", `insert into comments (id, issue_key, author, body, created_at, reply_to)
		values ($1::uuid, $2, $3::jsonb, $4, $5, nullif($6, '')::uuid)`, id, c.issue, author, body, at, replyTo)
	return id
}

func (c cvSeed) askReply(author, body string, at time.Time, ask string) string {
	c.t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(c.t, c.database, "a reply to an ask", `insert into comments (id, issue_key, author, body, created_at, ask_id)
		values ($1::uuid, $2, $3::jsonb, $4, $5, $6::uuid)`, id, c.issue, author, body, at, ask)
	return id
}

func (c cvSeed) anchoredComment(author, body string, at time.Time, document, quote string) string {
	c.t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(c.t, c.database, "a comment on a document's text", `insert into comments (id, issue_key, author, body, created_at, anchor)
		values ($1::uuid, $2, $3::jsonb, $4, $5, jsonb_build_object('artifact_id', $6::text, 'quote', $7::text))`,
		id, c.issue, author, body, at, document, quote)
	return id
}

func (c cvSeed) spec() string {
	c.t.Helper()
	var id string
	if err := c.database.Pool.QueryRow(context.Background(), `select id::text from artifacts where issue_key = $1 and is_primary`, c.issue).Scan(&id); err != nil {
		c.t.Fatalf("read the spec of %s: %v", c.issue, err)
	}
	return id
}

func (c cvSeed) message(author, body string, at time.Time, inReplyTo string) string {
	c.t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(c.t, c.database, "a message", `insert into messages (id, issue_key, author, body, created_at, in_reply_to)
		values ($1::uuid, $2, $3::jsonb, $4, $5, nullif($6, '')::uuid)`, id, c.issue, author, body, at, inReplyTo)
	return id
}

func (c cvSeed) privateComment(body string, at time.Time, replyTo string) string {
	c.t.Helper()
	id := testserver.SeedAuthorOnlyComment(c.t, c.database, c.issue, model.Actor{Kind: "user", ID: "alice"}, body)
	apitest.SeedExec(c.t, c.database, "place the private comment", `update comments set created_at = $2, reply_to = nullif($3, '')::uuid where id = $1::uuid`,
		id, at, replyTo)
	return id
}

func (c cvSeed) ask(question string, at time.Time, labels ...string) model.Ask {
	c.t.Helper()
	options := make([]map[string]string, 0, len(labels))
	for _, label := range labels {
		options = append(options, map[string]string{"label": label})
	}
	ask := apitest.CreatePartAsk(c.t, c.handler, c.issue, question, options...)
	apitest.SeedExec(c.t, c.database, "date the ask", `update asks set created_at = $2 where id = $1::uuid`, ask.ID, at)
	return ask
}

func (c cvSeed) deletePost(table, id string) {
	c.t.Helper()
	apitest.SeedExec(c.t, c.database, "delete a post", `update `+table+` set deleted_at = statement_timestamp(), deleted_by = $2::jsonb, body = ''
		where id = $1::uuid`, id, cvPerson)
}

func (c cvSeed) constraint(standard string, at time.Time) string {
	c.t.Helper()
	id := uuid.NewString()
	testserver.WriteReasoningAs(c.t, c.database, c.issue, model.BrowserActor("alice"), *core.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
		Kind: graphstore.KindConstraint, Id: id, ParentKind: graphstore.KindIssue, ParentID: c.issue,
		Attributes: graphstore.ConstraintAttributes{Standard: standard, Reference: "the date and time format"},
	}))
	apitest.SeedExec(c.t, c.database, "date the constraint", `update graph_nodes set made_at = $2 where kind = $3 and id = $1`, id, at, graphstore.KindConstraint)
	return id
}

type cvNode struct {
	kind, parentKind, parentID string
	state                      string
	by                         model.Actor
	at                         time.Time
	text, rank                 string
	fields                     map[string]string
	serves                     []string
}

func (c cvSeed) node(n cvNode) string {
	c.t.Helper()
	id := uuid.NewString()
	if n.state == "" {
		n.state = graphstore.StateProposed
	}
	if n.by.Kind == "" {
		n.by = cvAgentActor
	}
	tuple := func(kind, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{FromKind: n.kind, FromID: id, Kind: kind, ToKind: toKind, ToID: toID,
			At: n.at, Who: n.by, SourceEvent: graphstore.NoEvent, Asserted: true}
	}
	tuples := []graphstore.Tuple{
		tuple("of_issue", graphstore.KindIssue, c.issue),
		tuple(graphstore.TuplePartOf, n.parentKind, n.parentID),
		tuple(graphstore.AttributeText, graphstore.KindValue, n.text),
	}
	if n.rank != "" {
		tuples = append(tuples, tuple("rank", graphstore.KindValue, n.rank))
	}
	for _, name := range slices.Sorted(maps.Keys(n.fields)) {
		tuples = append(tuples, tuple(name, graphstore.KindValue, n.fields[name]))
	}
	for _, served := range n.serves {
		tuples = append(tuples, tuple("serves", "requirement", served))
	}
	c.write([]graphstore.Node{{
		Kind: n.kind, ID: id, Supertag: n.kind, Visibility: graphstore.VisibilityProject, State: n.state, Project: c.project,
		Attributes: graphstore.NoAttributes{}, MadeAt: n.at, MadeBy: n.by, SourceEvent: graphstore.NoEvent,
	}}, tuples)
	return id
}

func (c cvSeed) restate(kind, id, state string, by model.Actor, at time.Time) {
	c.t.Helper()
	c.write([]graphstore.Node{{
		Kind: kind, ID: id, Supertag: kind, Visibility: graphstore.VisibilityProject, State: state, Project: c.project,
		Attributes: graphstore.NoAttributes{}, MadeAt: at, MadeBy: by, SourceEvent: graphstore.NoEvent, KeepsCause: true, Changed: true,
	}}, nil)
}

func (c cvSeed) value(kind, id, name, value string, at time.Time) {
	c.t.Helper()
	c.write(nil, []graphstore.Tuple{{FromKind: kind, FromID: id, Kind: name, ToKind: graphstore.KindValue, ToID: value,
		At: at, Who: cvAgentActor, SourceEvent: graphstore.NoEvent, Asserted: true}})
}

func (c cvSeed) write(nodes []graphstore.Node, tuples []graphstore.Tuple) {
	c.t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, nodes, tuples)
	}); err != nil {
		c.t.Fatalf("write the conversation nodes: %v", err)
	}
}

func (c cvSeed) target(cursor string) string {
	target := "/api/v2/issues/" + c.issue + "/tree?view=conversation"
	if cursor != "" {
		target += "&cursor=" + url.QueryEscape(cursor)
	}
	return target
}

func (c cvSeed) request(cursor string, prepare func(*http.Request)) *httptest.ResponseRecorder {
	c.t.Helper()
	request := httptest.NewRequest(http.MethodGet, c.target(cursor), nil)
	prepare(request)
	response := httptest.NewRecorder()
	c.handler.ServeHTTP(response, request)
	return response
}

func asReader(login string, trees bool) func(*http.Request) {
	return func(request *http.Request) {
		request.Header.Set("X-Dispatch-User", login)
		if trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
	}
}

func (c cvSeed) read(login, cursor string, trees bool) displaymodel.IssueTreeRead {
	c.t.Helper()
	response := c.request(cursor, asReader(login, trees))
	if response.Code != http.StatusOK {
		c.t.Fatalf("GET %s as %s: status=%d body=%s", c.target(cursor), login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.IssueTreeRead](c.t, response)
}

func (c cvSeed) readAll(login string) []displaymodel.IssueTreeNode {
	c.t.Helper()
	var nodes []displaymodel.IssueTreeNode
	cursor := ""
	for range 100 {
		page := c.read(login, cursor, false)
		nodes = append(nodes, page.Nodes...)
		if page.Cursor == nil {
			return nodes
		}
		cursor = *page.Cursor
	}
	c.t.Fatalf("the conversation of %s had no last page in 100 reads", c.issue)
	return nil
}

func cvIDs(nodes []displaymodel.IssueTreeNode) []string {
	ids := make([]string, len(nodes))
	for index, node := range nodes {
		ids[index] = node.ID
	}
	return ids
}

func cvNamed(ids map[string]string, names ...string) []string {
	named := make([]string, len(names))
	for index, name := range names {
		named[index] = ids[name]
	}
	return named
}

func cvNames(ids map[string]string, got []string) []string {
	byID := map[string]string{}
	for name, id := range ids {
		byID[id] = name
	}
	names := make([]string, len(got))
	for index, id := range got {
		if name, ok := byID[id]; ok {
			names[index] = name
		} else {
			names[index] = "?" + id
		}
	}
	return names
}

type cvFixture struct {
	cvSeed
	ids map[string]string
}

func seedCVFixture(t *testing.T, project string) cvFixture {
	t.Helper()
	c := newCVSeed(t, project, "Nightly export of orders")
	ids := map[string]string{}
	storage := c.ask("Where should the nightly export write its files?", cvAt(1), "Object storage", "Local disk", "Both")
	ids["ask1"] = storage.ID
	ids["ask1-reply"] = c.askReply(cvPerson, "Object storage is what the reporting job reads already.", cvAt(4), storage.ID)
	apitest.AnswerPartAsk(t, c.handler, storage, "alice", []string{"Object storage"}, "Object storage, with each file kept for seven days.")
	ids["ask2"] = c.ask("Should the export include archived orders?", cvAt(2), "Yes", "No").ID
	ids["c1"] = c.comment(cvPerson, cvLongText, cvAt(3), "")
	ids["c1-r1"] = c.comment(cvAgent, "I can write one file per day under the orders prefix.", cvAt(5), ids["c1"])
	ids["c1-r2"] = c.comment(cvPerson, "Yes, and name each file by its date.", cvAt(6), ids["c1-r1"])
	ids["c1-r3"] = c.comment(cvAgent, "Understood: orders-2026-12-01.csv and so on.", cvAt(7), ids["c1-r2"])
	anchored := c.anchoredComment(cvPerson, "This line of the spec reads two ways.", cvAt(8), c.spec(), "kept for a week")
	c.comment(cvPerson, "I will reword the line.", cvAt(9), anchored)
	ids["m1"] = c.message(cvPerson, "The export must finish before 06:00.", cvAt(10), "")
	ids["m1-r1"] = c.message(cvAgent, "The current run takes about forty minutes.", cvAt(11), ids["m1"])
	ids["k1"] = c.constraint("ISO 8601", cvAt(12))
	prototype := c.comment(cvAgent, "Started the export prototype.", cvAt(13), "")
	c.comment(cvAgent, "The prototype is done.", cvAt(14), prototype)
	c.message(cvAgent, "The prototype's build passed.", cvAt(15), "")
	ids["d1"] = c.comment(cvPerson, "A remark that was later deleted.", cvAt(16), "")
	ids["d1-r1"] = c.comment(cvPerson, "This reply stays after its parent is deleted.", cvAt(17), ids["d1"])
	ids["r6"] = c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: ids["d1"], at: cvAt(18),
		text: "A deleted post leaves its requirements in place.", rank: "a0"})
	c.deletePost("comments", ids["d1"])
	ids["r1"] = c.node(cvNode{kind: "requirement", parentKind: "ask", parentID: storage.ID, at: cvAt(20),
		text: "Exports go to object storage.", rank: "a0"})
	ids["r2"] = c.node(cvNode{kind: "requirement", parentKind: "ask", parentID: storage.ID, at: cvAt(21),
		state: graphstore.StateSettled, by: model.BrowserActor("alice"), text: "Each exported file expires after seven days.", rank: "a1"})
	ids["ch1"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["r1"], at: cvAt(22),
		text: "An export run writes one object to the bucket.", rank: "a0", serves: []string{ids["r1"]},
		fields: map[string]string{
			"when": "pre-merge", "surface": "api", "run": "go test ./export/...",
			"negative_control": "Point the export at local disk and see the test fail.", "ci_check": "export-storage",
			"subject": "the export writer", "procedure": "Run one export and list the bucket.", "runner": "go test",
			"selector": "TestExportWritesOneObject", "time_limit": "5m",
		}})
	ids["ch2"] = c.node(cvNode{kind: "check", parentKind: "ask", parentID: storage.ID, at: cvAt(23),
		text: "Every exported object carries an expiry of seven days.", rank: "a2", serves: []string{ids["r1"], ids["r2"]},
		fields: map[string]string{"when": "post-merge", "negative_control": "Write an object with no expiry and see the check fail."}})
	ids["r3"] = c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: ids["c1"], at: cvAt(24),
		text: "Each file is named by its date."})
	ids["r4"] = c.node(cvNode{kind: "requirement", parentKind: "message", parentID: ids["m1"], at: cvAt(25),
		text: "The export finishes before 06:00."})
	ids["r5"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindConstraint, parentID: ids["k1"], at: cvAt(26),
		text: "Dates in file names follow ISO 8601."})
	withdrawn := c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: ids["c1"], at: cvAt(27),
		text: "A requirement the agent withdrew."})
	ids["ch3"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: withdrawn, at: cvAt(28),
		text: "The check of a withdrawn requirement stays.", serves: []string{withdrawn, ids["r3"]}})
	ids["c1-r4"] = c.comment(cvAgent, "I added the date rule to the requirements below.", cvAt(31), ids["c1"])
	c.restate("requirement", withdrawn, graphstore.StateGone, model.BrowserActor("alice"), cvAt(29))
	ids["withdrawn"] = withdrawn
	return cvFixture{cvSeed: c, ids: ids}
}

var cvFixtureOrder = []string{
	"ask1", "ask1-reply", "r1", "ch1", "r2", "ch2", "ask2",
	"c1", "c1-r1", "c1-r2", "c1-r3", "c1-r4", "r3", "ch3",
	"m1", "m1-r1", "r4", "k1", "r5", "d1-r1", "r6",
}

func TestConversationViewListsTheExchangeInPreOrder(t *testing.T) {
	t.Parallel()
	f := seedCVFixture(t, "CVORD")
	page := f.read("alice", "", true)
	if got, want := cvIDs(page.Nodes), cvNamed(f.ids, cvFixtureOrder...); !slices.Equal(got, want) {
		t.Fatalf("nodes = %v, want %v", cvNames(f.ids, got), cvFixtureOrder)
	}
	if page.View != api.ConversationViewForTest || page.Cursor != nil || page.Remaining != nil {
		t.Fatalf("view=%q cursor=%v remaining=%v, want conversation on one page", page.View, page.Cursor, page.Remaining)
	}
	if page.AgentThreads == nil || *page.AgentThreads != 2 {
		t.Fatalf("agent_threads = %v, want 2: the agents' comment thread and message thread", page.AgentThreads)
	}
	byName := map[string]displaymodel.IssueTreeNode{}
	for index, name := range cvFixtureOrder {
		byName[name] = page.Nodes[index]
	}
	parents := map[string]string{
		"ask1": "", "ask1-reply": "ask1", "r1": "ask1", "ch1": "r1", "r2": "ask1", "ch2": "ask1", "ask2": "",
		"c1": "", "c1-r1": "c1", "c1-r2": "c1-r1", "c1-r3": "c1-r2", "c1-r4": "c1", "r3": "c1", "ch3": "c1",
		"m1": "", "m1-r1": "m1", "r4": "m1", "k1": "", "r5": "k1", "d1-r1": "", "r6": "",
	}
	children := map[string]int{"ask1": 4, "r1": 1, "c1": 4, "c1-r1": 1, "c1-r2": 1, "m1": 2, "k1": 1}
	for _, name := range cvFixtureOrder {
		node := byName[name]
		wantKind, wantID := graphstore.KindIssue, f.issue
		if parent := parents[name]; parent != "" {
			wantKind, wantID = byName[parent].Kind, f.ids[parent]
		}
		if node.Parent == nil || node.Parent.Kind != wantKind || node.Parent.ID != wantID {
			t.Errorf("%s stands under %+v, want %s/%s", name, node.Parent, wantKind, wantID)
		}
		if node.ChildCount != children[name] {
			t.Errorf("%s child_count = %d, want %d", name, node.ChildCount, children[name])
		}
		if len(node.TextTree) == 0 {
			t.Errorf("%s has no text_tree under Dispatch-Trees: 1", name)
		}
	}
	for name, want := range map[string]string{
		"ch3": "We need a nightly export of the order table.", "ch1": "Exports go to object storage.",
		"r5": "ISO 8601", "d1-r1": "Nightly export of orders",
	} {
		if got := byName[name].Parent.FirstLine; got != want {
			t.Errorf("%s's parent first_line = %q, want %q", name, got, want)
		}
	}

	answered := byName["ask1"].Answer
	if answered == nil || answered.By.Kind != "user" || answered.By.ID != "alice" ||
		!slices.Equal(answered.Selected, []string{"Object storage"}) ||
		answered.Text == nil || *answered.Text != "Object storage, with each file kept for seven days." ||
		answered.At.IsZero() || len(answered.TextTree) == 0 {
		t.Fatalf("ask1's answer = %+v, want alice's choice of Object storage with its words and text_tree", answered)
	}
	if len(answered.SelectedTrees) != 1 || len(answered.SelectedTrees[0]) == 0 {
		t.Errorf("ask1's answer has selected_trees %s, want the tree of its one label", answered.SelectedTrees)
	}
	constraint := byName["k1"]
	if got, want := slices.Sorted(maps.Keys(constraint.AttributeTrees)), []string{"reference", "standard"}; !slices.Equal(got, want) {
		t.Errorf("k1 has attribute_trees for %v, want %v: the prose of its attributes %v", got, want, constraint.Attributes)
	}
	if byName["ask2"].Answer != nil {
		t.Errorf("the open ask carries an answer %+v", byName["ask2"].Answer)
	}

	check := byName["ch1"]
	if check.Kind != "check" || check.Supertag != "check" || check.State != graphstore.StateProposed || check.Visibility != graphstore.VisibilityProject {
		t.Errorf("ch1 = kind %s supertag %s state %s visibility %s", check.Kind, check.Supertag, check.State, check.Visibility)
	}
	wantFields := map[string]string{
		"when": "pre-merge", "surface": "api", "run": "go test ./export/...",
		"negative_control": "Point the export at local disk and see the test fail.", "ci_check": "export-storage",
		"subject": "the export writer", "procedure": "Run one export and list the bucket.", "runner": "go test",
		"selector": "TestExportWritesOneObject", "time_limit": "5m",
	}
	if !maps.Equal(check.Attributes, wantFields) {
		t.Errorf("ch1's attributes = %v, want %v", check.Attributes, wantFields)
	}
	if check.Rank == nil || *check.Rank != "a0" || check.Text != "An export run writes one object to the bucket." {
		t.Errorf("ch1's rank %v and text %q", check.Rank, check.Text)
	}
	if want := []string{"dispatch://requirement/" + f.ids["r1"]}; !slices.Equal(check.Serves, want) {
		t.Errorf("ch1 serves %v, want %v", check.Serves, want)
	}
	if want := []string{"dispatch://requirement/" + f.ids["r1"], "dispatch://requirement/" + f.ids["r2"]}; !slices.Equal(byName["ch2"].Serves, want) {
		t.Errorf("ch2 serves %v, want %v", byName["ch2"].Serves, want)
	}
	if byName["r2"].State != graphstore.StateSettled || byName["r1"].State != graphstore.StateProposed {
		t.Errorf("r1 is %s and r2 %s, want proposed and settled", byName["r1"].State, byName["r2"].State)
	}
	if byName["r1"].Serves != nil || len(byName["r1"].Attributes) != 0 {
		t.Errorf("r1 carries serves %v and attributes %v", byName["r1"].Serves, byName["r1"].Attributes)
	}
	for _, name := range []string{"ask1", "c1", "m1", "k1"} {
		if byName[name].Revision != "" || byName[name].Serves != nil {
			t.Errorf("%s carries revision %q or serves %v", name, byName[name].Revision, byName[name].Serves)
		}
	}
	if byName["c1"].Text != cvLongText || byName["k1"].Text != "ISO 8601" || byName["ask1"].Text != "Where should the nightly export write its files?" {
		t.Errorf("texts: c1 %q, k1 %q, ask1 %q", byName["c1"].Text, byName["k1"].Text, byName["ask1"].Text)
	}
	if !slices.ContainsFunc(byName["c1-r1"].Author, func(a model.Actor) bool { return a.Kind == "session" }) {
		t.Errorf("c1-r1's author = %v, want the agent session", byName["c1-r1"].Author)
	}

	var stored string
	if err := f.database.Pool.QueryRow(context.Background(),
		`select max(seq)::text from graph_tuples where from_kind = 'requirement' and from_id = $1`, f.ids["r1"]).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if byName["r1"].Revision == "" || byName["r1"].Revision != stored {
		t.Fatalf("r1's revision = %q, want the seq of its last tuple %s", byName["r1"].Revision, stored)
	}
	f.value("requirement", f.ids["r1"], graphstore.AttributeText, "Exports go to object storage in one bucket.", cvAt(30))
	again := f.read("alice", "", false)
	moved := again.Nodes[slices.Index(cvIDs(again.Nodes), f.ids["r1"])]
	if moved.Revision == byName["r1"].Revision || moved.Text != "Exports go to object storage in one bucket." {
		t.Fatalf("after a write r1 reads revision %q and text %q, want a new revision and the new text", moved.Revision, moved.Text)
	}
	for _, node := range again.Nodes {
		if len(node.TextTree) != 0 || node.AttributeTrees != nil ||
			(node.Answer != nil && (len(node.Answer.TextTree) != 0 || node.Answer.SelectedTrees != nil)) {
			t.Fatalf("%s/%s carries a tree without Dispatch-Trees: 1", node.Kind, node.ID)
		}
	}

	f.restate("requirement", f.ids["withdrawn"], graphstore.StateProposed, model.BrowserActor("alice"), cvAt(32))
	restored := f.read("alice", "", false)
	wantRestored := slices.Concat(cvFixtureOrder[:13], []string{"withdrawn"}, cvFixtureOrder[13:])
	if got := cvIDs(restored.Nodes); !slices.Equal(got, cvNamed(f.ids, wantRestored...)) {
		t.Fatalf("after the restore of its requirement: nodes = %v, want %v", cvNames(f.ids, got), wantRestored)
	}
	back, moved, post := restored.Nodes[13], restored.Nodes[14], restored.Nodes[7]
	if back.Parent.ID != f.ids["c1"] || back.ChildCount != 1 || moved.Parent.ID != f.ids["withdrawn"] || post.ChildCount != 4 {
		t.Fatalf("after the restore: the requirement stands under %+v with %d children, ch3 under %+v, c1 has %d children; want c1, 1, the requirement and 4",
			back.Parent, back.ChildCount, moved.Parent, post.ChildCount)
	}
}

func TestConversationPagesReadEveryNodeOnceWhilePostsArrive(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVPG", "A long conversation")
	apitest.SeedExec(t, c.database, "150 roots with two replies each", `
		with roots as (
			insert into comments (id, issue_key, author, body, created_at)
			select gen_random_uuid(), $1, $3::jsonb, 'Root ' || n, $2::timestamptz + n * interval '1 minute'
			from generate_series(0, 149) n
			returning id, created_at
		)
		insert into comments (issue_key, author, body, created_at, reply_to)
		select $1, $4::jsonb, 'Reply ' || r, roots.created_at + r * interval '1 second', roots.id
		from roots cross join generate_series(1, 2) r`, c.issue, cvStart, cvPerson, cvAgent)
	rows, err := c.database.Pool.Query(context.Background(), `
		select c.id::text, coalesce(p.id, c.id)::text from comments c left join comments p on p.id = c.reply_to
		where c.issue_key = $1
		order by coalesce(p.created_at, c.created_at), c.reply_to is not null, c.created_at`, c.issue)
	if err != nil {
		t.Fatal(err)
	}
	var want, roots []string
	for rows.Next() {
		var id, root string
		if err := rows.Scan(&id, &root); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
		if id == root {
			roots = append(roots, id)
		}
	}
	if err := rows.Err(); err != nil || len(want) != 450 || len(roots) != 150 {
		t.Fatalf("seeded %d nodes and %d roots (%v), want 450 and 150", len(want), len(roots), err)
	}

	first := c.read("alice", "", false)
	if len(first.Nodes) != 200 || first.Cursor == nil || first.Remaining == nil || *first.Remaining != 250 {
		t.Fatalf("first page: %d nodes, cursor %v, remaining %v; want 200, a cursor and 250", len(first.Nodes), first.Cursor, first.Remaining)
	}
	c.comment(cvPerson, "A late reply to the first root.", cvStart.Add(3*time.Second), roots[0])
	lateReply := c.comment(cvPerson, "A late reply to the last root.", cvStart.Add(149*time.Minute+3*time.Second), roots[149])
	lateRoot := c.comment(cvPerson, "A new root after the others.", cvStart.Add(200*time.Minute), "")
	c.deletePost("comments", first.Nodes[199].ID)
	second := c.read("alice", *first.Cursor, false)
	if len(second.Nodes) != 200 || second.Cursor == nil || second.Remaining == nil || *second.Remaining != 52 {
		t.Fatalf("second page: %d nodes, cursor %v, remaining %v; want 200, a cursor and 52", len(second.Nodes), second.Cursor, second.Remaining)
	}
	third := c.read("alice", *second.Cursor, false)
	if len(third.Nodes) != 52 || third.Cursor != nil || third.Remaining != nil {
		t.Fatalf("third page: %d nodes, cursor %v, remaining %v; want 52 and the end", len(third.Nodes), third.Cursor, third.Remaining)
	}
	got := slices.Concat(cvIDs(first.Nodes), cvIDs(second.Nodes), cvIDs(third.Nodes))
	if expected := append(slices.Clone(want), lateReply, lateRoot); !slices.Equal(got, expected) {
		for index := range min(len(got), len(expected)) {
			if got[index] != expected[index] {
				t.Fatalf("the pages read %d nodes, which part from the walk at %d: %s, want %s", len(got), index, got[index], expected[index])
			}
		}
		t.Fatalf("the pages read %d nodes, want %d", len(got), len(expected))
	}

	raw, err := base64.RawURLEncoding.DecodeString(*first.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	var stale api.TreeCursorForTest
	if err := json.Unmarshal(raw, &stale); err != nil || stale.Node == nil {
		t.Fatalf("decode the first page's cursor %s: %v", raw, err)
	}
	stale.Node.ID = uuid.NewString()
	refused := c.request(*api.TreeCursorEncodeForTest(stale, nil), asReader("alice", false))
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "read the first page again") {
		t.Fatalf("a cursor after a node the issue does not hold: status=%d body=%s, want 400", refused.Code, refused.Body.String())
	}
}

func TestConversationThreadsStandWhereAPersonWroteOrANodeStands(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVTHR", "Which threads stand")
	ids := map[string]string{}
	agentOnly := c.comment(cvAgent, "An agent's note.", cvAt(1), "")
	c.comment(cvAgent, "The agent's follow-up.", cvAt(2), agentOnly)
	ids["deep"] = c.comment(cvAgent, "An agent's question to the room.", cvAt(3), "")
	ids["deep-1"] = c.comment(cvAgent, "A second agent's view.", cvAt(4), ids["deep"])
	ids["deep-2"] = c.comment(cvAgent, "The first agent agrees.", cvAt(5), ids["deep-1"])
	ids["deep-3"] = c.comment(cvPerson, "A person settles it deep in the thread.", cvAt(6), ids["deep-2"])
	ids["lone"] = c.comment(cvPerson, "A person's root with no reply.", cvAt(7), "")
	withdrawnRoot := c.comment(cvAgent, "An agent's root whose person reply was deleted.", cvAt(8), "")
	c.deletePost("comments", c.comment(cvPerson, "A reply the person deleted.", cvAt(9), withdrawnRoot))
	ids["held"] = c.comment(cvAgent, "An agent's root that a requirement stands under.", cvAt(10), "")
	heldReply := c.comment(cvPerson, "A person's reply, deleted after the requirement.", cvAt(11), ids["held"])
	ids["held-r"] = c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: ids["held"], at: cvAt(12),
		text: "A requirement keeps its thread in the read."})
	c.deletePost("comments", heldReply)
	agentMessage := c.message(cvAgent, "An agent's message.", cvAt(13), "")
	c.message(cvAgent, "Another agent's answer.", cvAt(14), agentMessage)
	ids["m"] = c.message(cvAgent, "An agent's message a person answered.", cvAt(15), "")
	ids["m-1"] = c.message(cvPerson, "The person's answer.", cvAt(16), ids["m"])
	ids["ask"] = c.ask("An agent's open question?", cvAt(17), "Yes", "No").ID
	actedFor := c.comment(cvAgent, "An agent's root that a session answered in a person's name.", cvAt(18), "")
	c.comment(cvPersonBySession, "The session's reply for the person.", cvAt(19), actedFor)

	page := c.read("alice", "", false)
	order := []string{"deep", "deep-1", "deep-2", "deep-3", "lone", "held", "held-r", "m", "m-1", "ask"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("nodes = %v, want %v", cvNames(ids, got), order)
	}
	if page.AgentThreads == nil || *page.AgentThreads != 4 {
		t.Fatalf("agent_threads = %v, want 4: the agent-only comment, the thread whose person reply is deleted, the agents' message and the thread a session wrote in in a person's name", page.AgentThreads)
	}
}

func TestConversationShowsEachReaderOnlyWhatTheyMaySee(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVPRV", "Private notes in the conversation")
	ids := map[string]string{}
	ids["private"] = c.privateComment("A note only its author sees.", cvAt(1), "")
	ids["private-r"] = c.comment(cvPerson, "A reply the project sees.", cvAt(2), ids["private"])
	ids["agent"] = c.comment(cvAgent, "An agent's root.", cvAt(3), "")
	ids["agent-r"] = c.privateComment("A private answer to the agent.", cvAt(4), ids["agent"])

	author := c.read("alice", "", false)
	if want := []string{"private", "private-r", "agent", "agent-r"}; !slices.Equal(cvIDs(author.Nodes), cvNamed(ids, want...)) {
		t.Fatalf("alice reads %v, want %v", cvNames(ids, cvIDs(author.Nodes)), want)
	}
	if author.Nodes[0].Visibility != graphstore.VisibilityAuthor || author.Nodes[1].Parent.ID != ids["private"] || *author.AgentThreads != 0 {
		t.Fatalf("alice reads the private note as %s, its reply under %+v and agent_threads %d", author.Nodes[0].Visibility, author.Nodes[1].Parent, *author.AgentThreads)
	}
	other := c.read("bob", "", false)
	if want := []string{"private-r"}; !slices.Equal(cvIDs(other.Nodes), cvNamed(ids, want...)) {
		t.Fatalf("bob reads %v, want %v", cvNames(ids, cvIDs(other.Nodes)), want)
	}
	if parent := other.Nodes[0].Parent; parent.Kind != graphstore.KindIssue || parent.ID != c.issue || parent.FirstLine != "Private notes in the conversation" {
		t.Fatalf("bob reads the reply under %+v, want the issue", parent)
	}
	if *other.AgentThreads != 1 {
		t.Fatalf("bob's agent_threads = %d, want 1: he sees no person's post under the agent's root", *other.AgentThreads)
	}
}

func TestConversationSaysWhetherItsReaderMayWriteAndSettle(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVMAY", "Who may write")
	type ability struct{ write, settle bool }
	read := func(name string, response *httptest.ResponseRecorder) ability {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
		if page.MayWrite == nil || page.MaySettle == nil {
			t.Fatalf("%s: may_write %v may_settle %v, want both", name, page.MayWrite, page.MaySettle)
		}
		return ability{*page.MayWrite, *page.MaySettle}
	}
	token := func(scopes ...string) string {
		return apitest.MintPersonalToken(t, c.handler, "alice", strings.Join(scopes, "-"), scopes).Token
	}
	for _, row := range []struct {
		name     string
		response *httptest.ResponseRecorder
		want     ability
	}{
		{"the browser", c.request("", asReader("alice", false)), ability{true, true}},
		{"a person token", apitest.AgentRequest(t, c.handler, http.MethodGet, c.target(""), nil, token(model.ScopePerson)), ability{true, false}},
		{"a token that approves", apitest.AgentRequest(t, c.handler, http.MethodGet, c.target(""), nil, token(model.ScopePerson, model.ScopeApprove)), ability{true, true}},
		{"a read-only token", apitest.AgentRequest(t, c.handler, http.MethodGet, c.target(""), nil, token(model.ScopeRead)), ability{false, false}},
	} {
		if got := read(row.name, row.response); got != row.want {
			t.Errorf("%s: %+v, want %+v", row.name, got, row.want)
		}
	}
	apitest.SeedExec(t, c.database, "close the issue", `update issues set status = 'done', closed_at = statement_timestamp() where key = $1`, c.issue)
	if got := read("the browser on a closed issue", c.request("", asReader("alice", false))); got != (ability{}) {
		t.Errorf("the browser on a closed issue: %+v, want neither", got)
	}
}

func TestAConversationWriteRefusesEveryLimitedCredential(t *testing.T) {
	t.Parallel()
	s := api.NewServerForTest(core.ServerFieldsForTest{})
	for name, credential := range map[string]model.Credential{
		"read-only":    {ReadOnly: true, Scopes: []string{model.ScopeRead}},
		"approve-only": {ApproveOnly: true, Scopes: []string{model.ScopeApprove}},
		"results-only": {ResultsOnly: true},
		"deploys-only": {DeploysOnly: true},
		"delegated":    {Delegated: true, Scopes: []string{model.ScopePerson}},
	} {
		request := core.AdmitCallerForTest(httptest.NewRequest(http.MethodGet, "/api/v2/issues/CVLIM-1/tree?view=conversation", nil),
			*core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Kind: "user", ID: "alice", Credential: &credential}}))
		admitted, err := api.ServerConversationWriteAdmittedForTest(s, request, nil)
		if err != nil || admitted {
			t.Errorf("a %s credential: admitted %v (%v), want refused", name, admitted, err)
		}
	}
}

func TestMayWriteIsWhetherAWriteToTheIssueIsTakenForEachProjectCredential(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const readOnly = "a read-only token"
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	callers := []struct{ name, token string }{
		{"a token naming the public project", apitest.ScopedToken},
		{"the owner's token naming the private project", apitest.NamingToken},
		{"a listed person's token naming the private project", rig.NamingTokenOf(apitest.ListedPerson)},
		{"an unlisted person's token naming the private project", rig.NamingTokenOf(apitest.UnlistedPerson)},
		{readOnly, readOnly},
	}
	var writable, unwritable, unread int
	for _, caller := range callers {
		for _, issue := range []string{rig.Public.Issue, rig.Private.Issue} {
			name := caller.name + " on " + issue
			read := rig.Send(t, caller.token, http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil)
			write := rig.Send(t, caller.token, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "A note from " + caller.name + "."})
			if read.Code != http.StatusOK {
				unread++
				if write.Code != http.StatusNotFound && write.Code != http.StatusForbidden {
					t.Errorf("%s: the read answers %d and the write %d %s, want the write refused", name, read.Code, write.Code, write.Body.String())
				}
				continue
			}
			page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, read)
			if page.MayWrite == nil {
				t.Fatalf("%s: the read has no may_write", name)
			}
			admitted := write.Code == http.StatusCreated
			if !admitted && write.Code != http.StatusForbidden {
				t.Errorf("%s: the write answered %d %s, want 201 or 403", name, write.Code, write.Body.String())
			}
			if *page.MayWrite != admitted {
				t.Errorf("%s: may_write %v, and the write answers %d %s", name, *page.MayWrite, write.Code, write.Body.String())
			}
			if admitted {
				writable++
			} else {
				unwritable++
			}
		}
	}
	if writable == 0 || unwritable == 0 || unread == 0 {
		t.Fatalf("read and writable %d, read and not writable %d, not read %d: want each at least once", writable, unwritable, unread)
	}
}

// Over HTTP the read of an issue outside the credential answers 404, so this asks the function itself.
func TestAConversationWriteRefusesACredentialThatDoesNotReachTheProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	limited, person := "dana@example.com", apitest.BrokerTestPerson
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", project)
	}
	for _, row := range []struct {
		name, owner, project, issue string
		want                        bool
	}{
		{"a limited member of both projects, on the one the token names", limited, apitest.PrivateTestProject, rig.Private.Issue, true},
		{"a limited member of both projects, on the public one the token does not name", limited, apitest.PrivateTestProject, rig.Public.Issue, false},
		{"a token naming the public project, on its issue", person, apitest.BrokerTestProject, rig.Public.Issue, true},
		{"a token naming the public project, on the private project", person, apitest.BrokerTestProject, rig.Private.Issue, false},
	} {
		request := rig.Caller.Presenting(t, http.MethodGet, "/api/v2/issues/"+row.issue+"/tree?view=conversation", apitest.ScopedToken, nil)
		request.SetPathValue("key", row.issue)
		request = core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{
			Kind: "session", ID: apitest.BrokerTestSession, Owner: &row.owner, Project: &row.project, Credential: &model.Credential{},
		}}))
		admitted, err := api.ServerConversationWriteAdmittedForTest(rig.Served, request, rig.Database.Pool)
		if err != nil || admitted != row.want {
			t.Errorf("%s: admitted %v (%v), want %v", row.name, admitted, err, row.want)
		}
	}
}

func TestConversationPagesKeepUnderTheByteLimit(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVBYT", "Long posts")
	words := func(size int) string { return strings.Repeat("words of a long post ", size/21+1)[:size] }
	var want []string
	for n := range 30 {
		size := 150_000
		if n == 10 {
			size = 2_100_000
		}
		want = append(want, c.comment(cvPerson, words(size), cvStart.Add(time.Duration(n)*time.Minute), ""))
	}
	var got []string
	var pages []int
	cursor := ""
	for range 10 {
		response := c.request(cursor, asReader("alice", false))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d", response.Code)
		}
		page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
		if len(page.Nodes) > 1 && response.Body.Len() > 2_000_000 {
			t.Fatalf("a page of %d nodes holds %d bytes, over the 2,000,000 limit", len(page.Nodes), response.Body.Len())
		}
		got = append(got, cvIDs(page.Nodes)...)
		pages = append(pages, len(page.Nodes))
		if page.Cursor == nil {
			break
		}
		cursor = *page.Cursor
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the pages read %d posts, want each of the 30 once in order", len(got))
	}
	if wantPages := []int{10, 1, 13, 6}; !slices.Equal(pages, wantPages) {
		t.Fatalf("pages of %v nodes, want %v: each page ends before the limit, and the post over it comes alone", pages, wantPages)
	}
}

func TestConversationTakesOutWhatAStatusCommentSaysOfAPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "A visible parent", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A private child", nil)
	root := testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed these issues.\n\n- "+hidden+" moved from `triage` to `done` (`include_children`)")
	apitest.SeedExec(t, rig.Database, "a person's reply to the status comment", `insert into comments (issue_key, author, body, reply_to)
		values ($1, $2::jsonb, 'I saw the change.', $3::uuid)`, parent, cvPerson, root)
	path := "/api/v2/issues/" + parent + "/tree?view=conversation"
	if before := rig.AsPerson(t, http.MethodGet, path, nil); before.Code != http.StatusOK || !strings.Contains(before.Body.String(), hidden) {
		t.Fatalf("before %s turns private: status=%d body=%s, want the child named", apitest.PrivateTestProject, before.Code, before.Body.String())
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	if comments := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+parent+"/comments", nil, "bob"); comments.Code != http.StatusOK ||
		strings.Contains(comments.Body.String(), hidden) {
		t.Fatalf("the comments read as bob: status=%d body=%s, want the child taken out", comments.Code, comments.Body.String())
	}
	request := httptest.NewRequest(http.MethodGet, path, nil)
	asReader("bob", true)(request)
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("the conversation as bob: status=%d body=%s", response.Code, response.Body.String())
	}
	if page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response); len(page.Nodes) != 2 {
		t.Fatalf("bob reads %d nodes, want the status comment and its reply", len(page.Nodes))
	}
	if strings.Contains(response.Body.String(), hidden) {
		t.Fatalf("bob reads %s, which the comments read takes out: %s", hidden, response.Body.String())
	}
}

func TestConversationReadsWithATokenThatNamesItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Read with a token of one project", nil)
	apitest.SeedExec(t, rig.Database, "a person's post", `insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'A post to read.')`, issue, cvPerson)
	response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("a token that names %s: status=%d body=%s", apitest.BrokerTestProject, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
	if len(page.Nodes) != 1 || page.MayWrite == nil || !*page.MayWrite {
		t.Fatalf("a token that names %s reads %d nodes with may_write %v, want the post and true", apitest.BrokerTestProject, len(page.Nodes), page.MayWrite)
	}
}

func TestConversationRefusesACursorOnceARequirementMoved(t *testing.T) {
	t.Parallel()
	moveTo := func(c cvSeed, id, from, to string) {
		apitest.SeedExec(c.t, c.database, "move a requirement", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('requirement', $1, 'part_of', 'comment', $2, statement_timestamp(), $4::jsonb, 0, false),
				('requirement', $1, 'part_of', 'comment', $3, statement_timestamp(), $4::jsonb, 0, true)`, id, from, to, cvAgent)
	}
	for _, move := range []struct {
		name  string
		apply func(c cvSeed, root, later string, ids []string, last string)
	}{
		{"the page's last node moves under a later post", func(c cvSeed, root, later string, _ []string, last string) { moveTo(c, last, root, later) }},
		{"a node after the page moves before its last node", func(c cvSeed, _, _ string, ids []string, _ string) {
			c.value("requirement", ids[204], "rank", "0", cvAt(300))
		}},
		{"a node of the page moves after its last node", func(c cvSeed, _, _ string, ids []string, _ string) {
			c.value("requirement", ids[10], "rank", "b", cvAt(300))
		}},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			c := newCVSeed(t, "CVMOV", "Requirements that move")
			root := c.comment(cvPerson, "The first post.", cvAt(1), "")
			later := c.comment(cvPerson, "A later post.", cvAt(1000), "")
			ids := make([]string, 205)
			for index := range ids {
				ids[index] = c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: root, at: cvAt(2 + index),
					rank: fmt.Sprintf("a%04d", index), text: fmt.Sprintf("Requirement %d.", index)})
			}
			first := c.read("alice", "", false)
			if len(first.Nodes) != 200 || first.Cursor == nil {
				t.Fatalf("the first page holds %d nodes with cursor %v, want 200 and a cursor", len(first.Nodes), first.Cursor)
			}
			if second := c.read("alice", *first.Cursor, false); len(second.Nodes) != 7 {
				t.Fatalf("before the move the second page holds %d nodes, want 7", len(second.Nodes))
			}
			move.apply(c, root, later, ids, first.Nodes[199].ID)
			response := c.request(*first.Cursor, asReader("alice", false))
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "read the first page again") {
				t.Fatalf("after the move the cursor reads status=%d body=%s, want 400 and read the first page again", response.Code, response.Body.String())
			}
			if again := c.readAll("alice"); len(again) != 207 {
				t.Fatalf("read from the first page again, the pages hold %d nodes, want 207", len(again))
			}
		})
	}
}

func TestAnAgentsReplyGoesWithTheDeletedPostOfAPerson(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVDEL", "A person deletes their post")
	root := c.comment(cvPerson, "A person's post.", cvAt(1), "")
	c.comment(cvAgent, "An agent's reply.", cvAt(2), root)
	if page := c.read("alice", "", false); len(page.Nodes) != 2 {
		t.Fatalf("before the delete alice reads %d nodes, want the post and its reply", len(page.Nodes))
	}
	c.deletePost("comments", root)
	if page := c.read("alice", "", false); len(page.Nodes) != 0 || *page.AgentThreads != 1 {
		t.Fatalf("after the delete alice reads %v with agent_threads %d, want no node and 1: only an agent wrote what is left", cvIDs(page.Nodes), *page.AgentThreads)
	}
}

func TestAThreadOnADocumentsTextStandsInTheReadOnlyWhileARequirementStandsInIt(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVTXT", "Threads on a document's text")
	notes := testserver.CreateIssueDocument(t, c.handler, c.issue, "notes.md", "The export runs at night.\n")
	root := c.comment(cvPerson, "A person's post.", cvAt(1), "")
	c.comment(cvAgent, "An agent's note.", cvAt(2), "")
	onSpec := c.anchoredComment(cvPerson, "This line reads two ways.", cvAt(3), c.spec(), strings.Repeat("quoted words ", 20))
	reply := c.comment(cvAgent, "I will reword it.", cvAt(4), onSpec)
	answer := c.comment(cvPerson, "Yes, so that it reads one way.", cvAt(5), reply)
	onNotes := c.anchoredComment(cvPerson, "Night is vague.", cvAt(6), notes.ID, "runs at night")
	want := func(when string, page displaymodel.IssueTreeRead, ids ...string) {
		t.Helper()
		if !slices.Equal(cvIDs(page.Nodes), ids) || page.AgentThreads == nil || *page.AgentThreads != 1 {
			t.Fatalf("%s: nodes %v with agent_threads %v, want %v and 1: the agent's thread alone", when, cvIDs(page.Nodes), page.AgentThreads, ids)
		}
	}
	want("with no requirement on the text", c.read("alice", "", false), root)

	underAnswer := c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: answer, at: cvAt(7), text: "The line reads one way.", rank: "a"})
	underNotes := c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: onNotes, at: cvAt(8), text: "The export starts at 01:00.", rank: "a"})
	page := c.read("alice", "", false)
	want("with a requirement in each thread on the text", page, root, onSpec, reply, answer, underAnswer, onNotes, underNotes)
	byID := map[string]displaymodel.IssueTreeNode{}
	for _, node := range page.Nodes {
		byID[node.ID] = node
	}
	if on := byID[onSpec].On; on == nil || on.Document != "dispatch://"+c.issue+"/spec" || on.Slug != "spec" ||
		on.Quote != strings.Repeat("quoted words ", 20)[:200] {
		t.Errorf("the comment on the spec is on %+v, want the spec's address, its slug and the first 200 characters of the quote", on)
	}
	if on := byID[onNotes].On; on == nil || on.Document != "dispatch://"+c.issue+"/artifact/"+notes.Slug || on.Slug != notes.Slug || on.Quote != "runs at night" {
		t.Errorf("the comment on %s is on %+v, want its address, its slug and the quote", notes.Slug, on)
	}
	if byID[reply].On != nil || byID[answer].On != nil || byID[root].On != nil || byID[underAnswer].On != nil {
		t.Errorf("a node not written on a document's text has on: reply %+v, answer %+v, post %+v, requirement %+v",
			byID[reply].On, byID[answer].On, byID[root].On, byID[underAnswer].On)
	}
	if parent := byID[underAnswer].Parent; parent == nil || parent.ID != answer {
		t.Errorf("the requirement stands under %+v, want the person's answer %s", parent, answer)
	}

	c.restate("requirement", underAnswer, graphstore.StateGone, model.BrowserActor("alice"), cvAt(9))
	c.restate("requirement", underNotes, graphstore.StateGone, model.BrowserActor("alice"), cvAt(9))
	want("once the requirements are rejected", c.read("alice", "", false), root)
}

func TestTheConversationNamesOnlyADocumentTheReaderSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Comments on documents", nil)
	rig.Issue(t, apitest.PrivateTestProject, "A private issue", nil)
	rig.MakePrivate(t)
	c := cvSeed{t: t, handler: rig.Handler, database: rig.Database, project: apitest.BrokerTestProject, issue: issue}
	hidden := testserver.CreateIssueDocument(t, c.handler, issue, "hidden.md", "Words of a hidden document.\n")
	apitest.SeedExec(t, c.database, "move the document to the private project", `update artifacts set project_key = $2 where id = $1::uuid`, hidden.ID, apitest.PrivateTestProject)
	deleted := testserver.CreateIssueDocument(t, c.handler, issue, "deleted.md", "Words of a deleted document.\n")
	apitest.SeedExec(t, c.database, "mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, now(), $2::jsonb, 1)`, deleted.ID, cvPerson)
	onHidden := c.anchoredComment(cvPerson, "On the hidden document.", cvAt(1), hidden.ID, "hidden document")
	onDeleted := c.anchoredComment(cvPerson, "On the deleted document.", cvAt(2), deleted.ID, "deleted document")
	for _, comment := range []string{onHidden, onDeleted} {
		c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: comment, at: cvAt(3), text: "A requirement on the text.", rank: "a"})
	}
	testserver.SeedMember(t, c.database, rig.Deps, "bob", "full", "")
	on := func(login string) map[string]displaymodel.IssueTreeOn {
		t.Helper()
		found := map[string]displaymodel.IssueTreeOn{}
		for _, node := range c.read(login, "", false).Nodes {
			if node.On != nil {
				found[node.ID] = *node.On
			}
		}
		return found
	}
	if got := on("alice")[onHidden]; got.Document != "dispatch://"+issue+"/artifact/"+hidden.Slug || got.Quote != "hidden document" {
		t.Fatalf("alice, who sees %s, reads the comment on %+v, want the document named", apitest.PrivateTestProject, got)
	}
	read := on("bob")
	if got, ok := read[onHidden]; !ok || got != (displaymodel.IssueTreeOn{}) {
		t.Errorf("bob reads the comment on the hidden document on %+v (present %t), want an empty on", got, ok)
	}
	if got := read[onDeleted]; got.Document != "" || got.Slug != "" || got.Quote != "deleted document" {
		t.Errorf("bob reads the comment on the deleted document on %+v, want the quote alone", got)
	}
}
