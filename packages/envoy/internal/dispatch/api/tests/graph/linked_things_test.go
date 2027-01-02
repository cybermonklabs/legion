//go:build testhooks

package graph_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type linkedThings struct {
	To    *model.GraphNode `json:"to"`
	From  *model.GraphNode `json:"from"`
	Items []linkedThing    `json:"items"`
	Total *int             `json:"total"`
	Next  *string          `json:"next"`
}

type linkedThing struct {
	Node  model.GraphNode `json:"node"`
	Name  string          `json:"name"`
	Links []linkOfThing   `json:"links"`
}

type linkOfThing struct {
	Kind           string              `json:"kind"`
	Node           model.GraphNode     `json:"node"`
	At             *model.GraphNode    `json:"at"`
	Excerpt        *model.GraphExcerpt `json:"excerpt"`
	CreatedAt      time.Time           `json:"created_at"`
	CreatedVersion int                 `json:"created_version"`
	SourceSeq      *int64              `json:"source_seq"`
}

func (link linkOfThing) String() string {
	at, words := "", ""
	if link.At != nil {
		at = " at " + link.At.BlockID
	}
	if link.Excerpt != nil {
		words = fmt.Sprintf(" %q", link.Excerpt.Text)
	}
	if link.Node.BlockID == "" {
		return link.Kind + " " + link.Node.Kind + at + words
	}
	return link.Kind + " " + link.Node.BlockID + " of " + link.Node.Parent.Kind + "/" + link.Node.Parent.ID + at + words
}

func (read linkedThings) lines() []string {
	lines := []string{}
	for _, item := range read.Items {
		lines = append(lines, item.Node.Kind+"/"+item.Node.ID+" "+item.Name)
		for _, link := range item.Links {
			lines = append(lines, "  "+link.String())
		}
	}
	return lines
}

func (read linkedThings) things() []string {
	things := []string{}
	for _, item := range read.Items {
		things = append(things, item.Node.Kind+"/"+item.Node.ID)
	}
	return things
}

func readLinkedThings(t *testing.T, handler http.Handler, query url.Values) linkedThings {
	t.Helper()
	return readLinkedPage(t, handler, "/api/v2/references?"+query.Encode())
}

func readLinkedPage(t *testing.T, handler http.Handler, target string) linkedThings {
	t.Helper()
	return apitest.DecodeBody[linkedThings](t, apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
}

func linkedPages(t *testing.T, handler http.Handler, query url.Values, most int) [][]string {
	t.Helper()
	target := "/api/v2/references?" + query.Encode()
	var pages [][]string
	for range most {
		page := readLinkedPage(t, handler, target)
		pages = append(pages, page.things())
		if page.Next == nil {
			return pages
		}
		target = *page.Next
	}
	t.Fatalf("%s: %d pages, and another follows: %v", query.Encode(), most, pages)
	return nil
}

func requireLines(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func madeOn(t *testing.T, database *store.Store, table, id string, day int) {
	t.Helper()
	apitest.SeedExec(t, database, "date "+table+" "+id, `update `+table+` set created_at = $2 where id = $1`, id, time.Date(2026, time.March, day, 9, 0, 0, 0, time.UTC))
}

type citedSpec struct {
	handler          http.Handler
	database         *store.Store
	ref, id          string
	rollout          model.Artifact
	comment          model.Comment
	citing           string
	shipFrom, wholly string
	ship, whole      string
}

func newCitedSpec(t *testing.T, options testserver.TestServerOptions) citedSpec {
	t.Helper()
	options.Settle = time.Hour
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	cited := apitest.CreateSpecIssue(t, handler, "CORE", apitest.ShipIt("Ship it.")+"\n\nOther paragraph.\n")
	citing := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	spec := citedSpec{handler: handler, database: database, ref: "dispatch://" + cited.Key + "/spec", id: cited.PrimaryArtifactID, citing: citing.Key}
	spec.ship, spec.whole = "Ship per "+spec.ref+"#b-ship%5Fit.", "All of it is in "+spec.ref+"."
	spec.rollout = testserver.UploadIssueDocument(t, handler, citing.Key, "rollout.md", spec.ship+"\n\n"+spec.whole+"\n")
	blocks := testserver.BlockIDsByText(t, handler, spec.rollout.ID)
	spec.shipFrom, spec.wholly = blocks[spec.ship], blocks[spec.whole]
	if spec.shipFrom == "" || spec.wholly == "" {
		t.Fatalf("the blocks of rollout.md are %v, want one for each paragraph", blocks)
	}
	spec.comment = apitest.CreateReferenceAPIComment(t, handler, citing.Key, "See "+spec.ref+" first.")
	madeOn(t, database, "artifacts", spec.rollout.ID, 2)
	madeOn(t, database, "comments", spec.comment.ID, 3)
	return spec
}

func TestReferencesGiveOneItemForEachThingWithAllItsLinks(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, spec.database, "date the links of rollout.md", `
		with dated as (
			update block_refs set created_at = case when block_id = $2 then timestamptz '2026-03-05 09:00Z' else timestamptz '2026-03-04 09:00Z' end
			where artifact_id = $1 returning from_node, kind, created_at
		)
		update graph_tuples t set at = dated.created_at from dated where t.from_kind = 'block' and t.from_id = dated.from_node and t.kind = dated.kind`, spec.rollout.ID, spec.shipFrom)

	to := readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}})
	if to.To == nil || to.To.ID != spec.id || to.From != nil || to.Total != nil || to.Next != nil {
		t.Errorf("to=%s answers to=%+v from=%+v total=%v next=%v, want the spec alone and no other page", spec.ref, to.To, to.From, to.Total, to.Next)
	}
	requireLines(t, "what links to the spec", to.lines(), []string{
		"comment/" + spec.comment.ID + " See " + spec.ref + " first.",
		"  mentions b1 of comment/" + spec.comment.ID + fmt.Sprintf(" %q", "See "+spec.ref+" first."),
		"artifact/" + spec.rollout.ID + " rollout.md",
		"  mentions " + spec.shipFrom + " of artifact/" + spec.rollout.ID + " at ship_it" + fmt.Sprintf(" %q", spec.ship),
		"  mentions " + spec.wholly + " of artifact/" + spec.rollout.ID + fmt.Sprintf(" %q", spec.whole),
	})
	for index, day := range []int{5, 4} {
		if at := time.Date(2026, time.March, day, 9, 0, 0, 0, time.UTC); len(to.Items) == 2 && len(to.Items[1].Links) == 2 && !to.Items[1].Links[index].CreatedAt.Equal(at) {
			t.Errorf("link %d of rollout.md was made at %s, want %s", index, to.Items[1].Links[index].CreatedAt, at)
		}
	}

	from := readLinkedThings(t, spec.handler, url.Values{"from": {"dispatch://" + spec.citing + "/artifact/" + spec.rollout.Slug}, "kind": {"mentions"}})
	if from.From == nil || from.From.ID != spec.rollout.ID || from.To != nil {
		t.Errorf("from=rollout.md answers from=%+v to=%+v, want rollout.md alone", from.From, from.To)
	}
	if len(from.Items) != 1 || from.Items[0].Node.ID != spec.id || len(from.Items[0].Links) != 2 {
		t.Fatalf("what rollout.md links to: %v, want the spec with two links", from.lines())
	}
	block, whole := from.Items[0].Links[0], from.Items[0].Links[1]
	if block.At == nil || block.At.BlockID != spec.shipFrom || block.Node.Kind != "block" || block.Node.BlockID != "ship_it" ||
		block.Node.IssueKey == nil || *block.Node.IssueKey == spec.citing || block.Node.Parent == nil || block.Node.Parent.Kind != "artifact" || block.Node.Parent.ID != spec.id {
		t.Errorf("the link to the spec's block is %+v, want it held by %s, to ship_it of the document %s", block, spec.shipFrom, spec.id)
	}
	if whole.At == nil || whole.At.BlockID != spec.wholly || whole.At.Parent == nil || whole.At.Parent.ID != spec.rollout.ID || whole.Node.Kind != "artifact" || whole.Node.ID != spec.id {
		t.Errorf("the link to the whole spec is %+v, want it held by %s, to the document %s", whole, spec.wholly, spec.id)
	}
}

func TestReferencesGoByWhenTheThingWasMadeUnlessAskedByItsNewestLink(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	testserver.EditIssueDocument(t, spec.handler, spec.citing, spec.rollout.Slug, []map[string]any{{"op": "insert", "after": "end", "markdown": "Once more " + spec.ref + "."}})
	apitest.SeedExec(t, spec.database, "date the links of the comment", `update comment_block_refs set created_at = timestamptz '2026-03-03 09:00Z' where comment_id = $1`, spec.comment.ID)
	comment, rollout := "comment/"+spec.comment.ID, "artifact/"+spec.rollout.ID
	for _, test := range []struct {
		sort string
		want []string
	}{
		{"", []string{comment, rollout}},
		{"-made_at", []string{comment, rollout}},
		{"made_at", []string{rollout, comment}},
		{"-cited_at", []string{rollout, comment}},
	} {
		query := url.Values{"to": {spec.ref}}
		if test.sort != "" {
			query.Set("sort", test.sort)
		}
		requireLines(t, "sort="+test.sort, readLinkedThings(t, spec.handler, query).things(), test.want)
		query.Set("limit", "1")
		if pages := linkedPages(t, spec.handler, query, 2); len(pages) != 2 || !slices.Equal(slices.Concat(pages...), test.want) {
			t.Errorf("sort=%s one by one: the pages %v, want %v one by one", test.sort, pages, test.want)
		}
	}
	for _, sort := range []string{"cited_at", "created_at"} {
		refused := apitest.DispatchRequest(t, spec.handler, http.MethodGet, "/api/v2/references?"+url.Values{"to": {spec.ref}, "sort": {sort}}.Encode(), nil, "alice")
		apitest.RequireRefused(t, refused, http.StatusBadRequest, "INVALID_QUERY")
		if body := refused.Body.String(); !strings.Contains(body, "sort takes one of made_at, -made_at, -cited_at") {
			t.Errorf("sort=%s is refused with %s, want the three orders by name", sort, body)
		}
	}
}

func TestReferencesCountThingsAndAnswerNoneForALimitOfZero(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	read := readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}, "limit": {"0"}})
	if read.Total == nil || *read.Total != 2 || len(read.Items) != 0 || read.Next != nil || read.To == nil || read.To.ID != spec.id {
		t.Errorf("limit=0 answers total=%v with %d items, want 2 things, rollout.md and the comment, and no item", read.Total, len(read.Items))
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, spec.handler, http.MethodGet, "/api/v2/references?limit=5001&to="+url.QueryEscape(spec.ref), nil, "alice"), http.StatusBadRequest, "INVALID_LIMIT")
	if most := readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}, "limit": {"5000"}}); len(most.Items) != 2 {
		t.Errorf("limit=5000 answers %v, want both things", most.things())
	}
}

func TestReferencesLeaveOutTheKindsNamedByExcludeKinds(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE").Key
	child := "issue/" + apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "Its child", "parent": issue}, "alice").Key
	citing := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": "What comes after"}, "alice").Key
	comment := "comment/" + apitest.CreateReferenceAPIComment(t, handler, citing, "After dispatch://"+issue+".").ID
	read := func(more url.Values) linkedThings {
		more.Set("to", "dispatch://"+issue)
		return readLinkedThings(t, handler, more)
	}
	if all := read(url.Values{}).things(); !slices.Contains(all, child) || !slices.Contains(all, comment) {
		t.Fatalf("what links to the issue: %v, want %s and %s among them", all, child, comment)
	}
	requireLines(t, "kind=mentions", read(url.Values{"kind": {"mentions"}}).things(), []string{comment})
	without := read(url.Values{"exclude_kinds": {"mentions"}}).things()
	if slices.Contains(without, comment) || !slices.Contains(without, child) {
		t.Errorf("exclude_kinds=mentions answers %v, want %s and not %s", without, child, comment)
	}
	all := read(url.Values{}).things()
	requireLines(t, "exclude_kinds=mentions beside the whole list", without, slices.DeleteFunc(all, func(thing string) bool { return thing == comment }))
	refused := func(more url.Values) string {
		more.Set("to", "dispatch://"+issue)
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+more.Encode(), nil, "alice")
		apitest.RequireRefused(t, answer, http.StatusBadRequest, "INVALID_INPUT")
		return answer.Body.String()
	}
	refused(url.Values{"kind": {"child_of"}, "exclude_kinds": {"mentions"}})
	for _, key := range []string{"kind", "exclude_kinds"} {
		if said := refused(url.Values{key: {"mentions,future"}}); !strings.Contains(said, key+" names") || !strings.Contains(said, "future") || !strings.Contains(said, "child_of") || !strings.Contains(said, "prevented_by") {
			t.Errorf("%s=mentions,future is refused with %s, want it to name future and the kinds that there are", key, said)
		}
	}
}

func TestReferencesBetweenTwoDocumentsAreTheLinksOfTheirBlocks(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	rollout := "dispatch://" + spec.citing + "/artifact/" + spec.rollout.Slug
	read := readLinkedThings(t, spec.handler, url.Values{"from": {rollout}, "to": {spec.ref}})
	if read.To == nil || read.To.ID != spec.id || read.From == nil || read.From.ID != spec.rollout.ID {
		t.Errorf("the documents are to=%+v from=%+v, want the spec and rollout.md", read.To, read.From)
	}
	requireLines(t, "from rollout.md to the spec", read.lines(), []string{
		"artifact/" + spec.rollout.ID + " rollout.md",
		"  mentions " + spec.shipFrom + " of artifact/" + spec.rollout.ID + " at ship_it" + fmt.Sprintf(" %q", spec.ship),
	})
	if len(read.Items) == 1 && read.Items[0].Links[0].CreatedVersion != 1 {
		t.Errorf("the link came with version %d of rollout.md, want 1", read.Items[0].Links[0].CreatedVersion)
	}
	if none := readLinkedThings(t, spec.handler, url.Values{"from": {spec.ref}, "to": {rollout}}); len(none.Items) != 0 {
		t.Errorf("from the spec to rollout.md: %v, want nothing", none.lines())
	}
	if none := readLinkedThings(t, spec.handler, url.Values{"from": {rollout}, "to": {spec.ref}, "exclude_kinds": {"mentions"}}); len(none.Items) != 0 {
		t.Errorf("without mentions: %v, want nothing", none.lines())
	}
	for _, count := range []struct {
		from, to string
		want     int
	}{{rollout, spec.ref, 1}, {spec.ref, rollout, 0}} {
		read := readLinkedThings(t, spec.handler, url.Values{"from": {count.from}, "to": {count.to}, "limit": {"0"}})
		if read.Total == nil || *read.Total != count.want || len(read.Items) != 0 {
			t.Errorf("limit=0 from %s to %s answers total=%v, want %d", count.from, count.to, read.Total, count.want)
		}
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, spec.handler, http.MethodGet,
		"/api/v2/references?"+url.Values{"from": {rollout}, "to": {"dispatch://" + spec.citing}}.Encode(), nil, "alice"), http.StatusBadRequest, "INVALID_INPUT")
	apitest.RequireRefused(t, apitest.DispatchRequest(t, spec.handler, http.MethodGet,
		"/api/v2/references?"+url.Values{"from": {rollout}, "to": {"dispatch://CORE/artifact/nobody"}}.Encode(), nil, "alice"), http.StatusNotFound, "ARTIFACT_NOT_FOUND")
}

type afterTheLinks struct {
	mu  sync.Mutex
	run func()
}

func (a *afterTheLinks) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (a *afterTheLinks) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (a *afterTheLinks) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (a *afterTheLinks) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (a *afterTheLinks) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if !strings.Contains(data.SQL, refs.EdgesTag) {
		return
	}
	a.mu.Lock()
	run := a.run
	a.run = nil
	a.mu.Unlock()
	if run != nil {
		run()
	}
}

func TestReferencesAnswerADocumentThatIsDeletedOnceItsLinksAreRead(t *testing.T) {
	t.Parallel()
	links := &afterTheLinks{}
	spec := newCitedSpec(t, testserver.TestServerOptions{Tracer: links})
	before := readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}}).lines()
	deleted := false
	links.mu.Lock()
	links.run = func() {
		deleted = true
		apitest.SeedExec(t, spec.database, "delete rollout.md between the two reads", `
			insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1, now(), '{"kind":"user","id":"alice"}')`, spec.rollout.ID)
	}
	links.mu.Unlock()
	requireLines(t, "the read that the delete falls into", readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}}).lines(), before)
	if !deleted {
		t.Fatal("the read sent no statement that carries the tag of the links, so nothing was deleted in its middle")
	}
	requireLines(t, "the next read", readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}}).things(), []string{"comment/" + spec.comment.ID})
}

// TestReferencesTakeAPageTokenForItsOwnQuestionAlone: next leads to the second page of the same
// question, and holds the field that chose the case. Its token is refused with a thing of another
// case, with other kinds, with another order, and where it is no token.
func TestReferencesTakeAPageTokenForItsOwnQuestionAlone(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	first := readLinkedThings(t, spec.handler, url.Values{"to": {spec.ref}, "limit": {"1"}})
	if first.Next == nil {
		t.Fatalf("the first page holds %v and names no other", first.things())
	}
	next, err := url.Parse(*first.Next)
	if err != nil || next.Path != "/api/v2/references" {
		t.Fatalf("next is %s (%v), want an address of GET /api/v2/references", *first.Next, err)
	}
	if to := next.Query()["to"]; !slices.Equal(to, []string{spec.ref}) {
		t.Errorf("next asks about %v, want %s", to, spec.ref)
	}
	second := readLinkedPage(t, spec.handler, *first.Next)
	if read := slices.Concat(first.things(), second.things()); second.Next != nil || second.To == nil || second.To.ID != spec.id ||
		!slices.Equal(read, []string{"comment/" + spec.comment.ID, "artifact/" + spec.rollout.ID}) {
		t.Errorf("the two pages hold %v of %+v, and the second names %v, want the comment and then rollout.md", read, second.To, second.Next)
	}
	for _, refused := range []struct {
		key, value, code string
	}{
		{"to", "dispatch://" + spec.citing, "PAGE_TOKEN_FILTERS"},
		{"to", "dispatch://" + spec.citing + "/comment/" + spec.comment.ID, "PAGE_TOKEN_FILTERS"},
		{"kind", "mentions", "PAGE_TOKEN_FILTERS"},
		{"sort", "made_at", "PAGE_TOKEN_FILTERS"},
		{"page_token", "no-token", "PAGE_TOKEN_INVALID"},
	} {
		query := next.Query()
		query.Set(refused.key, refused.value)
		apitest.RequireRefused(t, apitest.DispatchRequest(t, spec.handler, http.MethodGet, next.Path+"?"+query.Encode(), nil, "alice"), http.StatusBadRequest, refused.code)
	}
}

// TestReferencesLeaveOutAnIssuesOwnForAnIssueAlone: exclude_own is a key of what links to an issue,
// and every other question that sends it is refused.
func TestReferencesLeaveOutAnIssuesOwnForAnIssueAlone(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	issue := "dispatch://" + spec.citing
	own := "comment/" + apitest.CreateReferenceAPIComment(t, spec.handler, spec.citing, "This is "+issue+".").ID
	other := "comment/" + apitest.CreateReferenceAPIComment(t, spec.handler, strings.TrimSuffix(strings.TrimPrefix(spec.ref, "dispatch://"), "/spec"), "That is "+issue+".").ID
	for value, want := range map[string][]string{"false": {other, own}, "true": {other}} {
		query := url.Values{"to": {issue}, "kind": {"mentions"}, "exclude_own": {value}}
		requireLines(t, "exclude_own="+value, readLinkedThings(t, spec.handler, query).things(), want)
		query.Set("limit", "0")
		if total := readLinkedThings(t, spec.handler, query).Total; total == nil || *total != len(want) {
			t.Errorf("exclude_own=%s counts %v things, want %d", value, total, len(want))
		}
	}
	rollout := issue + "/artifact/" + spec.rollout.Slug
	for _, query := range []url.Values{{"to": {spec.ref}}, {"from": {issue}}, {"from": {rollout}, "to": {spec.ref}}} {
		query.Set("exclude_own", "true")
		apitest.RequireRefused(t, apitest.DispatchRequest(t, spec.handler, http.MethodGet, "/api/v2/references?"+query.Encode(), nil, "alice"), http.StatusBadRequest, "INVALID_QUERY")
	}
}

// TestReferencesKeepTheFieldsThatTheirReadersGoBy: each answer carries `next`, null on the last
// page; each item its `links`; each link its kind, node, excerpt and created_at; and `at` is there
// only where a part of the named thing is what the link is at. 200 is a limit it takes.
func TestReferencesKeepTheFieldsThatTheirReadersGoBy(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	read := func(target string) map[string]json.RawMessage {
		t.Helper()
		return apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, spec.handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
	}
	address := "/api/v2/references?to=" + url.QueryEscape(spec.ref)
	first := read(address + "&limit=1")
	var next string
	if err := json.Unmarshal(first["next"], &next); err != nil || !strings.HasPrefix(next, "/api/v2/references?") {
		t.Fatalf("the first of two pages names the next as %s (%v), want its address", first["next"], err)
	}
	if last := read(next); string(last["next"]) != "null" {
		t.Errorf("the last page answers next=%q, want null", last["next"])
	}
	whole := read(address + "&limit=200")
	if string(whole["next"]) != "null" {
		t.Errorf("one page with every item answers next=%q, want null", whole["next"])
	}
	var items []struct {
		Links []map[string]json.RawMessage `json:"links"`
	}
	if err := json.Unmarshal(whole["items"], &items); err != nil || len(items) != 2 {
		t.Fatalf("limit=200 answers the items %s (%v), want the comment and rollout.md", whole["items"], err)
	}
	parts := []string{}
	for n, item := range items {
		if len(item.Links) == 0 {
			t.Errorf("item %d has no links", n)
		}
		for _, link := range item.Links {
			for _, field := range []string{"kind", "node", "excerpt", "created_at"} {
				if value := string(link[field]); value == "" || value == "null" {
					t.Errorf("a link of item %d answers %s=%q, want a value", n, field, value)
				}
			}
			if at, held := link["at"]; held {
				parts = append(parts, string(at))
			}
		}
	}
	if len(parts) != 1 || !strings.Contains(parts[0], `"block_id":"ship_it"`) {
		t.Errorf("the links at a part of the spec are %v, want the one to its block ship_it, and no `at` on the two links to the spec itself", parts)
	}
}

// TestReferencesAnswerADeletedDocumentAndRefuseABlockInIt: who restores a document sees what it
// links to, so the document itself is answered, and says when it was deleted and by whom. A block
// in it is refused.
func TestReferencesAnswerADeletedDocumentAndRefuseABlockInIt(t *testing.T) {
	t.Parallel()
	spec := newCitedSpec(t, testserver.TestServerOptions{})
	apitest.MarkDeleted(t, spec.database, spec.rollout.ID, 1)
	document := "dispatch://" + spec.citing + "/artifact/" + spec.rollout.Slug
	for _, end := range []string{"to", "from"} {
		target := "/api/v2/references?" + url.Values{end: {document}}.Encode()
		answer := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, spec.handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
		var named model.GraphNode
		if err := json.Unmarshal(answer[end], &named); err != nil || named.ID != spec.rollout.ID || named.DeletedAt == nil || named.DeletedBy == nil || named.DeletedBy.ID != "alice" {
			t.Errorf("%s=<a deleted document> answers %s (%v), want the document with when alice deleted it", end, answer[end], err)
		}
		target = "/api/v2/references?" + url.Values{end: {document + "#b-" + spec.shipFrom}}.Encode()
		apitest.RequireRefused(t, apitest.DispatchRequest(t, spec.handler, http.MethodGet, target, nil, "alice"), http.StatusGone, "ARTIFACT_DELETED")
	}
}
