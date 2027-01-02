//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type referenceRowsReader struct {
	name         string
	readsPrivate bool
	get          func(t *testing.T, target string) *httptest.ResponseRecorder
}

func referenceRowsPerson(handler http.Handler, login string, readsPrivate bool) referenceRowsReader {
	return referenceRowsReader{name: login, readsPrivate: readsPrivate, get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.ListRead(t, handler, target, apitest.ListReadOptions{Login: login, Trees: true})
	}}
}

func referenceRowsSession(t *testing.T, rig *testserver.BrokerTokenRig, name string, projects ...string) referenceRowsReader {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "a-session-token-that-reads-the-list-" + strings.Join(projects, "-")
	rig.Broker.Says(token, apitest.LiveJobPublicToken(caller.Jkt, projects...))
	return referenceRowsReader{name: name, readsPrivate: slices.Contains(projects, "PRIV"), get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodGet, target, token, nil)
		request.Header.Set(texttrees.Header, "1")
		return rig.Serve(request)
	}}
}

type referenceRowsEdge struct {
	raw  json.RawMessage
	Kind string `json:"kind"`
	Node struct {
		Kind     string            `json:"kind"`
		ID       string            `json:"id"`
		Ref      string            `json:"ref"`
		Document string            `json:"document"`
		IssueKey *string           `json:"issue_key"`
		Parent   *model.NodeParent `json:"parent"`
	} `json:"node"`
	Excerpt *struct {
		Text     string          `json:"text"`
		TextTree json.RawMessage `json:"text_tree"`
	} `json:"excerpt"`
}

func decodeReferenceRowsEdges(t *testing.T, raws []json.RawMessage) []referenceRowsEdge {
	t.Helper()
	edges := make([]referenceRowsEdge, len(raws))
	for index, raw := range raws {
		if err := json.Unmarshal(raw, &edges[index]); err != nil {
			t.Fatalf("decode edge %d %s: %v", index, raw, err)
		}
		edges[index].raw = raw
	}
	return edges
}

func (edge referenceRowsEdge) name() string {
	return edge.Kind + " " + edge.Node.Kind + "/" + edge.Node.ID
}

func (edge referenceRowsEdge) blockItem() (kind, id, ref string, ok bool) {
	parent := edge.Node.Parent
	if edge.Node.Kind == "block" && edge.Node.Document == "" && parent != nil &&
		(parent.Kind == "ask" || parent.Kind == "comment" || parent.Kind == "message") {
		return parent.Kind, parent.ID, parent.Ref, true
	}
	return "", "", "", false
}

func (edge referenceRowsEdge) source() string {
	if edge.Node.Document != "" {
		return edge.Node.Document
	}
	if _, _, ref, ok := edge.blockItem(); ok && ref != "" {
		return ref
	}
	if edge.Node.Ref != "" {
		return edge.Node.Ref
	}
	return edge.Node.Kind + ":" + edge.Node.ID
}

type referenceRowsSource struct {
	Key   string `json:"key"`
	Nodes int    `json:"nodes"`
	Rows  int    `json:"rows"`
}

type referenceRowsList struct {
	edges   []referenceRowsEdge
	sources []referenceRowsSource
}

func referenceRowsOracle(whole []referenceRowsEdge, issue, surface string, withheld func(referenceRowsEdge) bool) referenceRowsList {
	edgeKinds := apitest.ReferenceRowsEdgeKinds()
	var order []string
	groups := map[string][]referenceRowsEdge{}
	nodes := map[string]map[string]bool{}
	for _, edge := range whole {
		if !slices.Contains(edgeKinds, edge.Kind) || !slices.Contains(apitest.ReferenceRowsNodeKinds, edge.Node.Kind) || withheld(edge) {
			continue
		}
		if surface == "details" {
			item := edge.Node.Kind
			if kind, _, _, ok := edge.blockItem(); ok {
				item = kind
			}
			if (item == "ask" || item == "comment" || item == "message") && edge.Node.IssueKey != nil && *edge.Node.IssueKey == issue {
				continue
			}
		}
		key := edge.source()
		if _, held := groups[key]; !held {
			order = append(order, key)
			nodes[key] = map[string]bool{}
		}
		groups[key] = append(groups[key], edge)
		nodes[key][edge.Node.Kind+":"+edge.Node.ID] = true
	}
	var list referenceRowsList
	for _, key := range order {
		for _, edge := range groups[key] {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, referenceRowsSource{Key: key, Nodes: len(nodes[key]), Rows: len(groups[key])})
		}
	}
	return list
}

func referenceRowsWhole(t *testing.T, reader referenceRowsReader, reference string) (json.RawMessage, []referenceRowsEdge) {
	t.Helper()
	response := reader.get(t, "/api/v1/references?"+url.Values{"to": {reference}}.Encode())
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s as %s: status=%d body=%s", reference, reader.name, response.Code, response.Body.String())
	}
	whole := apitest.DecodeBody[struct {
		Node  json.RawMessage   `json:"node"`
		Edges []json.RawMessage `json:"edges"`
	}](t, response)
	return whole.Node, decodeReferenceRowsEdges(t, namedAsTheLaterRoutesNameThem(t, whole.Edges))
}

func namedAsTheLaterRoutesNameThem(t *testing.T, raws []json.RawMessage) []json.RawMessage {
	t.Helper()
	named := slices.Clone(raws)
	for index, edge := range decodeReferenceRowsEdges(t, raws) {
		for _, renamed := range blockwire.RenamedEdges {
			if edge.Kind == renamed.Old {
				named[index] = bytes.Replace(edge.raw, []byte(`"kind":"`+renamed.Old+`"`), []byte(`"kind":"`+renamed.New+`"`), 1)
			}
		}
	}
	return named
}

type referenceRowsPage struct {
	Node    json.RawMessage       `json:"node"`
	Sources []referenceRowsSource `json:"sources"`
	More    bool                  `json:"more"`
	Items   []json.RawMessage     `json:"items"`
	Total   json.RawMessage       `json:"total"`
	Limit   int                   `json:"limit"`
	Offset  int                   `json:"offset"`
}

func readReferenceRowsPages(t *testing.T, reader referenceRowsReader, query url.Values, limit int) []referenceRowsPage {
	t.Helper()
	size := limit
	if size == 0 {
		size = 20
	}
	var pages []referenceRowsPage
	for offset := 0; ; offset += size {
		paged := maps.Clone(query)
		paged.Set("offset", fmt.Sprint(offset))
		if limit != 0 {
			paged.Set("limit", fmt.Sprint(limit))
		}
		target := "/api/v2/reference-rows?" + paged.Encode()
		response := reader.get(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, reader.name, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[referenceRowsPage](t, response)
		if page.Limit != size || page.Offset != offset || string(page.Total) != "null" {
			t.Fatalf("GET %s answers limit %d, offset %d and total %s, want %d, %d and null", target, page.Limit, page.Offset, page.Total, size, offset)
		}
		pages = append(pages, page)
		if !page.More {
			return pages
		}
		if len(page.Items) != size {
			t.Fatalf("GET %s holds %d rows of %d and says more follow", target, len(page.Items), size)
		}
		if offset > 1000 {
			t.Fatalf("the pages of %s ran past %d rows", target, offset)
		}
	}
}

func requireReferenceRowsPages(t *testing.T, pages []referenceRowsPage, node json.RawMessage, want referenceRowsList, size int) []referenceRowsEdge {
	t.Helper()
	var joined []referenceRowsEdge
	for index, page := range pages {
		if !bytes.Equal(page.Node, node) {
			t.Errorf("page %d answers the node %s, the whole read %s", index, page.Node, node)
		}
		rows := decodeReferenceRowsEdges(t, page.Items)
		var sources []referenceRowsSource
		for at := range rows {
			place := len(joined) + at
			if place < len(want.sources) && !slices.Contains(sources, want.sources[place]) {
				sources = append(sources, want.sources[place])
			}
		}
		if !slices.Equal(page.Sources, sources) {
			t.Errorf("page %d names the sources %v; its rows are of %v", index, page.Sources, sources)
		}
		joined = append(joined, rows...)
	}
	if len(joined) != len(want.edges) {
		t.Fatalf("the pages joined hold %d rows\n  %s\nthe whole read's list holds %d\n  %s",
			len(joined), referenceRowsNames(joined), len(want.edges), referenceRowsNames(want.edges))
	}
	for index := range joined {
		if !bytes.Equal(joined[index].raw, want.edges[index].raw) {
			t.Errorf("row %d of the pages joined is\n  %s\nthe whole read's row %d is\n  %s", index, joined[index].raw, index, want.edges[index].raw)
		}
	}
	if len(want.edges) > 0 && len(pages) != (len(want.edges)+size-1)/size {
		t.Errorf("the list of %d rows took %d pages of %d", len(want.edges), len(pages), size)
	}
	return joined
}

func referenceRowsNames(edges []referenceRowsEdge) string {
	named := make([]string, len(edges))
	for index, edge := range edges {
		named[index] = edge.name()
	}
	return strings.Join(named, ", ")
}

func requireReferenceRowsRefused(t *testing.T, reader referenceRowsReader, target string, status int, code string) {
	t.Helper()
	for _, route := range referenceRowsRoutes {
		response := reader.get(t, route+"?"+apitest.ReferenceRowsQuery(target, "header").Encode())
		if got, _ := testserver.RefusalOf(t, response); response.Code != status || got != code {
			t.Errorf("GET %s naming %q as %s: status=%d body=%s, want %d %s", route, target, reader.name, response.Code, response.Body.String(), status, code)
		}
	}
}

// The two routes, read over HTTP as two persons and two sessions the broker proved, with the
// page's kinds, at offsets 0, 20, 40 and on to the end of each surface's list, join to the
// surface's rows of the reader's own GET /api/v1/references answer with Dispatch-Trees: 1, less
// the rows whose source is in the private project PRIV for a reader who may not read it, every
// byte of each row, its excerpt and its trees included; each page names the sources its rows are
// of, says that a row follows it on every page but the last, and answers the whole read's node;
// the pages of 40 read the same; and the count is the rows the pages hold. A session whose list
// names PRIV reads the rows alice, who owns PRIV, reads, and a session whose list names no private
// project the rows bob, who may not read PRIV, reads.
// An issue of PRIV is 404 NOT_FOUND to a reader who may not read PRIV, as an issue that does not
// exist is to every reader, and the page answers it so having sent none of its statements over
// the links into the issue (pageStatement); each route answers it 200 to a reader of PRIV. A target
// that is no issue is 400 INVALID_REFERENCE.
//
// The seed is one issue cited, oldest first, by a document of 25 blocks, ten comments of another
// issue, five blocks of a second document and a third document between them, the third's blocks
// left unindexed so that the document itself is listed with the excerpt its index stored, which
// calls a footnote, a comment of an issue of PRIV among the ten, an issue of PRIV that is a child
// of it, three children of ACME, an issue it blocks, the issue's own two comments, ask and
// message, which the new page leaves out, and two messages and an ask of the other issue; the
// issue's spec is attached to it. PRIV is made private, owned by alice, once its issue and comment
// are written.
func TestReferencedByRouteAnswersEachSurfacesPages(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: counter})
	handler := rig.Handler
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	apitest.CreateReferenceAPIProject(t, handler, "PRIV")
	issue := apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue every link points at", "spec": "# Spec\n\nThe work.\n"}, "alice").Key
	reference := "dispatch://" + issue
	other := apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": "Work beside it"}, "alice").Key
	privateIssue := apitest.CreateIssue(t, handler, map[string]any{"project": "PRIV", "title": "Private work"}, "alice").Key

	paragraphs := func(name string, count int) string {
		var markdown strings.Builder
		markdown.WriteString("# " + name + "\n")
		for index := range count {
			fmt.Fprintf(&markdown, "\nPart %d of %s rests on %s.\n", index+1, name, reference)
		}
		return markdown.String()
	}
	design := testserver.CreateProjectDocument(t, handler, "ACME", "Design notes", paragraphs("Design notes", 25))
	var privateComment model.Comment
	for index := range 10 {
		apitest.CreateReferenceAPIComment(t, handler, other, fmt.Sprintf("Comment %d waits on %s.", index+1, reference))
		switch index {
		case 3:
			old := testserver.CreateProjectDocument(t, handler, "ACME", "Old notes",
				"# Old notes\n\nThe first draft named "+reference+" alone.[^draft]\n\n[^draft]: The draft predates the block index.\n")
			apitest.SeedExec(t, rig.Database, "leave the old notes' blocks unindexed", `delete from block_refs where artifact_id = $1`, old.ID)
		case 5:
			privateComment = apitest.CreateReferenceAPIComment(t, handler, privateIssue, "The private work rests on "+reference+".")
		case 6:
			testserver.CreateProjectDocument(t, handler, "ACME", "Second notes", paragraphs("Second notes", 5))
		}
	}
	privateChild := apitest.CreateIssue(t, handler, map[string]any{"project": "PRIV", "title": "Private child", "parent": issue}, "alice").Key
	for index := range 3 {
		apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": fmt.Sprintf("Child %d", index+1), "parent": issue}, "alice")
	}
	apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": "Waits on it", "needs": []string{issue}}, "alice")
	own := apitest.CreateReferenceAPIComment(t, handler, issue, "This issue, "+reference+", holds the plan.")
	apitest.CreateReferenceAPIComment(t, handler, issue, "And "+reference+" holds the risk.")
	apitest.CreateReferenceAPIAsk(t, handler, issue, "Should "+reference+" land first?")
	apitest.CreateSessionIssueMessage(t, handler, issue, "Decided in "+reference+".")
	apitest.CreateSessionIssueMessage(t, handler, other, "Blocked on "+reference+".")
	apitest.CreateSessionIssueMessage(t, handler, other, "Still blocked on "+reference+".")
	apitest.CreateReferenceAPIAsk(t, handler, other, "Does "+reference+" need a review?")
	statusComment := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a generated status comment that names "+privateIssue,
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, jsonb_build_object('kind', 'system', 'id', $3::text), $4)`,
		statusComment, other, contracts.DispatchStatusCommentActor,
		"Dispatch moved this issue because of its children.\n- "+privateIssue+" moved from `todo` to `done`\n\nIt rests on "+reference+".")
	apitest.SeedExec(t, rig.Database, "the status comment's mention of "+issue,
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`, statusComment, issue)
	apitest.SeedExec(t, rig.Database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)

	ofPrivateChild := func(edge referenceRowsEdge) bool { return edge.Node.Kind == "issue" && edge.Node.ID == privateChild }
	ofPrivateComment := func(edge referenceRowsEdge) bool {
		_, id, _, ok := edge.blockItem()
		return ok && id == privateComment.ID
	}
	alice, bob := referenceRowsPerson(handler, "alice", true), referenceRowsPerson(handler, "bob", false)
	listsPrivate := referenceRowsSession(t, rig, "a session whose list names PRIV", "PRIV")
	listsNone := referenceRowsSession(t, rig, "a session whose list names no private project")
	joined := map[string][]referenceRowsEdge{}
	for _, reader := range []referenceRowsReader{alice, bob, listsPrivate, listsNone} {
		node, whole := referenceRowsWhole(t, reader, reference)
		if !slices.ContainsFunc(whole, func(edge referenceRowsEdge) bool {
			return edge.Kind == "mentions" && edge.Node.Kind == "artifact" && edge.Excerpt != nil && strings.Contains(edge.Excerpt.Text, "[^draft]")
		}) {
			t.Fatalf("the whole read as %s lists no document's own mention with the excerpt its index stored", reader.name)
		}
		if at := slices.IndexFunc(whole, func(edge referenceRowsEdge) bool { return edge.Node.Kind == "comment" && edge.Node.ID == statusComment }); at < 0 ||
			bytes.Contains(whole[at].raw, []byte(privateIssue)) != reader.readsPrivate {
			t.Fatalf("the whole read as %s lists no row of the status comment that names %s only to a reader of PRIV", reader.name, privateIssue)
		}
		withheld := func(edge referenceRowsEdge) bool {
			return !reader.readsPrivate && (ofPrivateChild(edge) || ofPrivateComment(edge))
		}
		for _, surface := range []string{"header", "details"} {
			t.Run(reader.name+"/"+surface, func(t *testing.T) {
				want := referenceRowsOracle(whole, issue, surface, withheld)
				if len(want.edges) <= 40 {
					t.Fatalf("the seed lists %d rows on %s, want more than 40, so a page at 40 holds some", len(want.edges), surface)
				}
				if reader.readsPrivate {
					for _, private := range []func(referenceRowsEdge) bool{ofPrivateChild, ofPrivateComment} {
						if !slices.ContainsFunc(want.edges, private) {
							t.Fatalf("%s reads PRIV, and the list holds no row of one of its two sources: %s", reader.name, referenceRowsNames(want.edges))
						}
					}
				}
				query := apitest.ReferenceRowsQuery(reference, surface)
				pages := readReferenceRowsPages(t, reader, query, 0)
				joined[reader.name+"/"+surface] = requireReferenceRowsPages(t, pages, node, want, 20)

				byForty := readReferenceRowsPages(t, reader, query, 40)
				requireReferenceRowsPages(t, byForty, node, want, 40)

				target := "/api/v2/reference-row-count?" + query.Encode()
				response := reader.get(t, target)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s", target, reader.name, response.Code, response.Body.String())
				}
				if count := apitest.DecodeBody[struct {
					Count *int `json:"count"`
				}](t, response).Count; count == nil || *count != len(want.edges) {
					t.Errorf("GET %s as %s answers %s; the pages hold %d rows", target, reader.name, response.Body.String(), len(want.edges))
				}
			})
		}
	}
	for _, surface := range []string{"header", "details"} {
		for _, pair := range []struct {
			session, person referenceRowsReader
		}{{listsPrivate, alice}, {listsNone, bob}} {
			if got, want := referenceRowsNames(joined[pair.session.name+"/"+surface]), referenceRowsNames(joined[pair.person.name+"/"+surface]); got != want {
				t.Errorf("%s reads the %s rows\n  %s\nand %s reads\n  %s", pair.session.name, surface, got, pair.person.name, want)
			}
		}
	}

	t.Run("an issue the reader may not read", func(t *testing.T) {
		for _, reader := range []referenceRowsReader{bob, listsNone} {
			requireReferenceRowsRefused(t, reader, "dispatch://"+privateIssue, http.StatusNotFound, "NOT_FOUND")
		}
		counter.Take()
		refused := "/api/v2/reference-rows?" + apitest.ReferenceRowsQuery("dispatch://"+privateIssue, "header").Encode()
		response := testserver.ListRead(t, handler, refused, apitest.ListReadOptions{Login: "bob", Trees: true, Counted: true})
		statements := counter.Take()
		if response.Code != http.StatusNotFound {
			t.Errorf("GET %s as bob, who may not read PRIV: status=%d body=%s, want 404", refused, response.Code, response.Body.String())
		}
		pageStatement := func(sql string) bool {
			return strings.HasPrefix(sql, "select kind, from_kind, from_id, ref_key from (") || strings.HasPrefix(sql, "select "+refs.EdgesTag)
		}
		if walked := slices.IndexFunc(statements, pageStatement); walked >= 0 {
			t.Errorf("GET %s as bob, who may not read PRIV, sent %.120q, a statement of the page over the links into the issue, before its 404",
				refused, statements[walked])
		}
		for _, reader := range []referenceRowsReader{alice, listsPrivate} {
			for _, route := range referenceRowsRoutes {
				if response := reader.get(t, route+"?"+apitest.ReferenceRowsQuery("dispatch://"+privateIssue, "header").Encode()); response.Code != http.StatusOK {
					t.Errorf("GET %s of %s as %s, who reads PRIV: status=%d body=%s, want 200", route, privateIssue, reader.name, response.Code, response.Body.String())
				}
			}
		}
		for _, reader := range []referenceRowsReader{alice, bob, listsPrivate, listsNone} {
			requireReferenceRowsRefused(t, reader, "dispatch://ACME-404", http.StatusNotFound, "NOT_FOUND")
		}
	})

	t.Run("a target that is no issue", func(t *testing.T) {
		for _, target := range []string{"dispatch://ACME/artifact/" + design.Slug, "dispatch://" + issue + "/comment/" + own.ID, "no reference"} {
			requireReferenceRowsRefused(t, alice, target, http.StatusBadRequest, "INVALID_REFERENCE")
		}
	})
}

// The pages joined give each excerpt the footnote tree the whole read gives it: footnotes to the
// excerpts of the first 16 documents, in the whole read's order, among the excerpts cut from a
// document's block that call one (ReadGraphFootnotes, FootnoteDocumentsMax), so each page reads the
// definitions of those of the 16 documents its rows cut from and no other. The seed is 20 documents
// whose block cites the issue in a sentence that calls a footnote the document defines outside the
// block, written one after the other, a comment of another issue that cites the issue after each,
// and a child issue after every third. The whole read lists them newest first, so the 16 are the
// last 16 documents written, whose excerpts' trees hold the call as a footnote_reference, and the
// first 4 written keep the tree of their stored text alone, which reads the call as text.
func TestReferencedByPagesGiveFootnotesToTheExcerptsTheWholeReadGivesThem(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	issue := apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue the notes cite"}, "alice").Key
	reference := "dispatch://" + issue
	other := apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": "Work beside it"}, "alice").Key
	const documents = 20
	var refs []string
	for index := range documents {
		name := fmt.Sprintf("Footnoted %d", index)
		markdown := fmt.Sprintf("# %s\n\nThe plan of %s rests on a note.[^n%d]\n\n[^n%d]: The note of document %d.\n", name, reference, index, index, index)
		refs = append(refs, "dispatch://ACME/artifact/"+testserver.CreateProjectDocument(t, handler, "ACME", name, markdown).Slug)
		apitest.CreateReferenceAPIComment(t, handler, other, fmt.Sprintf("Comment %d waits on %s.", index, reference))
		if index%3 == 2 {
			apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": fmt.Sprintf("Child %d", index), "parent": issue}, "alice")
		}
	}
	reader := referenceRowsPerson(handler, "alice", true)
	node, whole := referenceRowsWhole(t, reader, reference)
	for _, surface := range []string{"header", "details"} {
		want := referenceRowsOracle(whole, issue, surface, func(referenceRowsEdge) bool { return false })
		for _, size := range []int{7, 20} {
			t.Run(fmt.Sprintf("%s/%d", surface, size), func(t *testing.T) {
				pages := readReferenceRowsPages(t, reader, apitest.ReferenceRowsQuery(reference, surface), size)
				joined := requireReferenceRowsPages(t, pages, node, want, size)
				for index, document := range refs {
					at := slices.IndexFunc(joined, func(edge referenceRowsEdge) bool { return edge.Node.Document == document })
					if at < 0 {
						t.Fatalf("the pages hold no row of %s", document)
					}
					excerpt := joined[at].Excerpt
					if excerpt == nil || !strings.Contains(excerpt.Text, fmt.Sprintf("[^n%d]", index)) {
						t.Fatalf("the row of %s carries the excerpt %+v, want its sentence that calls its note", document, excerpt)
					}
					noted := bytes.Contains(excerpt.TextTree, []byte(`"footnote_reference"`))
					if want := index >= documents-graphkit.FootnoteDocumentsMax; noted != want {
						t.Errorf("the excerpt of %s, written %d of %d, draws its call as a footnote: %v, want %v: %s",
							document, index+1, documents, noted, want, excerpt.TextTree)
					}
				}
			})
		}
	}
}

func referenceRowsParentFixture(t *testing.T, options testserver.TestServerOptions) (http.Handler, *store.Store, core.Deps, string) {
	t.Helper()
	options.Settle = time.Hour
	handler, database, deps := testserver.NewTestServer(t, options)
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	apitest.CreateReferenceAPIProject(t, handler, "PRIV")
	for _, project := range []string{"ACME", "PRIV"} {
		for index := range 2 {
			apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Issue %d of %s", index+1, project)}, "alice")
		}
	}
	apitest.SeedExec(t, database, "each ACME issue's parent in PRIV", `update issues set parent_key = 'PRIV-' || number where project_key = 'ACME'`)
	for index := 3; index <= 4; index++ {
		apitest.CreateIssue(t, handler, map[string]any{"project": "ACME", "title": fmt.Sprintf("Issue %d of ACME", index)}, "alice")
	}
	apitest.SeedExec(t, database, "ACME-3's parent ACME-4", `update issues set parent_key = 'ACME-4' where key = 'ACME-3'`)
	apitest.SeedExec(t, database, "ACME-2's and ACME-3's mentions of ACME-1",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values
			('issue', 'ACME-2', 'issue', 'ACME-1', 'mentions', now()), ('issue', 'ACME-3', 'issue', 'ACME-1', 'mentions', now())`)
	apitest.SeedExec(t, database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	apitest.SeedExec(t, database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, "carol@example.com")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "ACME", access.PrincipalPerson, "carol@example.com", model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("name carol on ACME's access list: %v", err)
	}
	return handler, database, deps, "dispatch://ACME-1"
}

// A page names no issue its reader may not read: the listed issue's parent and a citing issue's
// parent, both in PRIV, are answered to alice, who reads PRIV, and to neither bob, an open member
// who does not, nor carol, a restricted member on ACME alone, while ACME-4, a citing issue's parent
// in ACME, is answered to each of them; and no node of the page names PRIV-1 or PRIV-2 as a parent
// or as the issue it belongs to for a reader who may not read PRIV.
func TestReferencedByRouteNamesNoIssueItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	handler, _, _, reference := referenceRowsParentFixture(t, testserver.TestServerOptions{})
	unread := []string{"PRIV-1", "PRIV-2"}
	for _, reader := range []struct {
		login   string
		parents map[string]string
	}{
		{"alice", map[string]string{"ACME-1": "PRIV-1", "ACME-2": "PRIV-2", "ACME-3": "ACME-4"}},
		{"bob", map[string]string{"ACME-3": "ACME-4"}},
		{"carol@example.com", map[string]string{"ACME-3": "ACME-4"}},
	} {
		read := referenceRowsPerson(handler, reader.login, false)
		for _, surface := range []string{"header", "details"} {
			pages := readReferenceRowsPages(t, read, apitest.ReferenceRowsQuery(reference, surface), 0)
			if len(pages) != 1 {
				t.Fatalf("%s's %s list took %d pages, want 1", reader.login, surface, len(pages))
			}
			parents := map[string]string{}
			node := apitest.DecodeAnswer[struct {
				ID       string  `json:"id"`
				IssueKey *string `json:"issue_key"`
				Parent   *struct {
					ID string `json:"id"`
				} `json:"parent"`
			}](t, pages[0].Node)
			named := []string{node.ID}
			if node.IssueKey != nil {
				named = append(named, *node.IssueKey)
			}
			if node.Parent != nil {
				parents[node.ID] = node.Parent.ID
			}
			for _, edge := range decodeReferenceRowsEdges(t, pages[0].Items) {
				if edge.Node.IssueKey != nil {
					named = append(named, *edge.Node.IssueKey)
				}
				if edge.Node.Parent == nil || edge.Node.Parent.Kind != "issue" {
					continue
				}
				named = append(named, edge.Node.Parent.ID)
				if edge.Node.Kind == "issue" {
					parents[edge.Node.ID] = edge.Node.Parent.ID
				}
			}
			for parent := range maps.Values(parents) {
				named = slices.DeleteFunc(named, func(key string) bool { return key == parent })
			}
			if !maps.Equal(parents, reader.parents) {
				t.Errorf("%s's %s page names the issues' parents %v, want %v", reader.login, surface, parents, reader.parents)
			}
			if reader.login == "alice" {
				continue
			}
			if named := slices.DeleteFunc(named, func(key string) bool { return !slices.Contains(unread, key) }); len(named) > 0 {
				t.Errorf("%s's %s page names %v, which it may not read", reader.login, surface, named)
			}
		}
	}
}

// A source in PRIV that cites ACME-1 adds one to the count of alice, who reads PRIV, on each
// surface, and nothing to the count of bob, an open member who does not, nor of
// carol, a restricted member on ACME alone; and an issue of PRIV is 404 NOT_FOUND to carol on both
// routes, as an issue that does not exist is, and 200 to alice. A constraint and a lens that alice
// stands under ACME-1 and reserves for herself add one each to her count alone: the routes give
// either the issue's own project, so its author's reservation is all that can hide one here.
func TestReferencedByCountLeavesOutASourceItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	handler, database, _, reference := referenceRowsParentFixture(t, testserver.TestServerOptions{})
	const carol = "carol@example.com"
	var targets []string
	for _, surface := range []string{"header", "details"} {
		targets = append(targets, "/api/v2/reference-row-count?"+apitest.ReferenceRowsQuery(reference, surface).Encode())
	}
	count := func(login, target string) int {
		t.Helper()
		response := referenceRowsPerson(handler, login, false).get(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[struct {
			Count *int `json:"count"`
		}](t, response)
		if answer.Count == nil {
			t.Fatalf("GET %s as %s answers no count: %s", target, login, response.Body.String())
		}
		return *answer.Count
	}
	readers := []struct {
		login string
		grows int
	}{{"alice", 1}, {"bob", 0}, {carol, 0}}
	before := map[string]int{}
	for _, reader := range readers {
		for _, target := range targets {
			read := count(reader.login, target)
			if read < 2 {
				t.Fatalf("GET %s as %s counts %d before the source in PRIV, want ACME-2 and ACME-3 among them", target, reader.login, read)
			}
			before[reader.login+" "+target] = read
		}
	}
	source := apitest.CreateIssue(t, handler, map[string]any{"project": "PRIV", "title": "A source of ACME-1 in PRIV"}, "alice").Key
	apitest.SeedExec(t, database, source+"'s mention of ACME-1",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ('issue', $1, 'issue', 'ACME-1', 'mentions', now())`, source)
	for _, reader := range readers {
		for _, target := range targets {
			counted := before[reader.login+" "+target]
			if got, want := count(reader.login, target), counted+reader.grows; got != want {
				t.Errorf("GET %s as %s counts %d once %s, an issue of PRIV, cites ACME-1, and %d before, want %d", target, reader.login, got, source, counted, want)
			}
		}
	}
	for at, reserved := range []struct {
		path string
		body map[string]any
	}{
		{"constraints", map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2", "visibility": "author"}},
		{"lenses", map[string]any{"on": reference, "kind": "trade-off", "verdict": "The build fits in the window.", "visibility": "author"}},
	} {
		if written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/ACME-1/"+reserved.path, reserved.body, "alice"); written.Code != http.StatusCreated {
			t.Fatalf("reserve one of ACME-1's %s: status=%d body=%s", reserved.path, written.Code, written.Body.String())
		}
		for _, reader := range readers {
			for _, target := range targets {
				want := before[reader.login+" "+target] + reader.grows*(at+2)
				if got := count(reader.login, target); got != want {
					t.Errorf("GET %s as %s counts %d once alice reserves one of ACME-1's %s, want %d", target, reader.login, got, reserved.path, want)
				}
			}
		}
	}
	for _, reader := range readers {
		for _, surface := range []string{"header", "details"} {
			query, rows := apitest.ReferenceRowsQuery(reference, surface), 0
			for _, page := range readReferenceRowsPages(t, referenceRowsPerson(handler, reader.login, false), query, 0) {
				rows += len(page.Items)
			}
			if counted := count(reader.login, "/api/v2/reference-row-count?"+query.Encode()); rows != counted {
				t.Errorf("the %s pages hold %d rows for %s, whose count is %d", surface, rows, reader.login, counted)
			}
		}
	}
	requireReferenceRowsRefused(t, referenceRowsPerson(handler, carol, false), "dispatch://PRIV-1", http.StatusNotFound, "NOT_FOUND")
	for _, route := range referenceRowsRoutes {
		target := route + "?" + apitest.ReferenceRowsQuery("dispatch://PRIV-1", "header").Encode()
		if response := referenceRowsPerson(handler, "alice", true).get(t, target); response.Code != http.StatusOK {
			t.Errorf("control: GET %s as alice, who owns PRIV: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
	}
}

// The page and the count hold their rows to the grants of the snapshot they read their reader's
// viewer in: erin, whom PRIV's access list names, is taken off it once the route has read her viewer
// and before it reads any row, and an issue of PRIV that cites the asked issue is written then, both
// committed on another connection. Each route answers her as it answers her before that change or
// as it answers her after it: of ACME-1 never the new issue under the grant she lost, and of PRIV-1,
// which that grant alone lets her read, the whole list or the refusal and never the issue without
// its rows. The answer alice, who owns PRIV, reads on the same route changes with it, the control
// that the issue is a row there.
func TestReferencedByRoutesHoldTheirRowsToTheGrantsOfTheirOwnSnapshot(t *testing.T) {
	t.Parallel()
	const erin = "erin@example.com"
	for _, asked := range []struct {
		issue string
		after int
	}{{"ACME-1", http.StatusOK}, {"PRIV-1", http.StatusNotFound}} {
		for _, route := range referenceRowsRoutes {
			t.Run(asked.issue+" "+strings.TrimPrefix(route, "/api/"), func(t *testing.T) {
				t.Parallel()
				var armed, ran atomic.Bool
				var act func()
				afterViewer := func() {
					if armed.CompareAndSwap(true, false) {
						act()
						ran.Store(true)
					}
				}
				handler, database, deps, _ := referenceRowsParentFixture(t, testserver.TestServerOptions{GraphTestOptions: testserver.GraphTestOptions{AfterReferencesViewer: afterViewer}})
				testserver.SeedMember(t, database, deps, erin, "full", "PRIV")
				cite := func(source string) {
					t.Helper()
					apitest.SeedExec(t, database, source+"'s mention of "+asked.issue,
						`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ('issue', $1, 'issue', $2, 'mentions', now())`, source, asked.issue)
				}
				cite("PRIV-2")
				target := route + "?" + apitest.ReferenceRowsQuery("dispatch://"+asked.issue, "header").Encode()
				type answer struct {
					status int
					body   string
				}
				read := func(login string, want ...int) answer {
					t.Helper()
					response := referenceRowsPerson(handler, login, false).get(t, target)
					if !slices.Contains(want, response.Code) {
						t.Fatalf("GET %s as %s: status=%d body=%s, want one of %v", target, login, response.Code, response.Body.String(), want)
					}
					return answer{response.Code, response.Body.String()}
				}
				before, ownerBefore := read(erin, http.StatusOK), read("alice", http.StatusOK)
				var source string
				act = func() {
					apitest.AccessWrite(t, database, "take erin off PRIV's access list", func(tx pgx.Tx) error {
						_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "PRIV", access.PrincipalPerson, erin, model.Actor{Kind: "user", ID: "alice"})
						return err
					})
					source = apitest.CreateIssue(t, handler, map[string]any{"project": "PRIV", "title": "Written once the viewer was read"}, "alice").Key
					cite(source)
				}
				armed.Store(true)
				during := read(erin, http.StatusOK, asked.after)
				if !ran.Load() {
					t.Fatalf("GET %s as %s ran nothing once it had read her viewer, so nothing was taken from her: %v", target, erin, during)
				}
				after := read(erin, asked.after)
				if during != before && during != after {
					t.Errorf("GET %s as %s, who lost PRIV and gained %s once the route had read her viewer, answers\n  %v\nher answer before that is\n  %v\nand after it\n  %v",
						target, erin, source, during, before, after)
				}
				if owner := read("alice", http.StatusOK); owner == ownerBefore {
					t.Fatalf("control: GET %s as alice, who owns PRIV, answers %v both before and after %s cites %s", target, owner, source, asked.issue)
				}
			})
		}
	}
}

func TestReferencedByListsNoLinkOfTheConversationTree(t *testing.T) {
	t.Parallel()
	const placed = 40
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "ACME")
	cited := createUnderIssue(t, handler, "ACME", "Cited and discussed")
	other := createUnderIssue(t, handler, "ACME", "Beside it")
	quiet := createUnderIssue(t, handler, "ACME", "Discussed alone")
	cite := func(name string) {
		for at := range 6 {
			postUnderComment(t, handler, other, "alice", map[string]any{"body": fmt.Sprintf("%s %d waits on dispatch://%s.", name, at, cited)})
		}
	}
	discuss := func(issue string) {
		under, first := "dispatch://"+issue, ""
		for at := range placed {
			id := postUnderComment(t, handler, issue, "alice", map[string]any{"body": fmt.Sprintf("Thought %d.", at), "under": under})
			if at == 0 {
				first = under + "/comment/" + id
			}
		}
		postUnderComment(t, handler, issue, "alice", map[string]any{"body": "A reply under the first.", "under": first})
		postUnderComment(t, handler, issue, "alice", map[string]any{"body": "A response to the first.", "responds_to": first})
		asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
			map[string]any{"question": "Which one?", "under": under, "actor": apitest.SessionActor()}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("place an ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
	}
	cite("Early")
	discuss(cited)
	postUnderComment(t, handler, cited, "alice", map[string]any{"body": "Placed here, and it names dispatch://" + cited + ".", "under": "dispatch://" + cited})
	cite("Late")
	discuss(quiet)

	reader := referenceRowsPerson(handler, "alice", true)
	for _, listed := range []struct {
		issue string
		rows  map[string]int
	}{
		{cited, map[string]int{"header": 14, "details": 13}},
		{quiet, map[string]int{"header": 1, "details": 1}},
	} {
		issue := listed.issue
		var comments, asks int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where from_kind = 'comment'), count(*) filter (where from_kind = 'ask')
			from graph_tuples where to_kind = 'issue' and to_id = $1 and kind = 'part_of' and asserted`, issue).Scan(&comments, &asks); err != nil {
			t.Fatal(err)
		}
		if comments < placed || asks < 1 {
			t.Fatalf("%s holds %d placed comments and %d placed asks, so the case proves nothing", issue, comments, asks)
		}
		node, whole := referenceRowsWhole(t, reader, "dispatch://"+issue)
		for _, surface := range []string{"header", "details"} {
			want := referenceRowsOracle(whole, issue, surface, func(referenceRowsEdge) bool { return false })
			if len(want.edges) != listed.rows[surface] {
				t.Fatalf("the whole read lists %d links of %s on %s, want %d: its spec, each comment that names it, and none that only stands under it",
					len(want.edges), issue, surface, listed.rows[surface])
			}
			query := apitest.ReferenceRowsQuery("dispatch://"+issue, surface)
			counted := reader.get(t, "/api/v2/reference-row-count?"+query.Encode())
			if counted.Code != http.StatusOK {
				t.Fatalf("count %s on %s: %d %s", issue, surface, counted.Code, counted.Body.String())
			}
			if count := apitest.DecodeBody[struct {
				Count int `json:"count"`
			}](t, counted).Count; count != len(want.edges) {
				t.Errorf("%s on %s counts %d links, want the %d of the whole read", issue, surface, count, len(want.edges))
			}
			for _, size := range []int{5, 20} {
				requireReferenceRowsPages(t, readReferenceRowsPages(t, reader, query, size), node, want, size)
			}
		}
	}
}
