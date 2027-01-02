//go:build testhooks

package graph_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/dispatchops/nodes"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apinodes "github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const nodesPath = "/api/v2/nodes"

type nodeWriteIssue struct{ key, spec, lens, check string }

type nodeWrite struct {
	name, kind, title string
	members           map[string]any
}

func (write nodeWrite) body(issue string) map[string]any {
	body := maps.Clone(write.members)
	body["issue"], body["kind"] = issue, write.kind
	return body
}

func (write nodeWrite) atItsOwnAddress(issue string) (path string, body map[string]any) {
	routes, body := apitest.NodeRoutes{Version: "v2"}, maps.Clone(write.members)
	switch write.kind {
	case nodes.KindConstraint:
		return routes.Constraints(issue), body
	case nodes.KindLens:
		body["kind"] = body["lens_kind"]
		delete(body, "lens_kind")
		return routes.Lenses(issue), body
	case nodes.KindRisk:
		return routes.Under(issue, "/risks"), body
	}
	lens := body["lens"].(string)
	delete(body, "lens")
	return routes.Under(issue, apitest.NodePath(lens, "findings")), body
}

func nodeWritesUnder(issue nodeWriteIssue) []nodeWrite {
	address := "dispatch://" + issue.key + "/spec"
	risk := func(lens string, more map[string]any) map[string]any {
		members := map[string]any{"lens": lens, "heading": "The disk fills.", "early_warning": "Free space falls.", "prevention": "Rotate\rthe logs."}
		maps.Copy(members, more)
		return members
	}
	writes := []nodeWrite{
		{"a standard", nodes.KindConstraint, "RFC 9110", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2\rof the text"}},
		{"a measurement", nodes.KindConstraint, "The slowest write", map[string]any{"measurement": "The slowest write", "value": "41 ms", "taken_where": "the staging pod"}},
		{"a constraint for its author", nodes.KindConstraint, "RFC 9110", map[string]any{"standard": "RFC 9110", "reference": "section 15", "visibility": graphstore.VisibilityAuthor}},
		{"a lens", nodes.KindLens, "trade-off analysis", map[string]any{"on": address, "lens_kind": "trade-off"}},
		{"a lens with its findings", nodes.KindLens, "Keep the queue.", map[string]any{
			"on": address, "lens_kind": "botec", "verdict": "Keep the queue.", "triggered_by": issue.lens,
			"findings": []string{"The queue has no bound.", "The writer\rwaits."},
		}},
		{"a risk", nodes.KindRisk, "The disk fills.", risk(issue.lens, nil)},
		{"a finding", nodes.KindFinding, "The queue has no bound.", map[string]any{"lens": issue.lens, "text": "The queue has no bound."}},
	}
	if issue.check != "" {
		writes = append(writes, nodeWrite{"a risk with its check", nodes.KindRisk, "The disk fills.", risk(issue.lens, map[string]any{"prevented_by": issue.check})})
	}
	return writes
}

type nodeRows struct {
	nodes []string
	tuple int64
	event int64
}

func nodeRowsNow(t *testing.T, database *store.Store) (now nodeRows) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select
		(select coalesce(array_agg(kind || '/' || id), '{}') from graph_nodes),
		(select coalesce(max(seq), 0) from graph_tuples),
		(select count(*) from events)`).Scan(&now.nodes, &now.tuple, &now.event); err != nil {
		t.Fatalf("read what the graph holds: %v", err)
	}
	return now
}

func (before nodeRows) written(t *testing.T, database *store.Store) (rows []string, events int64) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select (
		select coalesce(array_agg(line), '{}') from (
			select (to_jsonb(node) - 'made_at')::text as line from graph_nodes node
			where not kind || '/' || id = any($1) and (kind in ('constraint', 'lens', 'risk') or kind = 'block' and id like 'lens/%')
			union all
			select (to_jsonb(tuple) - 'seq' - 'at')::text from graph_tuples tuple
			where seq > $2 and (from_kind in ('constraint', 'lens', 'risk') or from_kind = 'block' and from_id like 'lens/%')
		) written), (select count(*) from events) - $3`, before.nodes, before.tuple, before.event).Scan(&rows, &events); err != nil {
		t.Fatalf("read what a write stored: %v", err)
	}
	return rows, events
}

func itemOfItsOwnAnswer(write nodeWrite, issue string, answer map[string]any) map[string]any {
	item := map[string]any{
		"kind": write.kind, "title": write.title, "issue_key": issue, "document": nil, "href": "/issues/" + issue,
	}
	for _, member := range []string{"address", "id", "author", "created_at", "state", "visibility", "write_recipients"} {
		item[member] = answer[member]
		delete(answer, member)
	}
	delete(answer, "block_id")
	if write.kind == nodes.KindLens {
		answer["kind"] = map[string]any{"id": answer["kind"]}
		triggeredBy := []any{}
		if answer["triggered_by"] != nil {
			triggeredBy = append(triggeredBy, answer["triggered_by"])
		}
		answer["triggered_by"], answer["triggered"], answer["risks"] = triggeredBy, []any{}, []any{}
		for _, finding := range answer["findings"].([]any) {
			maps.DeleteFunc(finding.(map[string]any), func(member string, _ any) bool {
				return !slices.Contains([]string{"address", "text", "text_tree", "state", "visibility"}, member)
			})
		}
	}
	item[write.kind] = answer
	return item
}

func takeWhatOnlyTheItemHolds(t *testing.T, write nodeWrite, item map[string]any, trees bool) {
	t.Helper()
	take := func(held map[string]any, member string) any {
		value := held[member]
		delete(held, member)
		return value
	}
	own, _ := item[write.kind].(map[string]any)
	ranked := []any{}
	switch write.kind {
	case nodes.KindLens:
		kind := own["kind"].(map[string]any)
		if words, _ := take(kind, "words").(string); words == "" {
			t.Errorf("%s names its kind %v without its words", write.name, kind["id"])
		}
		if tree := take(kind, "words_tree"); (tree != nil) != trees {
			t.Errorf("%s has the tree %v for the words of its kind, asked for %t", write.name, tree, trees)
		}
		ranked = own["findings"].([]any)
	case nodes.KindFinding:
		ranked = []any{own}
	}
	var last float64
	for _, finding := range ranked {
		rank, _ := take(finding.(map[string]any), "rank").(float64)
		if rank <= last {
			t.Errorf("%s ranks a finding %v after one of rank %v, want a higher one", write.name, rank, last)
		}
		last = rank
	}
	if tree := take(item, "title_tree"); (tree != nil) != trees {
		t.Errorf("%s has the title tree %v, asked for %t", write.name, tree, trees)
	}
}

func likeEveryIssue(t *testing.T, write nodeWrite, issue nodeWriteIssue, item map[string]any, rows []string) (string, []string) {
	t.Helper()
	var names []string
	name := func(address any, as string) {
		if text, _ := address.(string); text != "" {
			names = append(names, strings.TrimPrefix(text[strings.LastIndexAny(text, "/#")+1:], "b-"), as)
		}
	}
	name(item["address"], "NODE")
	if write.kind == nodes.KindLens {
		for index, finding := range item[write.kind].(map[string]any)["findings"].([]any) {
			name(finding.(map[string]any)["address"], fmt.Sprintf("FINDING-%d", index))
		}
	}
	name(issue.lens, "LENS")
	name(issue.spec, "SPEC")
	name(issue.key, "ISSUE")
	item["created_at"] = item["created_at"] != nil
	text, err := json.MarshalIndent(item, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	alike := strings.NewReplacer(names...)
	lines := make([]string, len(rows))
	for index, row := range rows {
		lines[index] = alike.Replace(row)
	}
	slices.Sort(lines)
	return alike.Replace(string(text)), lines
}

type nodeWriteSender struct {
	rig   testserver.WriteRig
	class apitest.CredentialClass
	trees bool
}

func (sender nodeWriteSender) send(t *testing.T, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if actor := sender.class.Actor(); actor != nil {
		body["actor"] = actor
	}
	request := sender.class.Request(t, http.MethodPost, path, body)
	if sender.trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	return sender.rig.Serve(request)
}

func seedNodeWriteIssue(t *testing.T, rig testserver.WriteRig, project, title string) nodeWriteIssue {
	t.Helper()
	browser := nodeWriteSender{rig: rig, class: rig.Class(t, "browser")}
	filed := apitest.CreatedIssue(t, "file "+title, browser.send(t, "/api/v2/issues", map[string]any{
		"project": project, "title": title, "spec": "# Spec\n\nA passage.", "force": true,
	}))
	issue := nodeWriteIssue{key: filed.Key, spec: filed.PrimaryArtifactID}
	written := browser.send(t, apitest.NodeRoutes{}.Lenses(issue.key), map[string]any{
		"on": "dispatch://" + issue.key + "/spec", "kind": graphstore.LensKindPreMortem,
	})
	apitest.RequireTaken(t, "a pre-mortem under "+title, written, http.StatusCreated)
	issue.lens = apitest.DecodeBody[issues.LensInvokedForTest](t, written).Address
	return issue
}

func agentClass(t *testing.T, rig testserver.WriteRig, name string, change func(*ciphertoken.Introspection)) apitest.CredentialClass {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session = "ses_node_" + strings.ReplaceAll(name, " ", "_")
	change(&answer)
	rig.Broker.Says(name, answer)
	return apitest.CredentialClass{Name: name, Session: answer.Session, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, name, body)
	}}
}

// TestANodeWrittenAtTheOneAddressIsTheOneItsOwnAddressWrites makes each kind of node at the address
// of its kind and at the one address, on two like issues: the rows of the graph and the count of
// events are the same, and the answer is the item of the list with what the old answer said.
func TestANodeWrittenAtTheOneAddressIsTheOneItsOwnAddressWrites(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	browser := nodeWriteSender{rig: rig, class: rig.Class(t, "browser")}
	checked := seedNodeWriteIssue(t, rig, apitest.BrokerTestProject, "The issue of the check")
	uploaded := browser.send(t, apitest.NodeRoutes{Version: "v2"}.Under(checked.key, "/artifacts"), map[string]any{"name": "verification.md", "content": apitest.TwoChecks})
	apitest.RequireTaken(t, "the document of the check", uploaded, http.StatusCreated)
	check := refs.BlockRef("dispatch://"+checked.key+"/artifact/"+apitest.DecodeBody[apitest.UploadedArtifact](t, uploaded).Artifact.Slug, "k1")
	old, one := seedNodeWriteIssue(t, rig, apitest.BrokerTestProject, "Written at the old addresses"), seedNodeWriteIssue(t, rig, apitest.BrokerTestProject, "Written at the one address")
	old.check, one.check = check, check

	for _, trees := range []bool{false, true} {
		sender := nodeWriteSender{rig: rig, class: browser.class, trees: trees}
		oneWrites := nodeWritesUnder(one)
		for at, write := range nodeWritesUnder(old) {
			before := nodeRowsNow(t, rig.Database)
			path, body := write.atItsOwnAddress(old.key)
			first := sender.send(t, path, body)
			apitest.RequireTaken(t, write.name+" at its own address", first, http.StatusCreated)
			oldRows, oldEvents := before.written(t, rig.Database)
			before = nodeRowsNow(t, rig.Database)
			second := sender.send(t, nodesPath, oneWrites[at].body(one.key))
			apitest.RequireTaken(t, write.name+" at the one address", second, http.StatusCreated)
			oneRows, oneEvents := before.written(t, rig.Database)

			want, item := itemOfItsOwnAnswer(write, old.key, apitest.DecodeBody[map[string]any](t, first)), apitest.DecodeBody[map[string]any](t, second)
			takeWhatOnlyTheItemHolds(t, write, item, trees)
			wantText, wantLines := likeEveryIssue(t, write, old, want, oldRows)
			text, lines := likeEveryIssue(t, write, one, item, oneRows)
			if text != wantText {
				t.Errorf("%s answers\n%s\nwant what its own address says, as an item of the list\n%s", write.name, text, wantText)
			}
			if len(wantLines) == 0 || !slices.Equal(lines, wantLines) || oneEvents != oldEvents {
				t.Errorf("%s stores %d events and\n%s\nwant what its own address stores, %d events and\n%s", write.name,
					oneEvents, strings.Join(lines, "\n"), oldEvents, strings.Join(wantLines, "\n"))
			}
		}
	}
}

func requireLikeItsOwnAddress(t *testing.T, what string, one, own *httptest.ResponseRecorder) {
	t.Helper()
	oneCode, ownCode := apitest.DecodeBody[apitest.RefusalAnswer](t, one).Code, apitest.DecodeBody[apitest.RefusalAnswer](t, own).Code
	if one.Code != own.Code || oneCode != ownCode {
		t.Errorf("%s answers %d %s, want what its own address answers, %d %s", what, one.Code, oneCode, own.Code, ownCode)
	}
}

// TestTheOneNodeAddressRefusesWhomTheOwnAddressesRefuse holds each kind to the sight and the project
// of its caller, before any other refusal, with the words for an issue that nobody filed.
func TestTheOneNodeAddressRefusesWhomTheOwnAddressesRefuse(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	open, private := seedNodeWriteIssue(t, rig, apitest.BrokerTestProject, "Open work"), seedNodeWriteIssue(t, rig, apitest.PrivateTestProject, "Work that is kept private")
	const outsider, guest = "outsider@example.com", "guest@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, guest, "restricted", apitest.BrokerTestProject)
	of := func(name, person string) apitest.CredentialClass {
		return agentClass(t, rig, name, func(answer *ciphertoken.Introspection) { answer.Person = person })
	}
	guests := of("a restricted member with a place in the project", guest)
	for _, row := range []struct {
		class  apitest.CredentialClass
		issue  nodeWriteIssue
		status int
		code   apicode.Code
	}{
		{rig.Class(t, "browser"), private, http.StatusCreated, apicode.Code{}},
		{rig.Class(t, "person-broker"), private, http.StatusNotFound, apicode.IssueNotFound},
		{rig.Class(t, "project-scoped"), private, http.StatusForbidden, apicode.ProjectScope},
		{of("a member outside the project", outsider), private, http.StatusNotFound, apicode.IssueNotFound},
		{of("a restricted member without a project", apitest.AccessRestricted), open, http.StatusNotFound, apicode.IssueNotFound},
		{guests, private, http.StatusNotFound, apicode.IssueNotFound},
		{guests, open, http.StatusCreated, apicode.Code{}},
	} {
		sender := nodeWriteSender{rig: rig, class: row.class}
		project, _, _ := strings.Cut(row.issue.key, "-")
		nobodys := project + "-404"
		for _, write := range nodeWritesUnder(row.issue) {
			what := write.name + " of " + row.class.Name + " under " + row.issue.key
			answer := sender.send(t, nodesPath, write.body(row.issue.key))
			if answer.Code != row.status {
				t.Errorf("%s: %d %s, want %d %s", what, answer.Code, answer.Body.String(), row.status, row.code.Name())
			}
			path, body := write.atItsOwnAddress(row.issue.key)
			requireLikeItsOwnAddress(t, what, answer, sender.send(t, path, body))
			if row.status == http.StatusCreated {
				continue
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); refusal.Code != row.code.Name() {
				t.Errorf("%s is refused with %s, want %s", what, refusal.Code, row.code.Name())
			}
			missing := sender.send(t, nodesPath, write.body(nobodys))
			if want := strings.ReplaceAll(missing.Body.String(), nobodys, row.issue.key); missing.Code != answer.Code || want != answer.Body.String() {
				t.Errorf("%s answers %d %s, want the answer for an issue that nobody filed, %d %s", what, answer.Code, answer.Body.String(), missing.Code, want)
			}
			mixed := write.body(row.issue.key)
			mixed["text"], mixed["standard"] = "A text.", "A standard."
			if early := sender.send(t, nodesPath, mixed); early.Code != answer.Code || early.Body.String() != answer.Body.String() {
				t.Errorf("%s with a member of another kind answers %d %s, want the issue's refusal first, %d %s",
					what, early.Code, early.Body.String(), answer.Code, answer.Body.String())
			}
		}
	}
}

// TestANodeWriteRefusesABodyItsKindDoesNotTake holds every wrong body to one code, whose words name
// the member, and to no stored row.
func TestANodeWriteRefusesABodyItsKindDoesNotTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	issue := nodeWriteIssue{key: rig.Issue, lens: lens.Address}
	whole := map[string]nodeWrite{}
	for _, write := range nodeWritesUnder(issue) {
		if _, held := whole[write.kind]; !held {
			whole[write.kind] = write
		}
	}
	type wrong struct {
		name, body string
		names      []string
	}
	encoded := func(body map[string]any) string {
		text, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	rows := []wrong{
		{"no JSON", `{"issue":`, nil},
		{"no body", ``, nil},
		{"a list", `[]`, nil},
	}
	changed := func(kind, member string, value any, names ...string) {
		body := whole[kind].body(rig.Issue)
		if value == nil {
			delete(body, member)
		} else {
			body[member] = value
		}
		if len(names) == 0 {
			names = []string{member}
		}
		rows = append(rows, wrong{fmt.Sprintf("a %s with %s %v", kind, member, value), encoded(body), names})
	}
	members := map[string][]string{
		nodes.KindConstraint: {"standard", "reference", "measurement", "value", "taken_where"},
		nodes.KindLens:       {"on", "lens_kind", "verdict", "findings", "triggered_by"},
		nodes.KindRisk:       {"lens", "heading", "early_warning", "prevention", "prevented_by"},
		nodes.KindFinding:    {"lens", "text"},
	}
	for kind, own := range members {
		changed(kind, "issue", nil)
		changed(kind, "issue", 7, "body.issue")
		changed(kind, "kind", nil)
		changed(kind, "kind", "insight", "body.kind")
		changed(kind, "visibility", "team", "body.visibility")
		for member := range whole[kind].members {
			changed(kind, member, nil)
			changed(kind, member, "  ")
		}
		for _, others := range members {
			for _, member := range others {
				if slices.Contains(own, member) {
					continue
				}
				var value any = "Of another kind."
				if member == "findings" {
					value = []string{"Of another kind."}
				}
				changed(kind, member, value, kind, member)
			}
		}
	}
	send := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, nodesPath, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}
	before := nodeRowsNow(t, rig.Database)
	for _, row := range rows {
		answer := send(row.body)
		t.Run(row.name, func(t *testing.T) {
			apitest.RequireRefused(t, answer, http.StatusBadRequest, apicode.InvalidInput.Name(), row.names...)
		})
	}
	if stored, _ := before.written(t, rig.Database); len(stored) != 0 {
		t.Errorf("the refused writes store %q, want nothing", stored)
	}
	for kind, write := range whole {
		body := write.body(rig.Issue)
		for _, others := range members {
			for _, member := range others {
				if _, sent := body[member]; !sent {
					body[member] = nil
				}
			}
		}
		if answer := send(encoded(body)); answer.Code != http.StatusCreated {
			t.Errorf("a %s with a null for each member that it leaves out: %d %s, want it written", kind, answer.Code, answer.Body.String())
		}
	}
}

// TestANodeWriteRefusesByTheMemberThatNamesWhatItCannotTake holds each refusal that rests on a node
// the body names, or on a node's visibility, to the code of its member. The address of each kind
// refuses the same write, and stores nothing either.
func TestANodeWriteRefusesByTheMemberThatNamesWhatItCannotTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	lensOf := func(kind, login, visibility string) string {
		return rig.Invoke(rig.Spec, kind, login, map[string]any{"visibility": visibility}).Address
	}
	takenGone := func(address, login string) string {
		apitest.RequireTaken(t, login+" deletes "+address, apitest.WriteStateAs(t, rig.Handler, rig.Issue, address, graphstore.StateGone, login), http.StatusOK)
		return address
	}
	premortem, tradeOff := lensOf(graphstore.LensKindPreMortem, "alice", graphstore.VisibilityProject), lensOf("trade-off", "alice", graphstore.VisibilityProject)
	reserved := lensOf(graphstore.LensKindPreMortem, "alice", graphstore.VisibilityAuthor)
	deleted := takenGone(lensOf(graphstore.LensKindPreMortem, "alice", graphstore.VisibilityProject), "alice")
	bobs := lensOf(graphstore.LensKindPreMortem, "bob", graphstore.VisibilityAuthor)
	bobsDeleted := takenGone(lensOf(graphstore.LensKindPreMortem, "bob", graphstore.VisibilityAuthor), "bob")
	nobodys := graphkit.LensAddress("3f0c6a52-7c1e-4f0e-9a44-6f4a8f0c9b17")
	noDocument := "dispatch://" + rig.Issue + "/artifact/no-such-document"

	type refusal struct {
		kind, member string
		value        any
		status       int
		code         apicode.Code
		own          apicode.Code
		names        string
	}
	var refusals []refusal
	named := func(status int, code, own apicode.Code, address string, members ...[2]string) {
		for _, at := range members {
			refusals = append(refusals, refusal{at[0], at[1], address, status, code, own, address})
		}
	}
	on, trigger := [2]string{nodes.KindLens, "on"}, [2]string{nodes.KindLens, "triggered_by"}
	risks, finding, check := [2]string{nodes.KindRisk, "lens"}, [2]string{nodes.KindFinding, "lens"}, [2]string{nodes.KindRisk, "prevented_by"}
	for _, missing := range []string{nobodys, noDocument, bobs, bobsDeleted} {
		named(http.StatusNotFound, apicode.NodeNotFound, apicode.NotFound, missing, on, trigger, risks, finding, check)
	}
	named(http.StatusGone, apicode.NodeDeleted, apicode.NodeGone, deleted, on, risks, finding)
	named(http.StatusGone, apicode.NodeDeleted, apicode.NotFound, deleted, trigger)
	invalid := func(kind, member string, value any, own apicode.Code) {
		refusals = append(refusals, refusal{kind, member, value, http.StatusBadRequest, apicode.InvalidInput, own, member})
	}
	invalid(nodes.KindLens, "lens_kind", "no-such-kind", apicode.InvalidPointer)
	invalid(nodes.KindLens, "triggered_by", rig.Spec, apicode.InvalidPointer)
	invalid(nodes.KindLens, "findings", []string{"The queue has no bound.", " "}, apicode.LensInput)
	invalid(nodes.KindRisk, "lens", tradeOff, apicode.InvalidPointer)
	invalid(nodes.KindRisk, "prevented_by", rig.Requirement, apicode.InvalidPointer)
	invalid(nodes.KindFinding, "lens", rig.Spec, apicode.InvalidPointer)

	bodies := map[string]map[string]any{
		nodes.KindLens:    {"on": rig.Spec, "lens_kind": "trade-off"},
		nodes.KindRisk:    {"lens": premortem, "heading": "The disk fills.", "early_warning": "Free space falls.", "prevention": "Rotate the logs."},
		nodes.KindFinding: {"lens": premortem, "text": "The queue has no bound."},
	}
	before := nodeRowsNow(t, rig.Database)
	requireRefused := func(what string, write nodeWrite, held refusal) {
		t.Run(what, func(t *testing.T) {
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, nodesPath, write.body(rig.Issue), "alice")
			path, body := write.atItsOwnAddress(rig.Issue)
			own := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, "alice")
			apitest.RequireRefused(t, own, held.own.Status(), held.own.Name())
			refused := apitest.RequireRefused(t, answer, held.status, held.code.Name(), held.names)
			if held.code == apicode.InvalidInput && !strings.HasPrefix(refused.Error, held.names+": ") {
				t.Errorf("the refusal %q does not begin with its member, %s", refused.Error, held.names)
			}
		})
	}
	for _, held := range refusals {
		write := nodeWrite{kind: held.kind, members: maps.Clone(bodies[held.kind])}
		write.members[held.member] = held.value
		requireRefused(fmt.Sprintf("a %s with %s %v", held.kind, held.member, held.value), write, held)
	}
	for kind, parent := range map[string]string{nodes.KindLens: "on", nodes.KindRisk: "lens", nodes.KindFinding: "lens"} {
		write := nodeWrite{kind: kind, members: maps.Clone(bodies[kind])}
		write.members[parent], write.members["visibility"] = reserved, graphstore.VisibilityProject
		requireRefused("a "+kind+" that more may see than its "+parent, write,
			refusal{status: http.StatusBadRequest, code: apicode.InvalidInput, own: apicode.VisibilityWiderThanParent, names: "visibility"})
	}
	if stored, _ := before.written(t, rig.Database); len(stored) != 0 {
		t.Errorf("the refused writes store %q, want nothing", stored)
	}
}

// TestANodeWriteSentTwiceIsWrittenOnceAndJudgedByItsIssue repeats each kind under its
// Idempotency-Key, and again once its sender no longer sees the issue.
func TestANodeWriteSentTwiceIsWrittenOnceAndJudgedByItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	writes := nodeWritesUnder(nodeWriteIssue{key: rig.Issue, lens: lens.Address, check: rig.Check})
	send := func(at int) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, nodesPath, writes[at].body(rig.Issue), "bob", fmt.Sprintf("node-write-%d", at))
	}
	sendToItsOwn := func(at int) *httptest.ResponseRecorder {
		path, body := writes[at].atItsOwnAddress(rig.Issue)
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, body, "bob", fmt.Sprintf("own-write-%d", at))
	}
	written := make([]string, len(writes))
	for at, write := range writes {
		before := nodeRowsNow(t, rig.Database)
		first := send(at)
		apitest.RequireTaken(t, write.name, first, http.StatusCreated)
		stored, _ := before.written(t, rig.Database)
		again := send(at)
		if again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
			t.Errorf("%s sent again: %d, replayed %t, %s, want the first answer %s", write.name, again.Code, apitest.Replayed(again), again.Body.String(), first.Body.String())
		}
		if after, _ := before.written(t, rig.Database); len(stored) == 0 || len(after) != len(stored) {
			t.Errorf("%s sent twice stores %d rows after the %d of its first write, want them once", write.name, len(after), len(stored))
		}
		written[at] = apitest.DecodeBody[nodes.Node](t, first).Address
		apitest.RequireTaken(t, write.name+" at its own address", sendToItsOwn(at), http.StatusCreated)
	}
	testserver.HideProject(t, rig.Database, rig.Deps, "RSN")
	for at, write := range writes {
		before := nodeRowsNow(t, rig.Database)
		answer := send(at)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusNotFound || refusal.Code != apicode.IssueNotFound.Name() ||
			strings.Contains(answer.Body.String(), written[at]) {
			t.Errorf("%s sent again under an issue that its sender no longer sees: %d %s, want 404 %s without %s",
				write.name, answer.Code, answer.Body.String(), apicode.IssueNotFound.Name(), written[at])
		}
		requireLikeItsOwnAddress(t, write.name+" sent again under a hidden issue", answer, sendToItsOwn(at))
		if stored, _ := before.written(t, rig.Database); len(stored) != 0 {
			t.Errorf("%s sent again under a hidden issue stores %q, want nothing", write.name, stored)
		}
	}
}

// TestAKeptNodeIsJudgedByItsParent gives the judge of a kept answer each form in which a node names
// the issue or the document that it stands under, and a request under an issue that its sender does
// not see.
func TestAKeptNodeIsJudgedByItsParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	open, hidden := testserver.SeedProject(t, rig, "OPN", "Open"), testserver.SeedProject(t, rig, "HID", "Hidden")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HID")
	reader := model.Viewer{Person: "reader@example.com", Open: true, AnyPrivate: true, Sees: []string{"OPN"}}
	judge := func(viewer model.Viewer, issue, stored string) string {
		request := &routing.Request{
			Raw: []byte(`{"issue":"` + issue + `"}`), Headers: http.Header{},
			Callers: routing.Callers{Admitted: func() (any, bool, error) { return model.Actor{}, false, nil }},
		}
		err := apinodes.JudgeKeptNodeForTest(core.WithHeldViewer(t.Context(), viewer), rig.Served.Server, request, []byte(stored))
		if refused, ok := errors.AsType[*apicode.Refused](err); ok {
			return refused.Code.Name()
		}
		if err != nil {
			t.Errorf("an answer %s is refused with %v, want a refusal with a code", stored, err)
		}
		return ""
	}
	noIssue, noDocument, unplaced := apicode.IssueNotFound.Name(), apicode.ArtifactNotFound.Name(), apicode.AnswerNotKept.Name()
	for _, row := range []struct{ name, issue, stored, want string }{
		{"an issue", open.Issue, `{"issue_key":"` + open.Issue + `"}`, ""},
		{"a hidden issue", open.Issue, `{"issue_key":"` + hidden.Issue + `"}`, noIssue},
		{"a hidden issue and a document that is seen", open.Issue, `{"issue_key":"` + hidden.Issue + `","document":{"artifact_id":"` + open.Document + `"}}`, noIssue},
		{"a document", open.Issue, `{"issue_key":null,"document":{"artifact_id":"` + open.Document + `"}}`, ""},
		{"a document that is seen, to a request under a hidden issue", hidden.Issue, `{"issue_key":null,"document":{"artifact_id":"` + open.Document + `"}}`, noIssue},
		{"a hidden document", open.Issue, `{"issue_key":null,"document":{"artifact_id":"` + hidden.Document + `"}}`, noDocument},
		{"a document by no id", open.Issue, `{"document":{"artifact_id":"notes"}}`, unplaced},
		{"neither", open.Issue, `{"id":"` + open.Issue + `"}`, unplaced},
		{"no JSON", open.Issue, `{`, unplaced},
	} {
		if got := judge(reader, row.issue, row.stored); got != row.want {
			t.Errorf("an answer that names %s is refused with %q, want %q", row.name, got, row.want)
		}
		if got := judge(*model.ServerViewer, row.issue, row.stored); got != "" {
			t.Errorf("an answer that names %s is refused with %q for a reader who sees every project, want it given", row.name, got)
		}
	}
}

// TestALensOnADeletedDocumentIsRepeatedAsItsOwnAddressRepeatsIt sends a lens twice at the one address
// and at its own, and deletes the document that it stands on in between: both answer the repeat alike,
// and neither writes again.
func TestALensOnADeletedDocumentIsRepeatedAsItsOwnAddressRepeatsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	document := apitest.EmptyDocument(t, rig.Handler, rig.Issue, "Notes kept.md")
	lens := nodeWrite{kind: nodes.KindLens, members: map[string]any{"on": "dispatch://" + rig.Issue + "/artifact/" + document.Slug, "lens_kind": "trade-off"}}
	path, body := lens.atItsOwnAddress(rig.Issue)
	send := func() (one, own *httptest.ResponseRecorder) {
		return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, nodesPath, lens.body(rig.Issue), "bob", "lens-on-a-document"),
			apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, body, "bob", "own-lens-on-a-document")
	}
	one, own := send()
	apitest.RequireTaken(t, "the lens at the one address", one, http.StatusCreated)
	apitest.RequireTaken(t, "the lens at its own address", own, http.StatusCreated)
	apitest.MarkDeleted(t, rig.Database, document.ID, 1)
	before := nodeRowsNow(t, rig.Database)
	one, own = send()
	requireLikeItsOwnAddress(t, "the lens sent again once its document is deleted", one, own)
	if apitest.Replayed(one) != apitest.Replayed(own) {
		t.Errorf("the repeat is replayed %t at the one address and %t at its own", apitest.Replayed(one), apitest.Replayed(own))
	}
	if stored, _ := before.written(t, rig.Database); len(stored) != 0 {
		t.Errorf("the repeats store %q, want nothing", stored)
	}
}

// TestANodeThatCannotBeReadBackIsNotStored fails the read that the answer is made of: nothing of the
// write stays, and the same request under its Idempotency-Key then writes the node once.
func TestANodeThatCannotBeReadBackIsNotStored(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	unread := &apitest.FailingStatement{Marker: "with ordinality finding (id, at)"}
	failing, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, rig.Database, unread)})
	for at, write := range nodeWritesUnder(nodeWriteIssue{key: rig.Issue, lens: lens.Address, check: rig.Check}) {
		send := func(handler http.Handler) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, handler, http.MethodPost, nodesPath, write.body(rig.Issue), "bob", fmt.Sprintf("node-unread-%d", at))
		}
		before := nodeRowsNow(t, rig.Database)
		if failed := send(failing); failed.Code != http.StatusInternalServerError || unread.Failed.Load() != int32(at+1) {
			t.Errorf("%s whose answer cannot be read: %d %s after %d failed reads, want 500 after %d", write.name, failed.Code, failed.Body.String(), unread.Failed.Load(), at+1)
		}
		if rows, events := before.written(t, rig.Database); len(rows) != 0 || events != 0 {
			t.Errorf("%s whose answer cannot be read stores %d events and %q, want nothing", write.name, events, rows)
		}
		apitest.RequireTaken(t, write.name+" sent again under its key", send(rig.Handler), http.StatusCreated)
		stored := write.kind
		if write.kind == nodes.KindFinding {
			stored = refs.BlockNodeKind
		}
		if count := apitest.CountRows(t, rig.Database, `select count(*) from graph_nodes where kind = $1 and not kind || '/' || id = any($2)`, stored, before.nodes); count != 1 {
			t.Errorf("%s sent again under its key is there %d times, want once", write.name, count)
		}
	}
}

// TestANodeWriteRefusesAQueryAndLeavesItsKeyFree sends the address a query that it does not take: a past time, a
// key that it does not declare, and three that do not decode. Each is refused and stores nothing, and the same
// Idempotency-Key then writes the node at the address without a query.
func TestANodeWriteRefusesAQueryAndLeavesItsKeyFree(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	lens := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	write := nodeWritesUnder(nodeWriteIssue{key: rig.Issue, lens: lens.Address, check: rig.Check})[0]
	const pastTime = "as_of=2026-01-02T03:04:05.123456789Z"
	for at, sent := range []struct{ query, code string }{
		{pastTime, apicode.QueryKeyUnknown.Name()},
		{"nonsense=1", apicode.QueryKeyUnknown.Name()},
		{pastTime + "%", apicode.InvalidInput.Name()},
		{"as_of=%zz", apicode.InvalidInput.Name()},
		{pastTime + ";x", apicode.InvalidInput.Name()},
	} {
		send := func(path string) *httptest.ResponseRecorder {
			return apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, write.body(rig.Issue), "bob", fmt.Sprintf("node-query-%d", at))
		}
		before := nodeRowsNow(t, rig.Database)
		refused := send(nodesPath + "?" + sent.query)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusBadRequest || refusal.Code != sent.code {
			t.Errorf("a node sent with the query %q: %d %s, want 400 %s", sent.query, refused.Code, refused.Body.String(), sent.code)
		}
		if rows, events := before.written(t, rig.Database); len(rows) != 0 || events != 0 {
			t.Errorf("a node sent with the query %q stores %d events and %q, want nothing", sent.query, events, rows)
		}
		written := send(nodesPath)
		if rows, _ := before.written(t, rig.Database); written.Code != http.StatusCreated || apitest.Replayed(written) || len(rows) == 0 {
			t.Errorf("the key of the query %q, sent without it: %d, replayed %t, %d rows, %s, want the node written", sent.query, written.Code, apitest.Replayed(written), len(rows), written.Body.String())
		}
	}
}

// TestAKeptNodeIsNotRepeatedToATokenOfAnotherProject repeats a job's write with a token of the same
// job, which shares the job's keys, for another project: the private project's node does not go to it,
// and an open project's goes as the kind's own address gives it.
func TestAKeptNodeIsNotRepeatedToATokenOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	for _, place := range []struct {
		project, other string
		closed         bool
	}{
		{apitest.PrivateTestProject, apitest.BrokerTestProject, true},
		{apitest.BrokerTestProject, apitest.PrivateTestProject, false},
	} {
		issue := seedNodeWriteIssue(t, rig, place.project, "The work of a job in "+place.project)
		job := func(project string) apitest.CredentialClass {
			return agentClass(t, rig, "the job for "+project+" on work of "+place.project, func(answer *ciphertoken.Introspection) {
				session := answer.Session
				*answer = apitest.LiveJobNamedToken(answer.Thumbprint)
				answer.Session, answer.Projects = session, []string{project}
			})
		}
		writer, other := job(place.project), job(place.other)
		for at, write := range nodeWritesUnder(issue) {
			send := func(class apitest.CredentialClass, address, path string, body map[string]any) *httptest.ResponseRecorder {
				request := class.Request(t, http.MethodPost, path, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("job-%s-%s-%d", address, place.project, at))
				return rig.Serve(request)
			}
			repeated := func(address, path string, body map[string]any) (written string, answer *httptest.ResponseRecorder) {
				first := send(writer, address, path, body)
				apitest.RequireTaken(t, write.name+" at "+path, first, http.StatusCreated)
				return apitest.DecodeBody[struct {
					Address string `json:"address"`
				}](t, first).Address, send(other, address, path, body)
			}
			what := write.name + " repeated by " + other.Name
			written, answer := repeated("one", nodesPath, write.body(issue.key))
			path, body := write.atItsOwnAddress(issue.key)
			_, own := repeated("own", path, body)
			requireLikeItsOwnAddress(t, what, answer, own)
			if !place.closed {
				continue
			}
			if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); answer.Code != http.StatusForbidden || refusal.Code != apicode.ProjectScope.Name() ||
				strings.Contains(answer.Body.String(), written) {
				t.Errorf("%s: %d %s, want 403 %s without %s", what, answer.Code, answer.Body.String(), apicode.ProjectScope.Name(), written)
			}
		}
	}
}
