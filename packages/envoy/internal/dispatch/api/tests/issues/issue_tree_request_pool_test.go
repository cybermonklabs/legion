//go:build testhooks

package issues_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	treeConcealed = "concealed"
	treeOutsider  = "erin@example.com"
	treeListed    = "carol@example.com"
	treeUnlisted  = "dave@example.com"
	treeAgent     = "the-tree-agent"
)

type treeCaller struct {
	name            string
	ask             func(path string) *http.Request
	public, private bool
}

type treeWorld struct {
	cvSeed
	hidden, below, beside string
	post, note            string
	branches              []string
}

func (w treeWorld) under(issue, parent string) {
	w.t.Helper()
	apitest.SeedExec(w.t, w.database, "place "+issue+" under "+parent, `update issues set parent_key = $2 where key = $1`, issue, parent)
}

func (w treeWorld) waits(issue, blocker string) {
	w.t.Helper()
	apitest.SeedExec(w.t, w.database, issue+" waits for "+blocker, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, issue, blocker)
}

func (w treeWorld) planNeeds(issue, task string, targets ...string) {
	w.t.Helper()
	needs := make([]map[string]string, len(targets))
	for index, target := range targets {
		needs[index] = map[string]string{"issue": target, "reference": "dispatch://" + target}
	}
	attributes, err := json.Marshal(map[string]any{"generation": 1, "tasks": []any{map[string]any{"id": task, "block_id": task, "qualified_needs": needs}}})
	if err != nil {
		w.t.Fatal(err)
	}
	plan := uuid.NewString()
	apitest.SeedExec(w.t, w.database, "the plan of "+issue, `insert into workflow_nodes (kind, id, supertag, state, visibility, attributes, made_at, made_by, source_event)
		values ('plan', $1, 'plan', 'live', 'project', $2::jsonb, $3, $4::jsonb, 0)`, plan, string(attributes), cvAt(1), cvAgent)
	apitest.SeedExec(w.t, w.database, "the plan belongs to "+issue, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('plan', $1, 'part_of', 'issue', $2, $3, $4::jsonb, 0, true)`, plan, issue, cvAt(1), cvAgent)
}

func (w treeWorld) failedMention(post, target, session string) {
	w.t.Helper()
	apitest.SeedExec(w.t, w.database, "mention "+target, `insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, $2, 'btw')`, post, target)
	apitest.SeedExec(w.t, w.database, "a failed delivery to "+target, `insert into comment_deliveries (comment_id, target, attempt, delivery, state, session_id, error)
		values ($1::uuid, $2, 1, 'btw', 'failed', $3, 'The agent did not answer.')`, post, target, session)
}

func newTreeWorld(t *testing.T, rig *testserver.PrivateProjectRig) treeWorld {
	t.Helper()
	const public, private = apitest.BrokerTestProject, apitest.PrivateTestProject
	root := rig.Issue(t, public, "Nightly export of orders", nil)
	w := treeWorld{cvSeed: cvSeed{t: t, handler: rig.Handler, database: rig.Database, project: public, issue: root}}
	w.hidden = rig.Issue(t, private, "A "+treeConcealed+" child", nil)
	w.below = rig.Issue(t, public, "A child below it", nil)
	w.beside = rig.Issue(t, public, "A child beside it", nil)
	w.under(w.hidden, root)
	w.under(w.below, w.hidden)
	w.under(w.beside, root)
	w.waits(w.beside, w.hidden)
	w.waits(w.beside, w.below)
	for issue, words := range map[string]string{root: "Write the export.", w.hidden: "Do the " + treeConcealed + " work.", w.below: "Read the export.", w.beside: "Check the export."} {
		testserver.CreateIssueDocument(t, rig.Handler, issue, "plan.md", ":::plan_task{#work}\n"+words+"\n:::\n")
	}
	w.planNeeds(root, "work", w.hidden, w.beside)
	w.planNeeds(w.beside, "work", w.hidden, w.below)
	notes := testserver.CreateIssueDocument(t, rig.Handler, root, "notes.md", ":::decision{#format}\nThe export writes CSV.\n:::\n\nIt follows dispatch://"+w.hidden+".\n")

	within := cvSeed{t: t, handler: rig.Handler, database: rig.Database, project: private, issue: w.hidden}
	w.post = w.comment(cvPerson, cvLongText, cvAt(1), "")
	w.comment(cvAgent, "I can write one file per day.", cvAt(2), w.post)
	requirement := w.node(cvNode{kind: "requirement", parentKind: "comment", parentID: w.post, at: cvAt(3), text: "Each file is named by its date."})
	w.node(cvNode{kind: "check", parentKind: "requirement", parentID: requirement, at: cvAt(4), text: "Two runs write two files.", serves: []string{requirement}})
	post := within.comment(cvPerson, "A "+treeConcealed+" post.", cvAt(5), "")
	within.node(cvNode{kind: "requirement", parentKind: "comment", parentID: post, at: cvAt(6), text: "A " + treeConcealed + " requirement."})
	question := w.ask("Which format?", cvAt(8), "CSV", "JSON")
	w.place(graphstore.KindAsk, question.ID, graphstore.KindIssue, root)
	w.askReply(cvPerson, "CSV, please.", cvAt(9), question.ID)
	w.note = w.privateComment("A note that only its author reads.", cvAt(10), "")
	w.place(graphstore.KindComment, w.note, graphstore.KindIssue, root)
	w.comment(cvAgent, "A reply to the note.", cvAt(11), w.note)
	w.constraint("ISO 8601", cvAt(12))
	apitest.SeedExec(t, w.database, "60 more posts", `insert into comments (issue_key, author, body, created_at)
		select $1, $2::jsonb, 'Post ' || n, $3::timestamptz + n * interval '1 second' from generate_series(1, 60) n`, root, cvAgent, cvAt(20))

	w.failedMention(w.post, "session:an-agent-that-nobody-placed", "an-agent-that-nobody-placed")
	w.failedMention(w.post, "role:legion-priv-"+strings.ToLower(w.hidden)+"-implementer", treeAgent)
	w.branches = []string{root, w.hidden, w.below, w.beside, w.post, question.ID, requirement, w.note, post, notes.RefKey, notes.RefKey + "#format", uuid.NewString()}
	return w
}

func (w treeWorld) paths() []string {
	base := "/api/v2/issues/" + w.issue + "/tree"
	paths := []string{base, base + "?view=plan", base + "?view=conversation"}
	for _, issue := range []string{w.issue, w.hidden, w.below, w.beside} {
		paths = append(paths, base+"?kind=issue&branch="+issue)
	}
	for _, branch := range w.branches {
		paths = append(paths, base+"?branch="+url.QueryEscape(branch))
	}
	return append(paths, "/api/v2/issues/"+w.hidden+"/tree", "/api/v2/issues/"+w.hidden+"/tree?view=conversation")
}

// treeReads is the route beside a request pool and on the tables' owner's pool, over the rows of one treeWorld.
type treeReads struct {
	treeWorld
	rig     *testserver.PrivateProjectRig
	asOwner *http.ServeMux
	roles   *atomic.Pointer[storetest.RequestRoles]
	// full holds a member who reads the private project first, and one who does not second. limited are limited members from
	// the second state of row security on.
	full, limited []treeCaller
}

func newTreeReads(t *testing.T) treeReads {
	t.Helper()
	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	asOwner := http.NewServeMux()
	served := apptest.RegisterModules(asOwner, t.Context(), rig.Deps)
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, served) })
	w := newTreeWorld(t, rig)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, treeOutsider, "full", "")

	person := func(name, login string, public, private bool) treeCaller {
		return treeCaller{name, func(path string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
		}, public, private}
	}
	agent := func(name, token, session, person, scope string, private bool) treeCaller {
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Session, answer.Person, answer.Scope = session, person, scope
		rig.Broker.Says(token, answer)
		return treeCaller{name, func(path string) *http.Request { return rig.Caller.Presenting(t, http.MethodGet, path, token, nil) }, true, private}
	}
	return treeReads{treeWorld: w, rig: rig, asOwner: asOwner, roles: roles,
		full: []treeCaller{
			person("a member on the private project's list", apitest.BrokerTestPerson, true, true),
			person("a full member who isn't on it", treeOutsider, true, false),
			agent("an agent of that member, which a failed mention reached", "tree-agent-token", treeAgent, treeOutsider, "dispatch.write", false),
			agent("an agent that only reads", "tree-reader-token", "the-tree-reader", treeOutsider, "dispatch.read", false),
		},
		limited: []treeCaller{
			person("a limited member of the public project", treeUnlisted, true, false),
			person("a limited member of the private project", treeListed, false, true),
		},
	}
}

// same reads path, and each page after it, on both pools.
func (w treeReads) same(state string, caller treeCaller, path string) {
	t := w.t
	t.Helper()
	public := strings.HasPrefix(path, "/api/v2/issues/"+w.issue+"/")
	for at := path; at != ""; {
		want, got := httptest.NewRecorder(), w.rig.Serve(caller.ask(at))
		w.asOwner.ServeHTTP(want, caller.ask(at))
		if got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("while %s, %s reads %s: %d %s\nthe tables' owner's pool answers %d %s", state, caller.name, at, got.Code, got.Body, want.Code, want.Body)
		}
		if sees := public && caller.public || !public && caller.private; !sees {
			apitest.RequireRefused(t, got, http.StatusNotFound, apicode.IssueNotFound.Name())
		}
		if !caller.private && namesThePrivateProject(got) {
			t.Errorf("while %s, %s finds the private project at %s: %s", state, caller.name, at, got.Body)
		}
		var next struct {
			Cursor *string `json:"cursor"`
		}
		if got.Code == http.StatusOK {
			if err := json.Unmarshal(got.Body.Bytes(), &next); err != nil {
				t.Fatalf("decode %s: %v", at, err)
			}
		}
		at = ""
		if next.Cursor != nil {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			at = path + separator + "cursor=" + url.QueryEscape(*next.Cursor)
		}
	}
}

func namesThePrivateProject(answer *httptest.ResponseRecorder) bool {
	return strings.Contains(answer.Body.String(), treeConcealed) || strings.Contains(answer.Body.String(), apitest.PrivateTestProject+"-")
}

func (w treeReads) holds(when string, caller treeCaller, view, id string, want bool) {
	w.t.Helper()
	answer := w.rig.Serve(caller.ask("/api/v2/issues/" + w.issue + "/tree?" + view))
	apitest.RequireTaken(w.t, caller.name+" reads "+view, answer, http.StatusOK)
	if nodes := cvIDs(apitest.DecodeBody[displaymodel.IssueTreeRead](w.t, answer).Nodes); slices.Contains(nodes, id) != want {
		w.t.Errorf("%s, %s reads %s with %s among the nodes %v: %t, want %t", when, caller.name, view, id, nodes, !want, want)
	}
}

// treeAnswersTheSameWhile reads each view of one issue's tree, and each branch and page of it, in one state of row security.
// Each caller gets the answer of the same route on the tables' owner's pool, where the server's own checks alone hold it,
// and nobody who may not read the private project finds a word of it. The issue has a child in that project and, below that
// child, one that everybody reads: the plan lists it under the issue in every state, because the walk through the hidden
// child runs as the tables' owner.
func treeAnswersTheSameWhile(t *testing.T, name string) {
	t.Helper()
	w := newTreeReads(t)
	limit := func() {
		testserver.SeedMember(t, w.rig.Database, w.rig.Deps, treeListed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, w.rig.Database, w.rig.Deps, treeUnlisted, "restricted", apitest.BrokerTestProject)
	}
	reached := false
	testserver.InEachRowSecurityState(t, w.rig.Database, w.roles, limit, func(state testserver.RowSecurityState) {
		if state.Name != name {
			return
		}
		reached = true
		callers := w.full
		if state.Policies {
			callers = slices.Concat(w.full, w.limited)
		}
		state.RequireRole(t, "the tree", func() {
			for _, caller := range callers {
				for _, path := range w.paths() {
					w.same(state.Name, caller, path)
				}
			}
			for _, caller := range callers[:3] {
				w.holds("while "+state.Name, caller, "view=plan", w.below, true)
				w.holds("while "+state.Name, caller, "view=plan", w.hidden, caller.private)
				w.holds("while "+state.Name, caller, "view=conversation", w.post, true)
				w.holds("while "+state.Name, caller, "view=conversation", w.note, caller.private)
			}
		})
	})
	if !reached {
		t.Fatalf("no state of row security has the name %q", name)
	}
}

func TestTheTreeAnswersTheSameWithRowSecurityOff(t *testing.T) {
	t.Parallel()
	treeAnswersTheSameWhile(t, "row security is off and nobody is limited")
}

func TestTheTreeAnswersTheSameWithRowSecurityOffAndALimitedMember(t *testing.T) {
	t.Parallel()
	treeAnswersTheSameWhile(t, "row security is off and a member is limited")
}

func TestTheTreeAnswersTheSameWithRowSecurityOn(t *testing.T) {
	t.Parallel()
	treeAnswersTheSameWhile(t, "row security is on")
}

// TestTheTreeIsReadInTheRoleOfRequests hides rows of the public project from that role: the views lose them, and what the
// route declares to read as the tables' owner keeps them.
func TestTheTreeIsReadInTheRoleOfRequests(t *testing.T) {
	t.Parallel()
	w := newTreeReads(t)
	storetest.TurnRowSecurityOn(t, w.rig.Database)
	storetest.HideFromRequests(t, w.rig.Database, "comments", `id = '`+w.post+`'`)
	storetest.HideFromRequests(t, w.rig.Database, "issues", `key in ('`+w.beside+`', '`+w.hidden+`')`)
	hidden := "with a post and a child hidden from the role of requests"
	w.holds(hidden, w.full[0], "view=conversation", w.post, false)
	w.holds(hidden, w.full[0], "kind=issue", w.beside, false)
	w.holds(hidden, w.full[0], "view=plan", w.beside, true)
	w.holds(hidden, w.full[1], "view=plan", w.below, true)

	watched, statements := storetest.WithOwnRequestStatements(t.Context())
	answer := w.rig.Serve(w.full[0].ask("/api/v2/issues/" + w.issue + "/tree?view=conversation").WithContext(watched))
	apitest.RequireTaken(t, "read the conversation", answer, http.StatusOK)
	if read := apitest.DecodeBody[displaymodel.IssueTreeRead](t, answer); read.MayWrite == nil || !*read.MayWrite {
		t.Errorf("a member of both projects may not write the conversation: %s", answer.Body)
	}
	if slices.Contains(statements.Texts(), sightkit.IssueStatusReadForTest) {
		t.Errorf("the judgement behind may_write reads the issue's status as %s, want the tables' owner", store.RequestRole)
	}
}

// TestTheTreeHoldsItsRowsToTheGrantsOfItsOwnSnapshot takes a project from the reader between the gate's read of what they see
// and the snapshot of the tree. A child in that project is gone from the plan and from the child issues, and an issue of that
// project answers as one that does not exist.
func TestTheTreeHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, login := range []string{"the server's login", "a request"} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
			apitest.SeedSnapshotReader(t, rig.Database)
			w := newTreeWorld(t, rig)
			handler := rig.Handler
			if login == "a request" {
				handler = testserver.RoutesOnRequests(t, rig.Database, rig.Served, "GET /api/v2/issues/{key}/tree")
			}
			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			for _, path := range []string{
				w.issue + "/tree?view=plan", w.issue + "/tree?kind=issue",
				w.hidden + "/tree", w.hidden + "/tree?view=plan", w.hidden + "/tree?kind=issue", w.hidden + "/tree?view=conversation",
			} {
				apitest.SeedExec(t, rig.Database, "the project is public", `update projects set visibility = 'public' where key = $1`, apitest.PrivateTestProject)
				read := func() *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+path, nil, apitest.SnapshotReader)
				}
				held := read()
				apitest.RequireTaken(t, "read "+path, held, http.StatusOK)
				if !namesThePrivateProject(held) {
					t.Fatalf("%s names nothing of %s before it is taken: %s", path, apitest.PrivateTestProject, held.Body)
				}
				hook.Ran.Store(false)
				hook.Armed.Store(true)
				lost := read()
				if !hook.Ran.Load() {
					t.Fatalf("%s asked nothing of what its caller sees, so nothing was taken from it", path)
				}
				if strings.HasPrefix(path, w.hidden+"/") {
					apitest.RequireRefused(t, lost, http.StatusNotFound, apicode.IssueNotFound.Name())
					continue
				}
				apitest.RequireTaken(t, "read "+path+" without the project", lost, http.StatusOK)
				if namesThePrivateProject(lost) {
					t.Errorf("%s names %s, which its reader lost before the snapshot: %s", path, apitest.PrivateTestProject, lost.Body)
				}
			}
		})
	}
}

// TestANodeIsChangedWithTheRevisionThatTheTreeGives hides from the role of requests the newest row of a requirement and of a
// supersession, and the rows that count the edits of a post's and an ask's words. The tree still gives the revisions that a write
// compares: a reader who may not read the private project, a limited one from the second state on, changes the requirement with
// the revision that they read, and the author of the post changes its words so.
func TestANodeIsChangedWithTheRevisionThatTheTreeGives(t *testing.T) {
	t.Parallel()
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	asOwner := http.NewServeMux()
	served := apptest.RegisterModules(asOwner, t.Context(), rig.Deps)
	t.Cleanup(func() { testserver.WaitBackgroundOf(t, served) })
	issue := rig.Issue(t, apitest.BrokerTestProject, "Nightly export of orders", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A "+treeConcealed+" issue", nil)
	comment := func(issue string) string {
		return testserver.CreatedID(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Each file is named by its date."}, apitest.BrokerTestPerson))
	}
	post, source := comment(issue), comment(hidden)
	operations := func(login string, op map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []map[string]any{op}}, login)
	}
	made := operations(apitest.BrokerTestPerson, map[string]any{"op": "create", "kind": "requirement", "text": "Name each file.", "under": "dispatch://" + issue + "/comment/" + post})
	apitest.RequireTaken(t, "write the requirement", made, http.StatusOK)
	address := apitest.DecodeBody[struct {
		Nodes []struct {
			Address string `json:"address"`
		} `json:"nodes"`
	}](t, made).Nodes[0].Address
	requirement := strings.TrimPrefix(address, "dispatch://requirement/")
	question := rig.OpenAsk(t, issue)
	cvPlace(t, rig.Database, graphstore.KindAsk, question, graphstore.KindIssue, issue)
	mark := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a supersession of the post", `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, 'project', 'settled', '{}'::jsonb, statement_timestamp(), $3::jsonb, 0, $4)`, graphstore.KindSupersession, mark, cvAgent, apitest.BrokerTestProject)
	row := func(kind, id, name, toKind, toID string) {
		apitest.SeedExec(t, rig.Database, name+" of "+id, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, statement_timestamp(), $6::jsonb, 0, true)`, kind, id, name, toKind, toID, cvAgent)
	}
	row(graphstore.KindSupersession, mark, graphstore.TupleOfIssue, graphstore.KindIssue, issue)
	row(graphstore.KindSupersession, mark, graphstore.TuplePartOf, graphstore.KindComment, post)
	rig.MakePrivate(t)
	for table, rows := range map[string]string{"graph_tuples": `kind = '` + graphstore.TupleInformedBy + `'`, "comment_block_state": `true`, "ask_block_state": `true`} {
		storetest.HideFromRequests(t, rig.Database, table, rows)
	}

	type revisions struct{ node, words, mark string }
	read := func(on http.Handler, login string) map[string]revisions {
		t.Helper()
		answer := apitest.DispatchRequest(t, on, http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil, login)
		apitest.RequireTaken(t, "read the conversation", answer, http.StatusOK)
		got := map[string]revisions{}
		for _, node := range apitest.DecodeBody[displaymodel.IssueTreeRead](t, answer).Nodes {
			held := revisions{node: node.Revision, words: node.WordsRevision}
			if node.Supersession != nil {
				held.mark = node.Supersession.Revision
			}
			got[node.ID] = held
		}
		return got
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, treeUnlisted, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		row(graphstore.KindRequirement, requirement, graphstore.TupleInformedBy, graphstore.KindComment, source)
		row(graphstore.KindSupersession, mark, graphstore.TupleInformedBy, graphstore.KindComment, source)
		for _, login := range []string{treeUnlisted, apitest.BrokerTestPerson} {
			got, want := read(rig.Handler, login), read(asOwner, login)
			if !maps.Equal(got, want) {
				t.Errorf("while %s, %s reads the revisions %v, and the tables' owner's pool gives %v", state.Name, login, got, want)
			}
			if got[requirement].node == "" || got[post].words == "" || got[post].mark == "" || got[question].words == "" {
				t.Fatalf("while %s, %s reads the revisions %v, want one of the requirement, the post, its supersession and the question", state.Name, login, got)
			}
		}
		apitest.RequireTaken(t, "while "+state.Name+", change the requirement", operations(treeUnlisted, map[string]any{
			"op": "text", "node": address, "text": "Name each file while " + state.Name + ".", "revision": read(rig.Handler, treeUnlisted)[requirement].node}), http.StatusOK)
		apitest.RequireTaken(t, "while "+state.Name+", change the post's words", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/comments/"+post, map[string]any{
			"body": "Each file is named by its date, while " + state.Name + ".", "words_revision": read(rig.Handler, apitest.BrokerTestPerson)[post].words}, apitest.BrokerTestPerson), http.StatusOK)
	})
}
