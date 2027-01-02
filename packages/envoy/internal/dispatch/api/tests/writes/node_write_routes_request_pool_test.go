//go:build testhooks

package writes_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const nodeWriteSpec = "# Spec\n\n" +
	":::requirement{#r1}\nEvery write keeps its order.\n:::\n\n" +
	":::check{#k1 when=\"after_merge\"}\nTwo writes read back in order.\n:::\n\n" +
	":::decision{#d1}\nUse one transport.\n:::\n"

type nodeWrite struct {
	method, pattern, path string
	body                  map[string]any
}

type nodeWorld struct {
	issue, login string
	named        []string
	ids          map[string]string
	decisionSum  string
}

func newNodeWorld(t *testing.T, rig *testserver.PrivateDocumentRig, project, login string) *nodeWorld {
	t.Helper()
	world := &nodeWorld{login: login, ids: map[string]string{}}
	world.issue = rig.Issue(t, project, "An issue whose nodes are written", map[string]any{"spec": nodeWriteSpec})
	testserver.AwaitSettledDocuments(t, rig.Database)
	sent := func(name, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, method, "/api/v2/issues/"+world.issue+path, body, login)
		if answer.Code >= http.StatusBadRequest {
			t.Fatalf("%s prepares %s of %s: %d %s", login, name, world.issue, answer.Code, answer.Body)
		}
		return answer
	}
	type made struct {
		ID      string `json:"id"`
		Address string `json:"address"`
	}
	named := func(name, id string) {
		world.ids[name] = id
		world.named = append(world.named, id, "<"+name+">")
	}
	comment := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+world.issue+"/comments",
		map[string]any{"body": "Keep each write in order."}, login)
	apitest.RequireTaken(t, login+" comments on "+world.issue, comment, http.StatusCreated)
	named("comment", apitest.DecodeBody[made](t, comment).ID)
	for _, lens := range []string{"lens", "second lens", "third lens", "proposed lens", "second proposed lens", "overtaken lens", "gone lens"} {
		written := sent("the "+lens, http.MethodPost, "/lenses", map[string]any{
			"on": "dispatch://" + world.issue + "/spec", "kind": "pre-mortem", "findings": []string{"The queue has no bound."},
		})
		named(lens, apitest.DecodeBody[made](t, written).ID)
	}
	for _, lens := range []string{"proposed lens", "second proposed lens"} {
		sent("the "+lens, http.MethodPut, apitest.NodePath("lens/"+world.ids[lens], "state"), map[string]any{"state": "proposed"})
	}
	constraint := sent("the constraint", http.MethodPost, "/constraints", map[string]any{"standard": "WCAG 2.2 AA", "reference": "https://www.w3.org/TR/WCAG22/"})
	named("constraint", apitest.DecodeBody[made](t, constraint).ID)
	under := "dispatch://" + world.issue + "/comment/" + world.ids["comment"]
	proposal := map[string]any{"ops": []map[string]any{
		{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": under},
		{"op": "create", "kind": "requirement", "text": "Reads see every write.", "under": under},
	}}
	var proposed *httptest.ResponseRecorder
	if project == apitest.BrokerTestProject {
		proposal["actor"] = map[string]any{"kind": "session", "id": "session-that-proposes"}
		proposed = apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+world.issue+"/node-operations", proposal)
		apitest.RequireTaken(t, "a session proposes the requirements of "+world.issue, proposed, http.StatusOK)
	} else {
		proposed = sent("the requirements", http.MethodPost, "/node-operations", proposal)
	}
	nodes := apitest.DecodeBody[struct {
		Nodes []made `json:"nodes"`
	}](t, proposed).Nodes
	for index, requirement := range []string{"requirement", "second requirement"} {
		named(requirement, nodes[index].Address[strings.LastIndex(nodes[index].Address, "/")+1:])
	}
	world.decisionSum = testserver.ReadIssueDecisions(t, rig.Handler, world.issue).Decisions[0].TextSHA256
	world.named = append(world.named, world.issue, "<issue>", login, "<caller>")
	return world
}

func (world *nodeWorld) writes() []nodeWrite {
	node := func(kind, name string) string { return kind + "/" + world.ids[name] }
	address := func(kind, name string) string { return "dispatch://" + kind + "/" + world.ids[name] }
	posted := "dispatch://" + world.issue + "/comment/" + world.ids["comment"]
	risk := map[string]any{
		"lens": address("lens", "lens"), "heading": "The disk fills", "early_warning": "Free space falls below a tenth",
		"prevention": "Rotate the logs", "prevented_by": "dispatch://" + world.issue + "/spec#b-k1",
	}
	standard := map[string]any{"standard": "RFC 9110", "reference": "https://www.rfc-editor.org/rfc/rfc9110"}
	measured := map[string]any{"measurement": "p99 of a write", "value": "40 ms", "taken_where": "On staging", "visibility": "author"}
	finding := map[string]any{"text": "Nobody reads the alert."}
	pointer := map[string]any{"kind": "triggered_by", "action": "append", "to": address("lens", "lens")}
	on := func(version, method, pattern, kind, name string, body map[string]any) nodeWrite {
		route := strings.TrimPrefix(pattern, "/nodes/{id}/")
		return nodeWrite{method, method + " /api/" + version + "/issues/{key}" + pattern,
			"/api/" + version + "/issues/" + world.issue + apitest.NodePath(node(kind, name), route), body}
	}
	under := func(version, method, pattern string, body map[string]any) nodeWrite {
		return nodeWrite{method, method + " /api/" + version + "/issues/{key}" + pattern,
			"/api/" + version + "/issues/" + world.issue + strings.ReplaceAll(pattern, "{block_id}", "d1"), body}
	}
	return []nodeWrite{
		under("v1", http.MethodPost, "/constraints", standard),
		under("v2", http.MethodPost, "/constraints", measured),
		under("v1", http.MethodPost, "/risks", risk),
		under("v2", http.MethodPost, "/risks", risk),
		on("v1", http.MethodPost, "/nodes/{id}/findings", "lens", "lens", finding),
		on("v2", http.MethodPost, "/nodes/{id}/findings", "lens", "lens", finding),
		on("v1", http.MethodPost, "/nodes/{id}/pointers", "lens", "second lens", pointer),
		on("v2", http.MethodPost, "/nodes/{id}/pointers", "lens", "third lens", pointer),
		on("v1", http.MethodPost, "/nodes/{id}/settle", "lens", "proposed lens", map[string]any{}),
		on("v1", http.MethodPost, "/nodes/{id}/state", "lens", "overtaken lens", map[string]any{"state": "overtaken"}),
		on("v2", http.MethodPut, "/nodes/{id}/state", "lens", "gone lens", map[string]any{"state": "gone"}),
		on("v2", http.MethodPut, "/nodes/{id}/state", "lens", "second proposed lens", map[string]any{"state": "settled"}),
		under("v2", http.MethodPut, "/decisions/{block_id}/state", map[string]any{"state": "kept", "text_sha256": world.decisionSum}),
		under("v2", http.MethodPost, "/lenses", map[string]any{
			"on": "dispatch://" + world.issue + "/spec#b-r1", "kind": "pre-mortem", "verdict": "It holds.",
			"findings": []string{"The order is never checked."}, "triggered_by": address("lens", "lens"),
		}),
		under("v2", http.MethodPost, "/node-operations", map[string]any{"ops": []map[string]any{
			{"op": "create", "kind": "requirement", "text": "A repeat changes nothing.", "under": posted, "informed_by": []string{address("constraint", "constraint")}},
			{"op": "create", "kind": "check", "text": "Send it twice.", "serves": []string{"op:1"}, "fields": map[string]string{"when": "after_merge"}},
		}}),
		under("v2", http.MethodPost, "/node-operations", map[string]any{"ops": []map[string]any{
			{"op": "text", "node": address("requirement", "second requirement"), "text": "Reads see each write at once."},
			{"op": "move", "node": posted, "under": "dispatch://" + world.issue},
		}}),
	}
}

func (world *nodeWorld) reaching(hidden *nodeWorld) []nodeWrite {
	own, other := world.writes(), hidden.writes()
	lens, posted := "dispatch://lens/"+hidden.ids["lens"], "dispatch://"+hidden.issue+"/comment/"+hidden.ids["comment"]
	with := func(pattern, field string, value any) nodeWrite {
		write := own[slices.IndexFunc(own, func(write nodeWrite) bool { return write.pattern == pattern })]
		write.body = maps.Clone(write.body)
		write.body[field] = value
		return write
	}
	reaching := []nodeWrite{
		with("POST /api/v1/issues/{key}/risks", "lens", lens),
		with("POST /api/v2/issues/{key}/risks", "prevented_by", "dispatch://"+hidden.issue+"/spec#b-k1"),
		with("POST /api/v1/issues/{key}/nodes/{id}/pointers", "to", lens),
		with("POST /api/v2/issues/{key}/nodes/{id}/pointers", "to", lens),
		with("POST /api/v2/issues/{key}/lenses", "on", lens),
		with("POST /api/v2/issues/{key}/lenses", "triggered_by", lens),
		with("POST /api/v2/issues/{key}/node-operations", "ops", []map[string]any{{"op": "create", "kind": "requirement", "text": "Hidden.", "under": posted}}),
		with("POST /api/v2/issues/{key}/node-operations", "ops", []map[string]any{{"op": "settle", "node": "dispatch://requirement/" + hidden.ids["requirement"]}}),
	}
	for _, write := range other {
		if strings.Contains(write.pattern, "/nodes/{id}/") {
			write.path = strings.Replace(write.path, "/issues/"+hidden.issue+"/", "/issues/"+world.issue+"/", 1)
			reaching = append(reaching, write)
		}
	}
	return reaching
}

var nodeWriteNumber = regexp.MustCompile(`("revision":"|"event_ids":\[)\d+`)

func (world *nodeWorld) masked(body string) string {
	body = strings.NewReplacer(world.named...).Replace(body)
	body = apitest.KeywordTime.ReplaceAllString(apitest.KeywordUUID.ReplaceAllString(body, "<id>"), "<time>")
	return nodeWriteNumber.ReplaceAllString(body, "${1}<number>")
}

func writtenNodes(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	return string(apitest.DecodeBody[struct {
		Nodes json.RawMessage `json:"nodes"`
	}](t, answer).Nodes)
}

const nodeWriteRowsSQL = `
	select 'node ' || (to_jsonb(held) - '{source_event}'::text[])::text from graph_nodes held
	union all select 'tuple ' || (to_jsonb(held) - '{seq,source_event}'::text[])::text from graph_tuples held
	union all select 'agreement ' || (to_jsonb(held) - '{id}'::text[])::text from agreements held
	union all select 'event ' || (to_jsonb(held) - '{id,seq,published_at,attempt_count,next_attempt_at,published_destinations}'::text[])::text
		from events held
	union all select 'recipient ' || (to_jsonb(held) - '{event_id}'::text[])::text from event_recipients held`

// The number of the transaction that wrote a row's version only grows, so the count and the sum of these numbers are the same
// again only where nobody wrote or deleted a row.
const nodeWriteVersionSQL = `
	select concat_ws(' ',
		(select count(*) || '/' || coalesce(sum(xmin::text::bigint), 0) from graph_nodes),
		(select count(*) || '/' || coalesce(sum(xmin::text::bigint), 0) from graph_tuples),
		(select count(*) || '/' || coalesce(sum(xmin::text::bigint), 0) from agreements),
		(select count(*) || '/' || coalesce(sum(xmin::text::bigint), 0) from events),
		(select count(*) || '/' || coalesce(sum(xmin::text::bigint), 0) from event_recipients))`

func nodeWriteVersion(t *testing.T, database *store.Store) (version string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), nodeWriteVersionSQL).Scan(&version); err != nil {
		t.Fatalf("read whether a write stored a row: %v", err)
	}
	return version
}

func nodeWriteRows(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), nodeWriteRowsSQL)
	if err != nil {
		t.Fatalf("read what the writes stored: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read what the writes stored: %v", err)
	}
	held := make(map[string]int, len(stored))
	for _, row := range stored {
		held[row]++
	}
	return held
}

func changedRows(before, after map[string]int) []string {
	var changed []string
	for row, count := range after {
		for range count - before[row] {
			changed = append(changed, "+ "+row)
		}
	}
	for row, count := range before {
		for range count - after[row] {
			changed = append(changed, "- "+row)
		}
	}
	return changed
}

// TestNodeWritesStoreTheSameInEachStateOfRowSecurity sends each write on the nodes of a public issue beside a request pool: with
// row security off, with it off and members limited, and with it on. Each time a full member gets the same answer and leaves the
// same rows, the events and those whom they reach among them, and a limited member of the project does too; a repeat after a lost
// answer names the same nodes and stores nothing. A write on a hidden issue, or that names a hidden node, gets the refusal of a
// full member outside the private project, and stores nothing. At the end the issue, the documents and the nodes that the writes
// read are hidden from the role of requests, and no write is taken: none was read as the owner.
func TestNodeWritesStoreTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		member, outsider = apitest.BrokerTestPerson, apitest.UnlistedPerson
		inPublic         = "dave@example.com"
		inPrivate        = "carol@example.com"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	send := func(write nodeWrite, login, key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, rig.Handler, write.method, write.path, write.body, login, key)
	}
	refused := func(what string, write nodeWrite, login string) string {
		t.Helper()
		answer := send(write, login, uuid.NewString())
		if answer.Code < http.StatusBadRequest || answer.Code >= http.StatusInternalServerError {
			t.Errorf("%s sends %s %s: %d %s, want a refusal", login, write.pattern, what, answer.Code, answer.Body)
		}
		return strconv.Itoa(answer.Code) + " " + answer.Body.String()
	}
	version, held := nodeWriteVersion(t, rig.Database), nodeWriteRows(t, rig.Database)
	stored := func() []string {
		t.Helper()
		now := nodeWriteVersion(t, rig.Database)
		if now == version {
			return nil
		}
		rows := nodeWriteRows(t, rig.Database)
		changed := changedRows(held, rows)
		version, held = now, rows
		return changed
	}
	storedNothing := func(what string) {
		t.Helper()
		if changed := stored(); len(changed) > 0 {
			t.Errorf("%s stores %q", what, changed)
		}
	}
	open, hidden := newNodeWorld(t, rig, apitest.BrokerTestProject, member), newNodeWorld(t, rig, apitest.PrivateTestProject, member)
	reaching := open.reaching(hidden)

	first := make([]string, len(open.writes()))
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", apitest.BrokerTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", apitest.PrivateTestProject)
		storetest.HideFromRequests(t, rig.Database, "people", "true")
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		writers := []string{member, outsider}
		if state.Policies {
			writers = append(writers, inPublic)
		}
		worlds := make([]*nodeWorld, len(writers))
		for index, login := range writers {
			worlds[index] = newNodeWorld(t, rig, apitest.BrokerTestProject, login)
		}
		stored()
		for at, write := range open.writes() {
			state.RequireRole(t, write.pattern, func() {
				for _, world := range worlds {
					write, key := world.writes()[at], uuid.NewString()
					answer, rows := send(write, world.login, key), stored()
					if answer.Code >= http.StatusBadRequest || len(rows) == 0 {
						t.Errorf("%s sends %s while %s: %d %s, which stores %d rows", world.login, write.pattern, state.Name, answer.Code, answer.Body, len(rows))
					}
					for index, row := range rows {
						rows[index] = world.masked(row)
					}
					slices.Sort(rows)
					got := strconv.Itoa(answer.Code) + " " + world.masked(answer.Body.String()) + "\n" + strings.Join(rows, "\n")
					if first[at] == "" {
						first[at] = got
					} else if got != first[at] {
						t.Errorf("%s sends %s while %s:\n%s\nwant\n%s", world.login, write.pattern, state.Name, got, first[at])
					}
					apitest.RequireAnswerAgain(t, "the repeat of "+write.pattern+" while "+state.Name, answer, send(write, world.login, key))
					if strings.HasSuffix(write.pattern, "/node-operations") {
						apitest.LoseAnswer(t, rig.Database, key)
						again := send(write, world.login, key)
						if again.Code != answer.Code || !apitest.Replayed(again) || writtenNodes(t, again) != writtenNodes(t, answer) {
							t.Errorf("%s repeats %s after its answer was lost while %s: %d %s (replayed: %t), want the nodes of %s",
								world.login, write.pattern, state.Name, again.Code, again.Body, apitest.Replayed(again), answer.Body)
						}
					}
					storedNothing("the repeat of " + write.pattern + " while " + state.Name)
				}
			})
		}

		for at, write := range hidden.writes() {
			want := refused("on a hidden issue while "+state.Name, write, outsider)
			if !state.Policies {
				continue
			}
			if got := refused("on a hidden issue while "+state.Name, write, inPublic); got != want {
				t.Errorf("a limited member sends %s on a hidden issue while %s: %s, want %s", write.pattern, state.Name, got, want)
			}
			got := refused("on an issue of another project while "+state.Name, open.writes()[at], inPrivate)
			if open.masked(got) != hidden.masked(want) {
				t.Errorf("a limited member of the private project sends %s on an issue of the public one while %s: %s, want %s", write.pattern, state.Name, got, want)
			}
		}
		for _, write := range reaching {
			state.RequireRole(t, write.pattern, func() {
				want := refused("with a hidden node while "+state.Name, write, outsider)
				if !state.Policies {
					return
				}
				if got := refused("with a hidden node while "+state.Name, write, inPublic); hidden.masked(got) != hidden.masked(want) {
					t.Errorf("a limited member sends %s with a hidden node while %s: %s, want %s", write.pattern, state.Name, got, want)
				}
			})
		}
		storedNothing("one of the refused writes while " + state.Name)
	})

	last := newNodeWorld(t, rig, apitest.BrokerTestProject, member)
	storetest.HideFromRequests(t, rig.Database, "issues", `key = '`+last.issue+`'`)
	storetest.HideFromRequests(t, rig.Database, "artifacts", `issue_key = '`+last.issue+`'`)
	storetest.HideFromRequests(t, rig.Database, "graph_nodes", "true")
	stored()
	for _, write := range last.writes() {
		refused("with its rows hidden from the role of requests", write, member)
	}
	storedNothing("one of the writes whose rows are hidden from the role of requests")
}

// TestNodeWritesAreJudgedByRowsHiddenFromTheWriter hides rows from the role of requests by which the server decides a write on
// the nodes of an issue: a parent, a supersession, a check, the newest rows of a node, the kind that a lens holds and the kinds
// that there are. Each write is refused or taken as where its writer reads them, its event says where the node stands, and no
// refusal names a hidden node. A node that the caller names and that is hidden is refused as one that nobody has, at either end
// of a link.
func TestNodeWritesAreJudgedByRowsHiddenFromTheWriter(t *testing.T) {
	t.Parallel()
	const member = apitest.BrokerTestPerson
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	world := newNodeWorld(t, rig, apitest.BrokerTestProject, member)
	send := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, rig.Handler, method, "/api/v2/issues/"+world.issue+path, body, member, uuid.NewString())
	}
	operate := func(ops ...map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return send(http.MethodPost, "/node-operations", map[string]any{"ops": ops})
	}
	posted := "dispatch://" + world.issue + "/comment/" + world.ids["comment"]
	made := operate(
		map[string]any{"op": "create", "kind": "requirement", "text": "A node stands under one node.", "under": posted},
		map[string]any{"op": "create", "kind": "check", "text": "Move it twice.", "serves": []string{"op:1"}, "fields": map[string]string{"when": "after_merge"}},
		map[string]any{"op": "create", "kind": "supersession", "under": posted},
	)
	apitest.RequireTaken(t, "the nodes of "+world.issue, made, http.StatusOK)
	nodes := apitest.DecodeBody[struct {
		Nodes []struct {
			Address string `json:"address"`
		} `json:"nodes"`
	}](t, made).Nodes
	requirement, check, supersession := nodes[0].Address, nodes[1].Address, nodes[2].Address
	idOf := func(address string) string { return address[strings.LastIndex(address, "/")+1:] }
	named := map[string]string{"requirement": world.ids["second requirement"], "constraint": world.ids["constraint"], "lens": world.ids["lens"]}

	testserver.InEachRowSecurityState(t, rig.Database, &roles, func() {}, func(testserver.RowSecurityState) {})
	if _, err := rig.Database.Pool.Exec(t.Context(), `update graph_nodes set project_key = $1 where id = $2`,
		apitest.PrivateTestProject, idOf(check)); err != nil {
		t.Fatalf("put the check into a project that its requirement is not in: %v", err)
	}
	quoted := func(ids ...string) string { return `'` + strings.Join(ids, `', '`) + `'` }
	hidden := quoted(idOf(check), idOf(supersession), named["requirement"], named["constraint"], named["lens"])
	storetest.HideFromRequests(t, rig.Database, "graph_nodes", `kind = 'lens_kind' or id in (`+hidden+`)`)
	storetest.HideFromRequests(t, rig.Database, "graph_tuples", `to_kind = 'lens_kind' or from_id in (`+hidden+`)
		or kind <> 'of_issue' and from_id = `+quoted(idOf(requirement)))
	revision := func() (current string) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select max(seq)::text from graph_tuples where from_kind = 'requirement' and from_id = $1`, idOf(requirement)).Scan(&current); err != nil {
			t.Fatalf("read the revision of the requirement: %v", err)
		}
		return current
	}

	refused := func(what string, answer *httptest.ResponseRecorder, code string) {
		t.Helper()
		body := answer.Body.String()
		if got := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code; answer.Code < http.StatusBadRequest || code != "" && got != code {
			t.Errorf("%s: %d %s, want %s", what, answer.Code, body, code)
		}
		for _, node := range []string{check, supersession} {
			if strings.Contains(body, idOf(node)) {
				t.Errorf("%s names the hidden %s: %s", what, node, body)
			}
		}
	}
	pointers := func(name string) string { return apitest.NodePath("lens/"+world.ids[name], "pointers") }
	held := nodeWriteRows(t, rig.Database)
	refused("the comment moves under the requirement that stands under it",
		operate(map[string]any{"op": "move", "node": posted, "under": requirement}), "NODE_UNDER_ITSELF")
	refused("a second supersession of the comment",
		operate(map[string]any{"op": "create", "kind": "supersession", "under": posted}), "SUPERSESSION_EXISTS")
	refused("the requirement that the check serves alone is deleted",
		operate(map[string]any{"op": "delete", "node": requirement}), "REQUIREMENT_HAS_CHECKS")
	older := operate(map[string]any{"op": "text", "node": requirement, "text": "A node has one parent.", "revision": "1"})
	if body := older.Body.String(); !strings.Contains(body, strconv.Quote(revision())) {
		t.Errorf("the refusal of a text over an older revision does not give the revision %s: %s", revision(), body)
	}
	refused("a text over an older revision", older, "NODE_CHANGED")
	refused("a lens that has a kind takes another one",
		send(http.MethodPost, pointers("second lens"), map[string]any{"kind": "has_kind", "action": "append", "to": "dispatch://lens_kind/trade-off"}), "")

	nobodys := uuid.NewString()
	for _, end := range []struct {
		what, hidden string
		write        func(id string) *httptest.ResponseRecorder
	}{
		{"the node of a state", named["requirement"], func(id string) *httptest.ResponseRecorder {
			return send(http.MethodPut, apitest.NodePath("requirement/"+id, "state"), map[string]any{"state": "gone"})
		}},
		{"the node of an operation", named["requirement"], func(id string) *httptest.ResponseRecorder {
			return operate(map[string]any{"op": "delete", "node": "dispatch://requirement/" + id})
		}},
		{"the requirement that a check serves", named["requirement"], func(id string) *httptest.ResponseRecorder {
			return operate(map[string]any{"op": "create", "kind": "check", "text": "Look.", "under": posted,
				"serves": []string{"dispatch://requirement/" + id}, "fields": map[string]string{"when": "after_merge"}})
		}},
		{"the constraint that informs a requirement", named["constraint"], func(id string) *httptest.ResponseRecorder {
			return operate(map[string]any{"op": "create", "kind": "requirement", "text": "Look.", "under": posted,
				"informed_by": []string{"dispatch://constraint/" + id}})
		}},
		{"the lens that triggered a lens", named["lens"], func(id string) *httptest.ResponseRecorder {
			return send(http.MethodPost, pointers("third lens"), map[string]any{"kind": "triggered_by", "action": "append", "to": "dispatch://lens/" + id})
		}},
	} {
		answer := func(id string) string {
			sent := end.write(id)
			refused(end.what+", which is hidden or nobody's", sent, "")
			return strconv.Itoa(sent.Code) + " " + world.masked(strings.ReplaceAll(sent.Body.String(), id, "<node>"))
		}
		if got, want := answer(end.hidden), answer(nobodys); got != want {
			t.Errorf("%s is hidden: %s, want the answer where nobody has it: %s", end.what, got, want)
		}
	}
	if changed := changedRows(held, nodeWriteRows(t, rig.Database)); len(changed) > 0 {
		t.Errorf("the refused writes store %q", changed)
	}

	apitest.RequireTaken(t, "a lens of a kind that the caller's role does not read",
		send(http.MethodPost, "/lenses", map[string]any{"on": "dispatch://" + world.issue + "/spec", "kind": "pre-mortem"}), http.StatusCreated)
	retold := operate(map[string]any{"op": "text", "node": requirement, "text": "A node stands under one node at a time.", "revision": revision()})
	apitest.RequireTaken(t, "a new text of the requirement", retold, http.StatusOK)
	answered := apitest.DecodeBody[struct {
		Nodes []struct {
			Revision string `json:"revision"`
		} `json:"nodes"`
	}](t, retold).Nodes
	if want := revision(); len(answered) != 1 || answered[0].Revision != want {
		t.Errorf("the new text answers the revisions %v, want %s", answered, want)
	}
	var payload string
	if err := rig.Database.Pool.QueryRow(t.Context(),
		`select payload::text from events where issue_key = $1 and type = 'node.changed' order by id desc limit 1`, world.issue).Scan(&payload); err != nil {
		t.Fatalf("read the event of the new text: %v", err)
	}
	if !strings.Contains(payload, world.ids["comment"]) {
		t.Errorf("the event of the new text does not say that the requirement stands under the comment: %s", payload)
	}
}
