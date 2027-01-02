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
	"reflect"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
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
	cvAgentActor  = model.Actor{Kind: "session", ID: "conversation-agent"}
	cvProvenAgent = model.Actor{Kind: "session", ID: "conversation-agent", Proven: true}
	cvStart       = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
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
	facts.ExecItems(c.t, c.database.Pool, `update comments set created_at = $2, reply_to = nullif($3, '')::uuid where id = $1::uuid`,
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
	facts.ExecItems(c.t, c.database.Pool, `update asks set created_at = $2 where id = $1::uuid`, ask.ID, at)
	return ask
}

func (c cvSeed) deletePost(table, id, by string) {
	c.t.Helper()
	apitest.SeedExec(c.t, c.database, "delete a post", `update `+table+` set deleted_at = statement_timestamp(), deleted_by = $2::jsonb, body = ''
		where id = $1::uuid`, id, by)
}

func cvPlace(t *testing.T, database *store.Store, kind, id, toKind, toID string) {
	t.Helper()
	apitest.SeedExec(t, database, "place a node under another", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, $2, 'part_of', $3, $4, statement_timestamp(), $5::jsonb, 0, true)`, kind, id, toKind, toID, cvAgent)
}

func (c cvSeed) place(kind, id, toKind, toID string) {
	c.t.Helper()
	cvPlace(c.t, c.database, kind, id, toKind, toID)
}

func (c cvSeed) constraint(standard string, at time.Time) string {
	c.t.Helper()
	id := uuid.NewString()
	testserver.WriteReasoningAs(c.t, c.database, c.issue, model.BrowserActor("alice"), *issuekit.NewReasoningNodeForTest(core.ReasoningNodeFieldsForTest{
		Type: graphstore.TypeConstraint, Id: id, ParentKind: graphstore.KindIssue, ParentID: c.issue,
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
		return graphseedtest.Named(kind, graphstore.Tuple{FromKind: n.kind, FromID: id, ToKind: toKind, ToID: toID,
			At: n.at, Who: n.by, SourceEvent: graphstore.NoEvent, Asserted: true})
	}
	tuples := []graphstore.Tuple{
		tuple("of_issue", graphstore.KindIssue, c.issue),
		tuple(graphstore.TuplePartOf, n.parentKind, n.parentID),
		tuple(graphstore.AttributeText, graphstore.KindValue, n.text),
	}
	if n.rank != "" {
		tuples = append(tuples, tuple(graphstore.AttributePlace, graphstore.KindValue, n.rank))
	}
	for _, name := range slices.Sorted(maps.Keys(n.fields)) {
		tuples = append(tuples, tuple(name, graphstore.KindValue, n.fields[name]))
	}
	for _, served := range n.serves {
		tuples = append(tuples, tuple("serves", "requirement", served))
	}
	c.write([]graphstore.Node{{
		Type: graphseedtest.Type(n.kind, n.kind), ID: id, Visibility: graphstore.VisibilityProject, State: n.state, Project: c.project,
		Attributes: graphstore.NoAttributes{}, MadeAt: n.at, MadeBy: n.by, SourceEvent: graphstore.NoEvent,
	}}, tuples)
	return id
}

func (c cvSeed) restate(kind, id, state string, by model.Actor, at time.Time) {
	c.t.Helper()
	c.write([]graphstore.Node{{
		Type: graphseedtest.Type(kind, kind), ID: id, Visibility: graphstore.VisibilityProject, State: state, Project: c.project,
		Attributes: graphstore.NoAttributes{}, MadeAt: at, MadeBy: by, SourceEvent: graphstore.NoEvent, KeepsCause: true, Changed: true,
	}}, nil)
}

func (c cvSeed) goneUnguarded(kind, id string, by model.Actor, at time.Time) {
	c.t.Helper()
	who, err := json.Marshal(by)
	if err != nil {
		c.t.Fatalf("encode the writer of the delete: %v", err)
	}
	apitest.SeedExec(c.t, c.database, "a delete the graph-store guard would refuse to this credential", `
		with gone as (update graph_nodes set state = 'gone' where kind = $1 and id = $2 returning kind, id)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select gone.kind, gone.id, 'state', 'value', 'gone', $3, $4::jsonb, 0, true from gone`, kind, id, at, string(who))
}

func (c cvSeed) value(kind, id, name, value string, at time.Time) {
	c.t.Helper()
	c.write(nil, []graphstore.Tuple{{FromKind: kind, FromID: id, Attribute: name, ToKind: graphstore.KindValue, ToID: value,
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
	c.place(graphstore.KindAsk, ids["ask2"], graphstore.KindIssue, c.issue)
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
	c.deletePost("comments", ids["d1"], cvPerson)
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
		by: cvProvenAgent, text: "A requirement the agent withdrew."})
	ids["ch3"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: withdrawn, at: cvAt(28),
		text: "The check of a withdrawn requirement stays.", serves: []string{withdrawn, ids["r3"]}})
	ids["c1-r4"] = c.comment(cvAgent, "I added the date rule to the requirements below.", cvAt(31), ids["c1"])
	c.restate("requirement", withdrawn, graphstore.StateGone, cvProvenAgent, cvAt(29))
	ids["withdrawn"] = withdrawn
	return cvFixture{cvSeed: c, ids: ids}
}

var cvFixtureOrder = []string{
	"ask1", "ask1-reply", "r1", "ch1", "r2", "ch2", "ask2",
	"c1", "c1-r1", "c1-r2", "c1-r3", "r3", "withdrawn", "ch3", "c1-r4",
	"m1", "m1-r1", "r4", "k1", "r5", "d1", "d1-r1", "r6",
}

func TestConversationViewListsTheExchangeInPreOrder(t *testing.T) {
	t.Parallel()
	f := seedCVFixture(t, "CVORD")
	page := f.read("alice", "", true)
	if got, want := cvIDs(page.Nodes), cvNamed(f.ids, cvFixtureOrder...); !slices.Equal(got, want) {
		t.Fatalf("nodes = %v, want %v", cvNames(f.ids, got), cvFixtureOrder)
	}
	if page.View != requestkit.ConversationViewForTest || page.Cursor != nil || page.Remaining != nil {
		t.Fatalf("view=%q cursor=%v remaining=%v, want conversation on one page", page.View, page.Cursor, page.Remaining)
	}
	byName := map[string]displaymodel.IssueTreeNode{}
	for index, name := range cvFixtureOrder {
		byName[name] = page.Nodes[index]
	}
	parents := map[string]string{
		"ask1": "", "ask1-reply": "ask1", "r1": "ask1", "ch1": "r1", "r2": "ask1", "ch2": "ask1", "ask2": "",
		"c1": "", "c1-r1": "c1", "c1-r2": "c1-r1", "c1-r3": "c1-r2", "c1-r4": "c1", "r3": "c1", "withdrawn": "c1", "ch3": "withdrawn",
		"m1": "", "m1-r1": "m1", "r4": "m1", "k1": "", "r5": "k1", "d1": "", "d1-r1": "d1", "r6": "d1",
	}
	children := map[string]int{"ask1": 4, "r1": 1, "c1": 4, "c1-r1": 1, "c1-r2": 1, "withdrawn": 1, "m1": 2, "k1": 1, "d1": 2}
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
		if len(node.TextTree) == 0 && name != "d1" {
			t.Errorf("%s has no text_tree under Dispatch-Trees: 1", name)
		}
		wantUnder := ""
		if name == "ask2" {
			wantUnder = "dispatch://" + f.issue
		}
		if node.Under != wantUnder {
			t.Errorf("%s under = %q, want %q: only ask2 stands where its part_of names", name, node.Under, wantUnder)
		}
		if node.State == "rejected" || node.RejectedBy != nil || node.RejectedAt != nil {
			t.Errorf("%s reads as rejected (%s by %+v at %v): no person rejected a node of this tree", name, node.State, node.RejectedBy, node.RejectedAt)
		}
		if name != "withdrawn" && (node.State == "withdrawn" || node.WithdrawnBy != nil || node.WithdrawnAt != nil) {
			t.Errorf("%s reads as withdrawn (%s by %+v at %v)", name, node.State, node.WithdrawnBy, node.WithdrawnAt)
		}
	}
	if node := byName["d1"]; node.State != "deleted" || node.Text != "" || node.DeletedBy == nil || node.DeletedBy.Kind != "user" ||
		node.DeletedBy.ID != "alice" || node.DeletedAt == nil {
		t.Errorf("the post its author deleted, with a reply and r6 under it, reads as %s with text %q, deleted by %+v at %v; want deleted by alice with no text",
			node.State, node.Text, node.DeletedBy, node.DeletedAt)
	}
	if node := byName["withdrawn"]; node.State != "withdrawn" || node.WithdrawnBy == nil || node.WithdrawnBy.ID != cvProvenAgent.ID ||
		node.WithdrawnAt == nil || !node.WithdrawnAt.Equal(cvAt(29)) {
		t.Errorf("the requirement its writer withdrew, with ch3 under it, reads as %s, withdrawn by %+v at %v; want withdrawn by %s at %v",
			node.State, node.WithdrawnBy, node.WithdrawnAt, cvProvenAgent.ID, cvAt(29))
	}
	for name, want := range map[string]string{
		"ch3": "A requirement the agent withdrew.", "ch1": "Exports go to object storage.",
		"r5": "ISO 8601", "d1-r1": "", "r6": "",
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

	f.restate("requirement", f.ids["withdrawn"], graphstore.StateProposed, cvProvenAgent, cvAt(32))
	restored := f.read("alice", "", false)
	if got := cvIDs(restored.Nodes); !slices.Equal(got, cvNamed(f.ids, cvFixtureOrder...)) {
		t.Fatalf("after the restore of its requirement: nodes = %v, want %v", cvNames(f.ids, got), cvFixtureOrder)
	}
	back := restored.Nodes[slices.Index(cvFixtureOrder, "withdrawn")]
	if back.State != graphstore.StateProposed || back.WithdrawnBy != nil || back.WithdrawnAt != nil || back.Parent.ID != f.ids["c1"] || back.ChildCount != 1 {
		t.Fatalf("after the restore: the requirement reads as %s (withdrawn by %+v at %v) under %+v with %d children; want proposed under c1 with ch3",
			back.State, back.WithdrawnBy, back.WithdrawnAt, back.Parent, back.ChildCount)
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
		), placed as (
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'comment', roots.id::text, 'part_of', 'issue', $1, roots.created_at, $4::jsonb, 0, true from roots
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
	c.place(graphstore.KindComment, lateRoot, graphstore.KindIssue, c.issue)
	if last := first.Nodes[199]; last.Parent == nil || last.Parent.ID != first.Nodes[198].ID {
		t.Fatalf("the first page ends with %s under %+v, want a reply to the root before it", last.ID, last.Parent)
	}
	c.deletePost("comments", first.Nodes[198].ID, cvPerson)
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

	c.deletePost("comments", first.Nodes[199].ID, cvPerson)
	if back := c.request(*first.Cursor, asReader("alice", false)); back.Code != http.StatusBadRequest ||
		!strings.Contains(back.Body.String(), "read the first page again") {
		t.Fatalf("a cursor after a post deleted with nothing under it: status=%d body=%s, want 400", back.Code, back.Body.String())
	}

	raw, err := base64.RawURLEncoding.DecodeString(*first.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	var stale issues.TreeCursorForTest
	if err := json.Unmarshal(raw, &stale); err != nil || stale.Node == nil {
		t.Fatalf("decode the first page's cursor %s: %v", raw, err)
	}
	stale.Node.ID = uuid.NewString()
	refused := c.request(*issues.TreeCursorEncodeForTest(stale, nil), asReader("alice", false))
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "read the first page again") {
		t.Fatalf("a cursor after a node the issue does not hold: status=%d body=%s, want 400", refused.Code, refused.Body.String())
	}
}

func TestConversationHoldsWhatStandsUnderTheIssueAndEachThreadARequirementStandsIn(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVTHR", "Which threads stand")
	ids := map[string]string{}
	agentOnly := c.comment(cvAgent, "An agent's note.", cvAt(1), "")
	c.comment(cvAgent, "The agent's follow-up.", cvAt(2), agentOnly)
	personOnly := c.comment(cvPerson, "A person's post that nothing stands under.", cvAt(3), "")
	c.comment(cvAgent, "An agent's answer to the person.", cvAt(4), personOnly)
	c.ask("An open question that stands nowhere?", cvAt(5), "Yes", "No")
	c.message(cvPerson, "A person's message that nothing stands under.", cvAt(6), "")
	ids["placed"] = c.comment(cvAgent, "An agent's post under the issue.", cvAt(7), "")
	c.place(graphstore.KindComment, ids["placed"], graphstore.KindIssue, c.issue)
	ids["placed-1"] = c.comment(cvAgent, "An agent's reply to it.", cvAt(8), ids["placed"])
	ids["deep"] = c.comment(cvAgent, "An agent's question to the room.", cvAt(9), "")
	ids["deep-1"] = c.comment(cvAgent, "A second agent's view.", cvAt(10), ids["deep"])
	ids["deep-2"] = c.comment(cvPerson, "A person settles it deep in the thread.", cvAt(11), ids["deep-1"])
	ids["deep-side"] = c.comment(cvAgent, "A side remark in the same thread.", cvAt(12), ids["deep"])
	ids["deep-r"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["deep-2"], at: cvAt(13),
		text: "A requirement deep in a thread holds the whole thread."})
	ids["m"] = c.message(cvAgent, "An agent's message.", cvAt(14), "")
	ids["m-1"] = c.message(cvPerson, "The person's answer.", cvAt(15), ids["m"])
	ids["m-r"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindMessage, parentID: ids["m-1"], at: cvAt(16),
		text: "A requirement under a message's reply holds the message."})
	ids["m-ch"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["m-r"], at: cvAt(17),
		text: "Its check.", serves: []string{ids["m-r"]}})
	format := c.ask("Which format should the export use?", cvAt(18), "CSV", "JSON")
	ids["ask"] = format.ID
	ids["ask-1"] = c.askReply(cvPerson, "CSV, please.", cvAt(19), format.ID)
	ids["ask-r"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["ask-1"], at: cvAt(20),
		text: "The export writes CSV."})

	page := c.read("alice", "", false)
	order := []string{"placed", "placed-1", "deep", "deep-1", "deep-2", "deep-r", "deep-side", "m", "m-1", "m-r", "m-ch",
		"ask", "ask-1", "ask-r"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("nodes = %v, want %v", cvNames(ids, got), order)
	}
	for index, name := range order {
		wantUnder := ""
		if name == "placed" {
			wantUnder = "dispatch://" + c.issue
		}
		if got := page.Nodes[index].Under; got != wantUnder {
			t.Errorf("%s under = %q, want %q", name, got, wantUnder)
		}
	}
}

func TestConversationShowsEachReaderOnlyWhatTheyMaySee(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVPRV", "Private notes in the conversation")
	ids := map[string]string{}
	ids["private"] = c.privateComment("A note only its author sees.", cvAt(1), "")
	c.place(graphstore.KindComment, ids["private"], graphstore.KindIssue, c.issue)
	ids["private-r"] = c.comment(cvPerson, "A reply the project sees.", cvAt(2), ids["private"])
	ids["agent"] = c.comment(cvAgent, "An agent's root.", cvAt(3), "")
	c.place(graphstore.KindComment, ids["agent"], graphstore.KindIssue, c.issue)
	ids["agent-r"] = c.privateComment("A private answer to the agent.", cvAt(4), ids["agent"])

	author := c.read("alice", "", false)
	if want := []string{"private", "private-r", "agent", "agent-r"}; !slices.Equal(cvIDs(author.Nodes), cvNamed(ids, want...)) {
		t.Fatalf("alice reads %v, want %v", cvNames(ids, cvIDs(author.Nodes)), want)
	}
	if author.Nodes[0].Visibility != graphstore.VisibilityAuthor || author.Nodes[1].Parent.ID != ids["private"] {
		t.Fatalf("alice reads the private note as %s and its reply under %+v", author.Nodes[0].Visibility, author.Nodes[1].Parent)
	}
	other := c.read("bob", "", false)
	if want := []string{"private-r", "agent"}; !slices.Equal(cvIDs(other.Nodes), cvNamed(ids, want...)) {
		t.Fatalf("bob reads %v, want %v", cvNames(ids, cvIDs(other.Nodes)), want)
	}
	if parent := other.Nodes[0].Parent; parent.Kind != graphstore.KindIssue || parent.ID != c.issue || parent.FirstLine != "Private notes in the conversation" {
		t.Fatalf("bob reads the reply under %+v, want the issue", parent)
	}
	if other.Nodes[0].Under != "" || other.Nodes[1].Under != "dispatch://"+c.issue || other.Nodes[1].ChildCount != 0 {
		t.Fatalf("bob reads the reply under %q and the agent's root under %q with %d children, want no under, the issue and none",
			other.Nodes[0].Under, other.Nodes[1].Under, other.Nodes[1].ChildCount)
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
		post := c.comment(cvPerson, words(size), cvStart.Add(time.Duration(n)*time.Minute), "")
		c.place(graphstore.KindComment, post, graphstore.KindIssue, c.issue)
		want = append(want, post)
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
	cvPlace(t, rig.Database, graphstore.KindComment, root, graphstore.KindIssue, parent)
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
	post := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a person's post", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'A post to read.')`,
		post, issue, cvPerson)
	cvPlace(t, rig.Database, graphstore.KindComment, post, graphstore.KindIssue, issue)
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
			c.value("requirement", ids[204], graphstore.AttributePlace, "0", cvAt(300))
		}},
		{"a node of the page moves after its last node", func(c cvSeed, _, _ string, ids []string, _ string) {
			c.value("requirement", ids[10], graphstore.AttributePlace, "b", cvAt(300))
		}},
	} {
		t.Run(move.name, func(t *testing.T) {
			t.Parallel()
			c := newCVSeed(t, "CVMOV", "Requirements that move")
			root := c.comment(cvPerson, "The first post.", cvAt(1), "")
			later := c.comment(cvPerson, "A later post.", cvAt(1000), "")
			c.place(graphstore.KindComment, later, graphstore.KindIssue, c.issue)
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

func TestConversationKeepsADeletedPostWhileWordsStandUnderIt(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVDEL", "Deleted posts")
	ids := map[string]string{}
	root := func(name, author, body string, minute int) {
		ids[name] = c.comment(author, body, cvAt(minute), "")
		c.place(graphstore.KindComment, ids[name], graphstore.KindIssue, c.issue)
	}
	root("agent", cvAgent, "An agent's post a person answered.", 1)
	ids["agent-r"] = c.comment(cvPerson, "A person's answer to the agent.", cvAt(2), ids["agent"])
	root("own", cvPerson, "A person's post two replies answer.", 3)
	ids["own-agent"] = c.comment(cvAgent, "An agent's reply to the person.", cvAt(4), ids["own"])
	ids["own-person"] = c.comment(cvPerson, "Another person's reply.", cvAt(5), ids["own"])
	root("bare", cvAgent, "An agent's post nothing answers.", 6)
	root("chain", cvPerson, "A post whose one reply was deleted too.", 7)
	ids["chain-r"] = c.comment(cvAgent, "A reply that was deleted.", cvAt(8), ids["chain"])
	ids["message"] = c.message(cvPerson, "A message a requirement stands under.", cvAt(9), "")
	ids["message-r"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindMessage, parentID: ids["message"], at: cvAt(10),
		text: "The export names its files by date.", rank: "a0"})
	before := []string{"agent", "agent-r", "own", "own-agent", "own-person", "bare", "chain", "chain-r", "message", "message-r"}
	if got := cvIDs(c.read("alice", "", false).Nodes); !slices.Equal(got, cvNamed(ids, before...)) {
		t.Fatalf("before the deletes alice reads %v, want %v", cvNames(ids, got), before)
	}

	c.deletePost("comments", ids["agent"], cvAgent)
	c.deletePost("comments", ids["own"], cvPerson)
	c.deletePost("comments", ids["bare"], cvAgent)
	c.deletePost("comments", ids["chain-r"], cvAgent)
	c.deletePost("comments", ids["chain"], cvPerson)
	c.deletePost("messages", ids["message"], cvPerson)
	page := c.read("alice", "", false)
	order := []string{"agent", "agent-r", "own", "own-agent", "own-person", "message", "message-r"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("after the deletes alice reads %v, want %v: a deleted post with nothing listed under it is not in the read",
			cvNames(ids, got), order)
	}
	byName := map[string]displaymodel.IssueTreeNode{}
	for index, name := range order {
		byName[name] = page.Nodes[index]
	}
	for _, row := range []struct {
		name, by string
		children int
	}{{"agent", "conversation-agent", 1}, {"own", "alice", 2}, {"message", "alice", 1}} {
		node := byName[row.name]
		if node.State != "deleted" || node.Text != "" || node.DeletedBy == nil || node.DeletedBy.ID != row.by || node.DeletedAt == nil {
			t.Errorf("%s reads as %s with text %q, deleted by %+v at %v; want deleted by %s with no text",
				row.name, node.State, node.Text, node.DeletedBy, node.DeletedAt, row.by)
		}
		if node.Parent == nil || node.Parent.Kind != graphstore.KindIssue || node.Parent.ID != c.issue || node.ChildCount != row.children {
			t.Errorf("%s stands under %+v with %d children, want the issue and %d", row.name, node.Parent, node.ChildCount, row.children)
		}
	}
	for name, parent := range map[string]string{"agent-r": "agent", "own-agent": "own", "own-person": "own", "message-r": "message"} {
		node := byName[name]
		if node.State == "deleted" || node.Parent == nil || node.Parent.ID != ids[parent] || node.Parent.FirstLine != "" {
			t.Errorf("%s reads as %s under %+v, want it under the deleted %s, whose words are gone", name, node.State, node.Parent, parent)
		}
	}
}

func TestConversationKeepsARetractedQuestionWhileWordsStandUnderIt(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVRET", "Retracted questions")
	ids := map[string]string{}
	ask := func(name, question string, minute int) model.Ask {
		asked := c.ask(question, cvAt(minute), "Yes", "No")
		ids[name] = asked.ID
		c.place(graphstore.KindAsk, asked.ID, graphstore.KindIssue, c.issue)
		return asked
	}
	ask("bare", "Should the export skip empty days?", 1)
	ask("placed", "Should the export write a header row?", 2)
	ids["placed-c"] = c.comment(cvPerson, "Yes, a header row helps the reporting job.", cvAt(3), "")
	c.place(graphstore.KindComment, ids["placed-c"], graphstore.KindAsk, ids["placed"])
	ask("replied", "Should the export compress its files?", 4)
	ids["replied-r"] = c.askReply(cvPerson, "No, the reporting job reads plain files.", cvAt(5), ids["replied"])
	apitest.AnswerPartAsk(t, c.handler, ask("answered", "Should the export run on weekends?", 6), "alice", []string{"Yes"}, "")
	ask("resolved", "Should the export keep a log?", 7)
	settle := func(name, kind string) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, c.handler, http.MethodPost, "/api/v1/asks/"+ids[name]+"/resolve",
			map[string]any{"kind": kind, "reason": "No longer needed.", "actor": apitest.SessionActor()})
	}
	for name, kind := range map[string]string{"bare": "retracted", "placed": "retracted", "replied": "retracted", "resolved": "resolved"} {
		if response := settle(name, kind); response.Code != http.StatusOK {
			t.Fatalf("close %s as %s: status=%d body=%s", name, kind, response.Code, response.Body.String())
		}
	}
	if response := settle("answered", "retracted"); response.Code == http.StatusOK || !strings.Contains(response.Body.String(), "already answered") {
		t.Fatalf("retract the answered question: status=%d body=%s, want it refused as already answered", response.Code, response.Body.String())
	}

	page := c.read("alice", "", false)
	order := []string{"placed", "placed-c", "replied", "replied-r", "answered", "resolved"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("alice reads %v, want %v: a retracted question with nothing under it is not in the read", cvNames(ids, got), order)
	}
	byName := map[string]displaymodel.IssueTreeNode{}
	for index, name := range order {
		byName[name] = page.Nodes[index]
	}
	for name, question := range map[string]string{"placed": "Should the export write a header row?", "replied": "Should the export compress its files?"} {
		node := byName[name]
		if node.State != "withdrawn" || node.WithdrawnBy == nil || node.WithdrawnBy.Kind != "session" || node.WithdrawnBy.ID != "session-0123456789abcdef" ||
			node.WithdrawnAt == nil || node.WithdrawnAt.IsZero() || node.RejectedBy != nil || node.Text != question || node.Under != "dispatch://"+c.issue {
			t.Errorf("%s reads as %s, withdrawn by %+v at %v, with text %q and under %q; want withdrawn by the session that retracted it, its question and the issue",
				name, node.State, node.WithdrawnBy, node.WithdrawnAt, node.Text, node.Under)
		}
	}
	if node := byName["placed-c"]; node.Parent == nil || node.Parent.ID != ids["placed"] || node.Under != "dispatch://"+c.issue+"/ask/"+ids["placed"] {
		t.Errorf("the comment placed under the retracted question stands under %+v with under %q, want the question", node.Parent, node.Under)
	}
	if node := byName["replied-r"]; node.Parent == nil || node.Parent.ID != ids["replied"] || node.Under != "" {
		t.Errorf("the reply to the retracted question stands under %+v with under %q, want the question and no under", node.Parent, node.Under)
	}
	if node := byName["answered"]; node.State == "withdrawn" || node.WithdrawnBy != nil || node.Answer == nil {
		t.Errorf("the answered question reads as %s, withdrawn by %+v, with answer %+v; want it with its answer", node.State, node.WithdrawnBy, node.Answer)
	}
	if node := byName["resolved"]; node.State == "withdrawn" || node.WithdrawnBy != nil {
		t.Errorf("the resolved question reads as %s, withdrawn by %+v; a resolve is no withdrawal", node.State, node.WithdrawnBy)
	}
}

func TestConversationRefusesACursorOnAPostTheReaderMayNotSeeAsOnOneThatIsNot(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVHID", "A cursor on a post the reader may not see")
	apitest.SeedExec(t, c.database, "201 posts under the issue", `
		with posts as (
			insert into comments (id, issue_key, author, body, created_at)
			select gen_random_uuid(), $1, $3::jsonb, 'Post ' || n, $2::timestamptz + n * interval '1 minute'
			from generate_series(1, 201) n
			returning id, created_at
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'comment', posts.id::text, 'part_of', 'issue', $1, posts.created_at, $4::jsonb, 0, true from posts`,
		c.issue, cvStart, cvPerson, cvAgent)
	private := c.privateComment("A note only its author sees.", cvAt(50).Add(time.Second), "")
	c.place(graphstore.KindComment, private, graphstore.KindIssue, c.issue)

	after := func(login, id string, wantPrivate bool) *httptest.ResponseRecorder {
		t.Helper()
		first := c.read(login, "", false)
		if len(first.Nodes) != 200 || first.Cursor == nil || slices.Contains(cvIDs(first.Nodes), private) != wantPrivate {
			t.Fatalf("%s's first page holds %d nodes with cursor %v, want 200 and a cursor; the private note in it: %t",
				login, len(first.Nodes), first.Cursor, wantPrivate)
		}
		raw, err := base64.RawURLEncoding.DecodeString(*first.Cursor)
		if err != nil {
			t.Fatal(err)
		}
		var cursor issues.TreeCursorForTest
		if err := json.Unmarshal(raw, &cursor); err != nil || cursor.Node == nil {
			t.Fatalf("decode %s's cursor %s: %v", login, raw, err)
		}
		node := *cursor.Node
		node.Kind, node.ID = graphstore.KindComment, id
		cursor.Node = &node
		return c.request(*issues.TreeCursorEncodeForTest(cursor, nil), asReader(login, false))
	}
	if own := after("alice", private, true); own.Code != http.StatusOK {
		t.Fatalf("alice, who wrote the note, pages on after it: status=%d body=%s, want 200", own.Code, own.Body.String())
	}
	hidden, absent := after("bob", private, false), after("bob", uuid.NewString(), false)
	if hidden.Code != http.StatusBadRequest || hidden.Code != absent.Code || hidden.Body.String() != absent.Body.String() {
		t.Fatalf("a cursor on the note bob may not see answers status=%d body=%s; on a post that is not, status=%d body=%s; want one 400 alike",
			hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
	}
}

func TestAThreadOnADocumentsTextStandsInTheReadOnlyWhileARequirementStandsInIt(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVTXT", "Threads on a document's text")
	notes := testserver.CreateIssueDocument(t, c.handler, c.issue, "notes.md", "The export runs at night.\n")
	root := c.comment(cvPerson, "A person's post.", cvAt(1), "")
	c.place(graphstore.KindComment, root, graphstore.KindIssue, c.issue)
	c.comment(cvAgent, "An agent's note.", cvAt(2), "")
	onSpec := c.anchoredComment(cvPerson, "This line reads two ways.", cvAt(3), c.spec(), strings.Repeat("quoted words ", 20))
	reply := c.comment(cvAgent, "I will reword it.", cvAt(4), onSpec)
	answer := c.comment(cvPerson, "Yes, so that it reads one way.", cvAt(5), reply)
	onNotes := c.anchoredComment(cvPerson, "Night is vague.", cvAt(6), notes.ID, "runs at night")
	want := func(when string, page displaymodel.IssueTreeRead, ids ...string) {
		t.Helper()
		if !slices.Equal(cvIDs(page.Nodes), ids) {
			t.Fatalf("%s: nodes %v, want %v", when, cvIDs(page.Nodes), ids)
		}
	}
	want("with no requirement on the text", c.read("alice", "", false), root)

	underAnswer := c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: answer, at: cvAt(7), by: cvProvenAgent,
		text: "The line reads one way.", rank: "a"})
	underNotes := c.node(cvNode{kind: "requirement", parentKind: "comment", parentID: onNotes, at: cvAt(8), by: cvProvenAgent,
		text: "The export starts at 01:00.", rank: "a"})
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

	c.restate("requirement", underAnswer, graphstore.StateGone, cvProvenAgent, cvAt(9))
	c.restate("requirement", underNotes, graphstore.StateGone, model.BrowserActor("alice"), cvAt(9))
	page = c.read("alice", "", false)
	want("once its writer withdrew one requirement and a person rejected the other", page, root, onNotes, underNotes)
	if page.Nodes[2].State != "rejected" {
		t.Fatalf("the requirement a person rejected reads as %s, want rejected", page.Nodes[2].State)
	}
}

func TestConversationMarksWhatAPersonRejectedAndWhatItsWriterWithdrew(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVREJ", "Rejected and withdrawn proposals")
	ids := map[string]string{}
	ids["post"] = c.comment(cvPerson, "The export must be resumable.", cvAt(1), "")
	c.place(graphstore.KindComment, ids["post"], graphstore.KindIssue, c.issue)
	ids["kept"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(2),
		by: cvProvenAgent, text: "A run can stop at any file.", rank: "a"})
	ids["rejected"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(3),
		by: cvProvenAgent, text: "A stopped run starts again from its first file.", rank: "a0"})
	ids["rejected-ch"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["rejected"], at: cvAt(4),
		by: cvProvenAgent, text: "A killed run writes its first file again.", rank: "a0", serves: []string{ids["rejected"]}})
	ids["withdrawn"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(5),
		by: cvProvenAgent, text: "A run keeps a marker of its last file.", rank: "a1"})
	ids["withdrawn-ch"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["withdrawn"], at: cvAt(6),
		by: cvProvenAgent, text: "A killed run starts after its marker.", rank: "a0", serves: []string{ids["withdrawn"], ids["kept"]}})
	ids["bare"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(7),
		by: cvProvenAgent, text: "A run keeps no marker.", rank: "a15"})
	ids["bare-ch"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["bare"], at: cvAt(8),
		by: cvProvenAgent, text: "A killed run leaves no marker file.", rank: "a0", serves: []string{ids["bare"]}})
	ids["unproven"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(9),
		text: "A run writes each file once.", rank: "a2"})
	person := model.BrowserActor("alice")
	for _, own := range []struct{ name, text, rank string }{
		{"own", "A run names its files by date.", "a3"},
		{"own-bare", "A run names its files by number.", "a4"},
		{"acted", "A run keeps its files for a week.", "a5"},
		{"tokened", "A run keeps its files for a month.", "a6"},
		{"barred", "A run keeps its files for a year.", "a7"},
	} {
		ids[own.name] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(9),
			by: person, text: own.text, rank: own.rank})
	}
	ids["own-ch"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["own"], at: cvAt(9),
		by: cvProvenAgent, text: "Each file's name parses as a date.", rank: "a0", serves: []string{ids["own"], ids["kept"]}})
	acting := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Session: "conversation-agent", SessionProven: true}}
	token := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{TokenID: "token-of-alice"}}
	bar := model.Actor{Kind: "user", ID: "alice", Act: &model.ActorAct{Agent: model.ActAgentCommandBar, Run: "run-of-alice"}}
	c.restate("check", ids["rejected-ch"], graphstore.StateGone, person, cvAt(10))
	c.restate("requirement", ids["rejected"], graphstore.StateGone, person, cvAt(11))
	c.restate("requirement", ids["withdrawn"], graphstore.StateGone, cvProvenAgent, cvAt(12))
	c.restate("check", ids["bare-ch"], graphstore.StateGone, cvProvenAgent, cvAt(12))
	c.restate("requirement", ids["bare"], graphstore.StateGone, cvProvenAgent, cvAt(12))
	apitest.SeedExec(t, c.database, "a delete its own session wrote, which no proof ties to the session that made the requirement", `
		with gone as (update graph_nodes set state = 'gone' where kind = 'requirement' and id = $1 returning id)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select 'requirement', gone.id, 'state', 'value', 'gone', $2, $3::jsonb, 0, true from gone`, ids["unproven"], cvAt(13), cvAgent)
	c.restate("requirement", ids["own"], graphstore.StateGone, person, cvAt(14))
	c.restate("requirement", ids["own-bare"], graphstore.StateGone, person, cvAt(14))
	c.goneUnguarded("requirement", ids["acted"], acting, cvAt(15))
	c.goneUnguarded("requirement", ids["tokened"], token, cvAt(16))
	c.goneUnguarded("requirement", ids["barred"], bar, cvAt(17))

	page := c.read("alice", "", false)
	storetest.LeaveWritersToEvents(t, c.database, graphstore.AttributeState)
	if left := c.read("alice", "", false); !reflect.DeepEqual(left.Nodes, page.Nodes) {
		t.Errorf("with each writer of a state in its event alone the conversation reads\n%+v\nwant it as with each writer in its tuple\n%+v", left.Nodes, page.Nodes)
	}
	order := []string{"post", "kept", "rejected", "rejected-ch", "withdrawn", "withdrawn-ch", "unproven", "own", "own-ch", "acted", "tokened", "barred"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("nodes = %v, want %v: a withdrawn requirement with its withdrawn check and nothing else under it is not in the read",
			cvNames(ids, got), order)
	}
	byName := map[string]displaymodel.IssueTreeNode{}
	for index, name := range order {
		byName[name] = page.Nodes[index]
	}
	for _, row := range []struct {
		name, parent string
		by           model.Actor
		at           time.Time
	}{
		{"rejected", "post", person, cvAt(11)},
		{"rejected-ch", "rejected", person, cvAt(10)},
		{"unproven", "post", cvAgentActor, cvAt(13)},
		{"acted", "post", acting, cvAt(15)},
		{"tokened", "post", token, cvAt(16)},
		{"barred", "post", bar, cvAt(17)},
	} {
		node := byName[row.name]
		if node.State != "rejected" || node.RejectedBy == nil || node.RejectedBy.Kind != row.by.Kind || node.RejectedBy.ID != row.by.ID ||
			node.RejectedAt == nil || !node.RejectedAt.Equal(row.at) || node.WithdrawnBy != nil || node.WithdrawnAt != nil {
			t.Errorf("%s reads as %s, rejected by %+v at %v, withdrawn by %+v; want rejected by %s/%s at %v", row.name, node.State,
				node.RejectedBy, node.RejectedAt, node.WithdrawnBy, row.by.Kind, row.by.ID, row.at)
		}
		if node.Parent == nil || node.Parent.ID != ids[row.parent] {
			t.Errorf("%s stands under %+v, want %s", row.name, node.Parent, row.parent)
		}
	}
	for _, row := range []struct {
		name string
		by   model.Actor
		at   time.Time
	}{{"withdrawn", cvProvenAgent, cvAt(12)}, {"own", person, cvAt(14)}} {
		node := byName[row.name]
		if node.State != "withdrawn" || node.WithdrawnBy == nil || node.WithdrawnBy.Kind != row.by.Kind || node.WithdrawnBy.ID != row.by.ID ||
			node.WithdrawnAt == nil || !node.WithdrawnAt.Equal(row.at) || node.RejectedBy != nil || node.RejectedAt != nil ||
			node.Parent == nil || node.Parent.ID != ids["post"] || node.ChildCount != 1 {
			t.Errorf("%s, withdrawn with a check under it, reads as %s (withdrawn by %+v at %v, rejected by %+v) under %+v with %d children; "+
				"want withdrawn by its writer %s/%s at %v under the post with its check", row.name, node.State, node.WithdrawnBy, node.WithdrawnAt,
				node.RejectedBy, node.Parent, node.ChildCount, row.by.Kind, row.by.ID, row.at)
		}
	}
	if node := byName["withdrawn-ch"]; node.State != graphstore.StateProposed || node.RejectedBy != nil || node.WithdrawnBy != nil ||
		node.Parent == nil || node.Parent.ID != ids["withdrawn"] {
		t.Errorf("the check of the withdrawn requirement reads as %s (rejected by %+v, withdrawn by %+v) under %+v, want proposed under it",
			node.State, node.RejectedBy, node.WithdrawnBy, node.Parent)
	}
	if got := byName["post"].ChildCount; got != 8 {
		t.Errorf("the post has %d children, want 8: the kept requirement, the rejected one, the withdrawn one with its check, the unproven one, "+
			"the person's own with its check, and the three that a session, a token and a run of the command bar deleted for her", got)
	}
}

func TestConversationKeepsAWithdrawnRequirementWhileAPersonsWordsStandUnderIt(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVWDR", "A withdrawn proposal with answers under it")
	ids := map[string]string{}
	alice := model.BrowserActor("alice")
	ids["post"] = c.comment(cvPerson, "The export must survive a restart.", cvAt(1), "")
	c.place(graphstore.KindComment, ids["post"], graphstore.KindIssue, c.issue)
	ids["proposal"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(2),
		by: cvProvenAgent, text: "A restarted export starts from its first file.", rank: "a0"})
	ids["comment"] = c.comment(cvPerson, "Only if no file was written yet.", cvAt(3), "")
	c.place(graphstore.KindComment, ids["comment"], "requirement", ids["proposal"])
	question := c.ask("Does a half-written file count as written?", cvAt(4), "Yes", "No")
	ids["question"] = question.ID
	c.place(graphstore.KindAsk, ids["question"], graphstore.KindComment, ids["comment"])
	apitest.AnswerPartAsk(t, c.handler, question, "alice", []string{"No"}, "A half-written file is written again.")
	ids["accepted"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindAsk, parentID: ids["question"], at: cvAt(5),
		state: graphstore.StateSettled, by: alice, text: "A restarted export writes a half-written file again.", rank: "a0"})
	ids["bare"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(6),
		by: cvProvenAgent, text: "A restarted export keeps no marker.", rank: "a1"})

	ids["thread"] = c.message(cvAgent, "The nightly run stopped at 03:00.", cvAt(7), "")
	ids["thread-reply"] = c.message(cvPerson, "It must go on where it stopped.", cvAt(8), ids["thread"])
	ids["legacy"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindMessage, parentID: ids["thread-reply"], at: cvAt(9),
		by: cvProvenAgent, text: "A stopped run goes on from its last file.", rank: "a0"})
	ids["legacy-comment"] = c.comment(cvPerson, "From its last whole file.", cvAt(10), "")
	c.place(graphstore.KindComment, ids["legacy-comment"], "requirement", ids["legacy"])
	legacyQuestion := c.ask("Should the run log where it went on?", cvAt(11), "Yes", "No")
	ids["legacy-question"] = legacyQuestion.ID
	c.place(graphstore.KindAsk, ids["legacy-question"], graphstore.KindComment, ids["legacy-comment"])
	apitest.AnswerPartAsk(t, c.handler, legacyQuestion, "alice", []string{"Yes"}, "Yes, one line for each restart.")

	for _, name := range []string{"proposal", "bare", "legacy"} {
		c.restate("requirement", ids[name], graphstore.StateGone, cvProvenAgent, cvAt(20))
	}
	page := c.read("alice", "", false)
	order := []string{"post", "proposal", "comment", "question", "accepted", "thread", "thread-reply", "legacy", "legacy-comment", "legacy-question"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("nodes = %v, want %v", cvNames(ids, got), order)
	}
	if page.Cursor != nil || page.Remaining != nil {
		t.Fatalf("cursor %v and remaining %v, want one page", page.Cursor, page.Remaining)
	}
	byName := map[string]displaymodel.IssueTreeNode{}
	for index, name := range order {
		byName[name] = page.Nodes[index]
	}
	for _, name := range []string{"proposal", "legacy"} {
		node := byName[name]
		if node.State != "withdrawn" || node.WithdrawnBy == nil || node.WithdrawnBy.ID != cvProvenAgent.ID ||
			node.WithdrawnAt == nil || !node.WithdrawnAt.Equal(cvAt(20)) || node.RejectedBy != nil || node.ChildCount != 1 {
			t.Errorf("%s reads as %s, withdrawn by %+v at %v, rejected by %+v, with %d children; want withdrawn by its session at %v with the comment under it",
				name, node.State, node.WithdrawnBy, node.WithdrawnAt, node.RejectedBy, node.ChildCount, cvAt(20))
		}
	}
	for _, row := range []struct {
		name, parent, under string
		children            int
	}{
		{"post", "", "dispatch://" + c.issue, 1},
		{"proposal", "post", "", 1},
		{"comment", "proposal", "dispatch://requirement/" + ids["proposal"], 1},
		{"question", "comment", "dispatch://" + c.issue + "/comment/" + ids["comment"], 1},
		{"accepted", "question", "", 0},
		{"thread", "", "", 1},
		{"thread-reply", "thread", "", 1},
		{"legacy", "thread-reply", "", 1},
		{"legacy-comment", "legacy", "dispatch://requirement/" + ids["legacy"], 1},
		{"legacy-question", "legacy-comment", "dispatch://" + c.issue + "/comment/" + ids["legacy-comment"], 0},
	} {
		node := byName[row.name]
		parent := c.issue
		if row.parent != "" {
			parent = ids[row.parent]
		}
		if node.Parent == nil || node.Parent.ID != parent || node.Under != row.under || node.ChildCount != row.children {
			t.Errorf("%s stands under %+v (under %q) with %d children, want %s (under %q) with %d", row.name, node.Parent, node.Under,
				node.ChildCount, row.parent, row.under, row.children)
		}
	}
	for _, name := range []string{"question", "legacy-question"} {
		if answer := byName[name].Answer; answer == nil || answer.By.ID != "alice" {
			t.Errorf("%s carries the answer %+v, want alice's", name, answer)
		}
	}
	if node := byName["accepted"]; node.State != graphstore.StateSettled {
		t.Errorf("the accepted requirement reads as %s, want settled", node.State)
	}
}

func TestConversationWalksOnBelowARejectedRequirement(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVRSN", "A rejected requirement and its reason")
	ids := map[string]string{}
	ids["post"] = c.comment(cvPerson, "The export must not lose orders.", cvAt(1), "")
	c.place(graphstore.KindComment, ids["post"], graphstore.KindIssue, c.issue)
	ids["rejected"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(2),
		by: cvProvenAgent, text: "An export skips an order it cannot read.", rank: "a0"})
	c.restate("requirement", ids["rejected"], graphstore.StateGone, model.BrowserActor("alice"), cvAt(3))
	ids["reason"] = c.comment(cvPerson, "A skipped order is a lost order: stop the run instead.", cvAt(4), "")
	c.place(graphstore.KindComment, ids["reason"], "requirement", ids["rejected"])
	ids["corrected"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["reason"], at: cvAt(5),
		by: cvProvenAgent, text: "An export stops at an order it cannot read.", rank: "a0"})
	ids["question"] = c.ask("Should a stopped run send an alert?", cvAt(6), "Yes", "No").ID
	c.place(graphstore.KindAsk, ids["question"], "requirement", ids["rejected"])

	page := c.read("alice", "", false)
	order := []string{"post", "rejected", "reason", "corrected", "question"}
	if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, order...)) {
		t.Fatalf("nodes = %v, want %v", cvNames(ids, got), order)
	}
	rejected, reason, corrected, question := page.Nodes[1], page.Nodes[2], page.Nodes[3], page.Nodes[4]
	if rejected.State != "rejected" || rejected.ChildCount != 2 {
		t.Errorf("the rejected requirement reads as %s with %d children, want rejected with the reason and the question", rejected.State, rejected.ChildCount)
	}
	if want := "dispatch://requirement/" + ids["rejected"]; reason.Under != want || question.Under != want ||
		reason.Parent == nil || reason.Parent.ID != ids["rejected"] || question.Parent == nil || question.Parent.ID != ids["rejected"] {
		t.Errorf("the reason stands under %+v (under %q) and the question under %+v (under %q), want the rejected requirement and %s",
			reason.Parent, reason.Under, question.Parent, question.Under, want)
	}
	if corrected.State != graphstore.StateProposed || corrected.Parent == nil || corrected.Parent.ID != ids["reason"] {
		t.Errorf("the corrected requirement reads as %s under %+v, want proposed under the reason", corrected.State, corrected.Parent)
	}
}

func TestConversationSaysWhereEachPlacedAskAndCommentStands(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVUND", "Where each post stands")
	ids := map[string]string{}
	ask := func(name, question string, minute int, toKind, toID string) {
		ids[name] = c.ask(question, cvAt(minute), "Yes", "No").ID
		c.place(graphstore.KindAsk, ids[name], toKind, toID)
	}
	ids["c"] = c.comment(cvPerson, "A post under the issue.", cvAt(1), "")
	c.place(graphstore.KindComment, ids["c"], graphstore.KindIssue, c.issue)
	ids["c-reply"] = c.comment(cvAgent, "A reply to it.", cvAt(2), ids["c"])
	ask("a", "An ask under the issue?", 3, graphstore.KindIssue, c.issue)
	ask("a-c", "An ask under the post?", 4, graphstore.KindComment, ids["c"])
	ask("a-a", "An ask under the ask?", 5, graphstore.KindAsk, ids["a"])
	ids["m"] = c.message(cvPerson, "A message a requirement stands under.", cvAt(6), "")
	ids["m-r"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindMessage, parentID: ids["m"], at: cvAt(7),
		text: "The export names its files by date.", rank: "a0"})
	ask("a-m", "An ask under the message?", 8, graphstore.KindMessage, ids["m"])
	ids["c-r"] = c.comment(cvPerson, "A post under the requirement.", cvAt(9), "")
	c.place(graphstore.KindComment, ids["c-r"], "requirement", ids["m-r"])
	ids["m-r-ch"] = c.node(cvNode{kind: "check", parentKind: "requirement", parentID: ids["m-r"], at: cvAt(10),
		text: "Each file's name parses as a date.", rank: "a0", serves: []string{ids["m-r"]}})
	ask("a-ch", "An ask under the check?", 11, "check", ids["m-r-ch"])
	ids["private"] = c.privateComment("A note only its author sees.", cvAt(12), "")
	c.place(graphstore.KindComment, ids["private"], graphstore.KindIssue, c.issue)
	ask("a-p", "An ask under the private note?", 13, graphstore.KindComment, ids["private"])
	ids["d"] = c.comment(cvPerson, "A post its author deleted.", cvAt(14), "")
	c.place(graphstore.KindComment, ids["d"], graphstore.KindIssue, c.issue)
	ask("a-d", "An ask under the deleted post?", 15, graphstore.KindComment, ids["d"])
	c.deletePost("comments", ids["d"], cvPerson)
	ask("moved", "An ask moved from the issue to the post?", 16, graphstore.KindIssue, c.issue)
	apitest.SeedExec(t, c.database, "take the ask from the issue", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('ask', $1, 'part_of', 'issue', $2, statement_timestamp(), $3::jsonb, 0, false)`, ids["moved"], c.issue, cvAgent)
	c.place(graphstore.KindAsk, ids["moved"], graphstore.KindComment, ids["c"])
	c.place(graphstore.KindAsk, ids["a-m"], graphstore.KindComment, ids["m"])

	address := func(kind, name string) string { return "dispatch://" + c.issue + "/" + kind + "/" + ids[name] }
	type place struct{ parent, under string }
	issue := place{under: "dispatch://" + c.issue}
	want := map[string]place{
		"c": issue, "c-reply": {parent: "c"}, "a-c": {"c", address("comment", "c")}, "moved": {"c", address("comment", "c")},
		"a": issue, "a-a": {"a", address("ask", "a")},
		"m": {}, "a-m": {"m", address("comment", "m")}, "m-r": {parent: "m"},
		"c-r": {"m-r", "dispatch://requirement/" + ids["m-r"]}, "m-r-ch": {parent: "m-r"}, "a-ch": {"m-r-ch", "dispatch://check/" + ids["m-r-ch"]},
		"private": issue, "a-p": {"private", address("comment", "private")}, "d": issue, "a-d": {"d", address("comment", "d")},
	}
	for _, reader := range []struct {
		login string
		order []string
	}{
		{"alice", []string{"c", "c-reply", "a-c", "moved", "a", "a-a", "m", "a-m", "m-r", "c-r", "m-r-ch", "a-ch", "private", "a-p", "d", "a-d"}},
		{"bob", []string{"c", "c-reply", "a-c", "moved", "a", "a-a", "m", "a-m", "m-r", "c-r", "m-r-ch", "a-ch", "a-p", "d", "a-d"}},
	} {
		page := c.read(reader.login, "", false)
		if got := cvIDs(page.Nodes); !slices.Equal(got, cvNamed(ids, reader.order...)) {
			t.Fatalf("%s reads %v, want %v", reader.login, cvNames(ids, got), reader.order)
		}
		for index, name := range reader.order {
			node, wanted := page.Nodes[index], want[name]
			if reader.login == "bob" && name == "a-p" {
				wanted = place{}
			}
			wantKind, wantID := graphstore.KindIssue, c.issue
			if wanted.parent != "" {
				wantID = ids[wanted.parent]
				wantKind = page.Nodes[slices.Index(reader.order, wanted.parent)].Kind
			}
			if node.Parent == nil || node.Parent.Kind != wantKind || node.Parent.ID != wantID || node.Under != wanted.under {
				t.Errorf("%s reads %s under %+v with under %q, want %s/%s and %q", reader.login, name, node.Parent, node.Under, wantKind, wantID, wanted.under)
			}
		}
	}
}

func TestConversationPutsTheChildrenOfANodeInOneOrder(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVONE", "One order under each node")
	ids := map[string]string{}
	rank := func(kind, name, value string) {
		t.Helper()
		apitest.SeedExec(t, c.database, "give a node its place", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'place', 'value', $3, statement_timestamp(), $4::jsonb, 0, true)`, kind, ids[name], value, cvAgent)
	}
	read := func(when string, names ...string) {
		t.Helper()
		if got := cvIDs(c.readAll("alice")); !slices.Equal(got, cvNamed(ids, names...)) {
			t.Fatalf("%s: nodes = %v, want %v", when, cvNames(ids, got), names)
		}
	}
	ids["post"] = c.comment(cvPerson, "Which format should the export write?", cvAt(1), "")
	c.place(graphstore.KindComment, ids["post"], graphstore.KindIssue, c.issue)
	ids["answer"] = c.comment(cvAgent, "CSV, which the reporting job reads.", cvAt(2), ids["post"])
	ids["requirement"] = c.node(cvNode{kind: "requirement", parentKind: graphstore.KindComment, parentID: ids["post"], at: cvAt(3),
		by: cvProvenAgent, text: "The export writes CSV."})
	ids["question"] = c.ask("Should the CSV have a header row?", cvAt(4), "Yes", "No").ID
	c.place(graphstore.KindAsk, ids["question"], graphstore.KindComment, ids["post"])
	read("an answer, a requirement and a later question", "post", "answer", "requirement", "question")

	ids["first"] = c.comment(cvPerson, "Before the rest: the files are UTF-8.", cvAt(5), ids["post"])
	rank(graphstore.KindComment, "first", "1")
	ids["top"] = c.comment(cvPerson, "A post placed before the first post.", cvAt(6), "")
	c.place(graphstore.KindComment, ids["top"], graphstore.KindIssue, c.issue)
	rank(graphstore.KindComment, "top", "1")
	ids["late"] = c.comment(cvAgent, "A later reply with no place of its own.", cvAt(7), ids["post"])
	read("a comment placed first and a later one with no place", "top", "post", "first", "answer", "requirement", "question", "late")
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

func TestConversationSaysWhoClosedAnAskWithNoAnswer(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVRES", "A question its asker closed")
	closed := c.ask("Which job reads the files?", cvAt(1), "Reporting", "Billing")
	c.place(graphstore.KindAsk, closed.ID, graphstore.KindIssue, c.issue)
	open := c.ask("How long is each file kept?", cvAt(2), "A week", "A month")
	c.place(graphstore.KindAsk, open.ID, graphstore.KindIssue, c.issue)
	answered := c.ask("Which format does the export use?", cvAt(3), "CSV", "JSON")
	c.place(graphstore.KindAsk, answered.ID, graphstore.KindIssue, c.issue)
	apitest.AnswerPartAsk(t, c.handler, answered, "alice", []string{"CSV"}, "CSV, one file a day.")
	if response := apitest.SessionRequest(t, c.handler, http.MethodPost, "/api/v1/asks/"+closed.ID+"/resolve", map[string]any{
		"kind": "resolved", "reason": "The reporting job reads them, as the log shows.", "actor": apitest.SessionActor(),
	}); response.Code != http.StatusOK {
		t.Fatalf("resolve the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	nodes := map[string]displaymodel.IssueTreeNode{}
	for _, node := range c.readAll("alice") {
		nodes[node.ID] = node
	}
	resolution := nodes[closed.ID].Resolution
	if resolution == nil {
		t.Fatalf("the closed ask carries no resolution: %+v", nodes[closed.ID])
	}
	if resolution.Kind != "resolved" || resolution.Reason != "The reporting job reads them, as the log shows." ||
		resolution.By.Kind == "" || resolution.At.IsZero() {
		t.Fatalf("the closed ask's resolution = %+v, want the kind resolved, its reason, its writer and its time", resolution)
	}
	if nodes[closed.ID].Answer != nil {
		t.Errorf("the closed ask carries an answer %+v", nodes[closed.ID].Answer)
	}
	for name, id := range map[string]string{"the open ask": open.ID, "the answered ask": answered.ID} {
		if node := nodes[id]; node.Resolution != nil {
			t.Errorf("%s carries a resolution %+v, want none", name, node.Resolution)
		}
	}
	if nodes[answered.ID].Answer == nil {
		t.Errorf("the answered ask lost its answer")
	}
}

func TestConversationKeepsWhenAnAnswerWasFirstGivenWhileItChanges(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVFST", "An answer that changed")
	ask := c.ask("Which format does the export use?", cvAt(1), "CSV", "JSON")
	c.place(graphstore.KindAsk, ask.ID, graphstore.KindIssue, c.issue)
	nodes := func() map[string]displaymodel.IssueTreeNode {
		t.Helper()
		read := map[string]displaymodel.IssueTreeNode{}
		for _, node := range c.readAll("alice") {
			read[node.ID] = node
		}
		return read
	}
	answerOf := func(step string) displaymodel.IssueTreeAnswer {
		t.Helper()
		node := nodes()[ask.ID]
		if node.Answer == nil {
			t.Fatalf("%s: the ask carries no answer: %+v", step, node)
		}
		return *node.Answer
	}
	change := func(from time.Time, selected string) time.Time {
		t.Helper()
		given := apiform.Timestamp(from)
		return apitest.AnswerAskForChange(t, c.handler, ask.ID, "alice", selected, &given).Answer.At
	}

	first := apitest.AnswerPartAsk(t, c.handler, ask, "alice", []string{"CSV"}, "CSV, one file a day.").Answer.At
	requirement := c.node(cvNode{kind: "requirement", parentKind: graphstore.KindAsk, parentID: ask.ID, at: time.Now().UTC(),
		text: "Export the orders as CSV.", rank: "a0"})
	if answer := answerOf("the first answer"); !answer.At.Equal(first) || !answer.FirstAt.Equal(first) {
		t.Fatalf("the first answer reads at %v and first_at %v, want both %v", answer.At, answer.FirstAt, first)
	}
	changed := change(first, "JSON")
	answer := answerOf("the changed answer")
	if !answer.At.Equal(changed) || !answer.FirstAt.Equal(first) || !changed.After(first) {
		t.Fatalf("the changed answer reads at %v and first_at %v, want at %v, the change, and first_at %v, the first answer",
			answer.At, answer.FirstAt, changed, first)
	}
	if made := nodes()[requirement].MadeAt; made == nil || !made.After(answer.FirstAt) || made.After(answer.At) {
		t.Fatalf("the requirement written under the first answer was made at %v, want after first_at %v and before at %v",
			made, answer.FirstAt, answer.At)
	}

	reopen := asks.Reopened()
	reopen.Who, reopen.At = model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	apitest.SettleAskAsRecorded(t, c.database, ask.ID, reopen)
	if reopened := nodes()[ask.ID]; reopened.Answer != nil {
		t.Fatalf("the ask opened again carries an answer %+v", reopened.Answer)
	}
	anew := apitest.AnswerPartAsk(t, c.handler, ask, "alice", []string{"CSV"}, "CSV after all.").Answer.At
	if answer := answerOf("the answer after the ask opened again"); !answer.At.Equal(anew) || !answer.FirstAt.Equal(anew) {
		t.Fatalf("the answer given after the ask opened again reads at %v and first_at %v, want both %v, not the first answer %v",
			answer.At, answer.FirstAt, anew, first)
	}
	last := change(anew, "JSON")
	if answer := answerOf("the new answer changed"); !answer.At.Equal(last) || !answer.FirstAt.Equal(anew) {
		t.Fatalf("the new answer, changed, reads at %v and first_at %v, want at %v and first_at %v", answer.At, answer.FirstAt, last, anew)
	}
}

func TestConversationNamesWhatInformedARequirementWhereItsReaderSeesIt(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVINF", "What informed a requirement")
	source := c.ask("Which format does the export use?", cvAt(1), "CSV", "JSON")
	c.place(graphstore.KindAsk, source.ID, graphstore.KindIssue, c.issue)
	apitest.AnswerPartAsk(t, c.handler, source, "alice", []string{"CSV"}, "CSV, one file a day.")
	ids := map[string]string{
		graphstore.KindAsk:        c.ask("Which job reads the files?", cvAt(2), "Reporting", "Billing").ID,
		graphstore.KindComment:    c.comment(cvPerson, "The reporting job reads the files at seven.", cvAt(3), ""),
		graphstore.KindMessage:    c.message(cvPerson, "Keep each file for a week.", cvAt(4), ""),
		graphstore.KindConstraint: c.constraint("Dates follow ISO 8601.", cvAt(5)),
		"private":                 c.privateComment("A note only its author sees.", cvAt(6), ""),
		"deleted":                 c.comment(cvPerson, "A note its author took back.", cvAt(7), ""),
		"dropped":                 c.comment(cvPerson, "A note the agent named and then dropped.", cvAt(8), ""),
	}
	informed := c.node(cvNode{kind: "requirement", parentKind: graphstore.KindAsk, parentID: source.ID, at: cvAt(9),
		text: "Export the orders as CSV.", rank: "a0"})
	bare := c.node(cvNode{kind: "requirement", parentKind: graphstore.KindAsk, parentID: source.ID, at: cvAt(10),
		text: "Keep each file a week.", rank: "a1"})
	check := c.node(cvNode{kind: "check", parentKind: "requirement", parentID: informed, at: cvAt(11),
		text: "Count the rows of one file.", rank: "a0", serves: []string{informed}})
	kindOf := func(name string) string {
		switch name {
		case "private", "deleted", "dropped":
			return graphstore.KindComment
		}
		return name
	}
	inform := func(name string, asserted bool, minute int) {
		c.write(nil, []graphstore.Tuple{{FromKind: "requirement", FromID: informed, Kind: graphstore.LinkInformedBy, ToKind: kindOf(name),
			ToID: ids[name], At: cvAt(minute), Who: cvAgentActor, SourceEvent: graphstore.NoEvent, Asserted: asserted}})
	}
	for minute, name := range []string{graphstore.KindMessage, "dropped", graphstore.KindAsk, graphstore.KindConstraint, "private", "deleted", graphstore.KindComment} {
		inform(name, true, 12+minute)
	}
	inform("dropped", false, 20)
	c.write(nil, []graphstore.Tuple{{FromKind: "requirement", FromID: informed, Kind: graphstore.LinkInformedBy, ToKind: graphstore.KindComment,
		ToID: ids[graphstore.KindMessage], At: cvAt(21), Who: cvAgentActor, SourceEvent: graphstore.NoEvent, Asserted: true}})
	c.deletePost("comments", ids["deleted"], cvPerson)
	addresses := func(names ...string) []string {
		out := make([]string, len(names))
		for i, name := range names {
			if kindOf(name) == graphstore.KindConstraint {
				out[i] = "dispatch://constraint/" + ids[name]
			} else {
				out[i] = "dispatch://" + c.issue + "/" + graphstore.PostKind(kindOf(name)) + "/" + ids[name]
			}
		}
		return out
	}
	for _, row := range []struct {
		login string
		want  []string
	}{
		{"alice", addresses(graphstore.KindMessage, graphstore.KindAsk, graphstore.KindConstraint, "private", graphstore.KindComment)},
		{"bob", addresses(graphstore.KindMessage, graphstore.KindAsk, graphstore.KindConstraint, graphstore.KindComment)},
	} {
		nodes := map[string]displaymodel.IssueTreeNode{}
		for _, node := range c.readAll(row.login) {
			nodes[node.ID] = node
		}
		if node, ok := nodes[informed]; !ok || !slices.Equal(node.InformedBy, row.want) {
			t.Errorf("%s reads the requirement (present %t) as informed by %v, want %v", row.login, ok, node.InformedBy, row.want)
		}
		for name, id := range map[string]string{"the requirement that names none": bare, "the check": check, "the source ask": source.ID} {
			if node, ok := nodes[id]; !ok || node.InformedBy != nil {
				t.Errorf("%s reads %s (present %t) as informed by %v, want no informed_by", row.login, name, ok, node.InformedBy)
			}
		}
	}
}

func (c cvSeed) attempt(comment, target string, attempt int, state, reason string) {
	c.t.Helper()
	apitest.SeedExec(c.t, c.database, "a delivery attempt of a comment", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error)
		values ($1::uuid, $2, $3, 'steer', substr($2, length('session:') + 1), $4, nullif($5, ''))`, comment, target, attempt, state, reason)
	if state != model.DeliveryStateFailed {
		return
	}
	apitest.SeedExec(c.t, c.database, "the times of the failed attempt", `insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state,
			created_at, first_tried_at, settled_at)
		values ($1, $2::uuid, $3, $4, $3, 'mention', 'steer', gen_random_uuid()::text, 'failed',
			now() - interval '3 minutes', now() - interval '2 minutes', now() - interval '110 seconds')`,
		model.IntentPostComment, comment, target, attempt)
}

func (c cvSeed) rawNodes(login string) map[string]map[string]any {
	c.t.Helper()
	response := c.request("", asReader(login, false))
	if response.Code != http.StatusOK {
		c.t.Fatalf("GET %s as %s: status=%d body=%s", c.target(""), login, response.Code, response.Body.String())
	}
	page := apitest.DecodeBody[struct {
		Nodes  []map[string]any `json:"nodes"`
		Cursor *string          `json:"cursor"`
	}](c.t, response)
	if page.Cursor != nil {
		c.t.Fatalf("the conversation of %s needs a second page", c.issue)
	}
	nodes := make(map[string]map[string]any, len(page.Nodes))
	for _, node := range page.Nodes {
		nodes[node["id"].(string)] = node
	}
	return nodes
}

func (c cvSeed) commentDeliveries(login, comment string) []any {
	c.t.Helper()
	target := "/api/v2/comments/" + comment
	response := apitest.DispatchRequest(c.t, c.handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		c.t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Deliveries []any `json:"deliveries"`
	}](c.t, response)
	return read.Deliveries
}

func TestConversationCarriesTheNewestFailedAttemptOfEachMentionOfAComment(t *testing.T) {
	t.Parallel()
	c := newCVSeed(t, "CVFAIL", "Failed mentions")
	const marlin, kestrel = "session:marlin-session", "session:kestrel-session"
	const refused = "refused by the test's gate"
	ids := map[string]string{}
	root := func(name, body string, minute int) {
		ids[name] = c.comment(cvPerson, body, cvAt(minute), "")
		c.place(graphstore.KindComment, ids[name], graphstore.KindIssue, c.issue)
	}
	root("failed", "Is the rollout green? [@Marlin](dispatch://agent/marlin-session)", 1)
	c.attempt(ids["failed"], marlin, 1, model.DeliveryStateFailed, refused)
	root("retried", "Is the canary green? [@Marlin](dispatch://agent/marlin-session)", 2)
	c.attempt(ids["retried"], marlin, 1, model.DeliveryStateFailed, refused)
	c.attempt(ids["retried"], marlin, 2, model.DeliveryStateSent, "")
	root("pending", "Is the backfill done? [@Marlin](dispatch://agent/marlin-session)", 3)
	c.attempt(ids["pending"], marlin, 1, model.DeliveryStatePending, "")
	root("twice", "Is the export done? [@Marlin](dispatch://agent/marlin-session)", 4)
	c.attempt(ids["twice"], marlin, 1, model.DeliveryStateFailed, refused)
	c.attempt(ids["twice"], marlin, 2, model.DeliveryStateFailed, "refused again by the test's gate")
	root("two", "Are both green? [@Marlin](dispatch://agent/marlin-session) [@Kestrel](dispatch://agent/kestrel-session)", 5)
	c.attempt(ids["two"], marlin, 1, model.DeliveryStateSent, "")
	c.attempt(ids["two"], kestrel, 1, model.DeliveryStateFailed, refused)
	root("plain", "The rollout waits for the canary.", 6)
	ids["reply"] = c.comment(cvPerson, "Ask again. [@Marlin](dispatch://agent/marlin-session)", cvAt(7), ids["plain"])
	c.attempt(ids["reply"], marlin, 1, model.DeliveryStateFailed, refused)
	root("deleted", "A post its author took back. [@Marlin](dispatch://agent/marlin-session)", 8)
	c.attempt(ids["deleted"], marlin, 1, model.DeliveryStateFailed, refused)
	ids["under-deleted"] = c.comment(cvPerson, "A reply that keeps the deleted post listed.", cvAt(9), ids["deleted"])
	c.deletePost("comments", ids["deleted"], cvPerson)
	const marlinActor = `{"kind":"session","id":"marlin-session"}`
	root("answered", "Is the index built? [@Marlin](dispatch://agent/marlin-session)", 10)
	c.attempt(ids["answered"], marlin, 1, model.DeliveryStateFailed, refused)
	ids["its-answer"] = c.comment(marlinActor, "It is built.", cvAt(11), ids["answered"])
	root("answered-below", "The copy starts at noon.", 12)
	ids["asked-below"] = c.comment(cvPerson, "Is the copy done? [@Marlin](dispatch://agent/marlin-session)", cvAt(13), ids["answered-below"])
	c.attempt(ids["asked-below"], marlin, 1, model.DeliveryStateFailed, refused)
	ids["answer-below"] = c.comment(marlinActor, "It is done.", cvAt(14), ids["answered-below"])
	apitest.SeedExec(t, c.database, "the comment that the agent answers", `update comments set answers = $2::uuid where id = $1::uuid`, ids["answer-below"], ids["asked-below"])
	root("another's", "Is the cache warm? [@Marlin](dispatch://agent/marlin-session)", 15)
	c.attempt(ids["another's"], marlin, 1, model.DeliveryStateFailed, refused)
	ids["another's-answer"] = c.comment(`{"kind":"session","id":"kestrel-session"}`, "I do not know.", cvAt(16), ids["another's"])

	wanted := map[string][]string{"failed": {marlin + "#1"}, "twice": {marlin + "#2"}, "two": {kestrel + "#1"}, "reply": {marlin + "#1"},
		"another's": {marlin + "#1"}}
	for _, login := range []string{"alice", "bob"} {
		nodes := c.rawNodes(login)
		for name, id := range ids {
			node, listed := nodes[id]
			if !listed {
				t.Fatalf("%s reads no node of %s", login, name)
			}
			got, carried := node["failed_deliveries"].([]any)
			want, ok := wanted[name]
			if !ok {
				if _, present := node["failed_deliveries"]; present {
					t.Errorf("%s reads %s with failed_deliveries %v, want none", login, name, node["failed_deliveries"])
				}
				continue
			}
			if !carried {
				t.Errorf("%s reads %s with no failed_deliveries, want %v", login, name, want)
				continue
			}
			attempts := make([]string, len(got))
			for index, each := range got {
				delivery := each.(map[string]any)
				attempts[index] = fmt.Sprintf("%s#%v", delivery["target"], delivery["attempt"])
			}
			if !slices.Equal(attempts, want) {
				t.Errorf("%s reads %s with failed attempts %v, want %v", login, name, attempts, want)
			}
			read := map[string]any{}
			for _, each := range c.commentDeliveries(login, id) {
				delivery := each.(map[string]any)
				read[fmt.Sprintf("%s#%v", delivery["target"], delivery["attempt"])] = delivery
			}
			for index, attempt := range attempts {
				if !reflect.DeepEqual(got[index], read[attempt]) {
					t.Errorf("%s reads %s's attempt %s in the tree as %v, and in the comment's read as %v", login, name, attempt, got[index], read[attempt])
				}
				if delivery := got[index].(map[string]any); delivery["first_tried_at"] == nil || delivery["stopped_at"] == nil {
					t.Errorf("%s reads %s's attempt %s without its times: %v", login, name, attempt, delivery)
				}
			}
		}
	}
	delete(ids, "deleted")
	comments := slices.Sorted(maps.Values(ids))
	storetest.RequireSameReadByIndex(t, c.database, store.Viewer{Person: "alice", Open: true}, func(ctx context.Context, pool *store.Pool) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select comment_id || ' ' || target || ' ' || attempt from (`+api.NewestFailedMentionsSQLForTest+`) failed
			order by 1`, comments)
		if err != nil {
			t.Fatalf("read the newest failed mentions: %v", err)
		}
		failed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("collect the newest failed mentions: %v", err)
		}
		if len(failed) != len(wanted) {
			t.Errorf("%d mentions failed, want %d: %v", len(failed), len(wanted), failed)
		}
		return failed
	})
}
