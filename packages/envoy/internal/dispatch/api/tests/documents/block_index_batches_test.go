//go:build testhooks

package documents_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// The sizes make a pass that commits every rowsOfABatch rows commit more than once: a first index
// writes a row for each item, and a version that rewords half the items writes one and deletes one
// for each.
const (
	rowsOfABatch         = 100
	itemsOfAFirstIndex   = 210
	itemsOfAChangedIndex = 150
)

const killedPassesAtMost = 12

const (
	batchedSpec         = "spec.md"
	batchedPlan         = "plan.md"
	batchedVerification = "verification.md"
)

var writesDocumentBlocks = regexp.MustCompile(`\b(insert into|update|delete from) document_blocks\b`)

// blockCommits calls onCommit after each commit of a transaction that wrote rows of document_blocks
// for one document. pgx calls a tracer in the goroutine that runs the statement, so onCommit runs
// between that commit and whatever the pass does next.
type blockCommits struct {
	mu       sync.Mutex
	document string
	onCommit func()
	wrote    map[*pgx.Conn]bool
}

type startedStatement struct{}

func (c *blockCommits) watch(document string, onCommit func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.document, c.onCommit, c.wrote = document, onCommit, map[*pgx.Conn]bool{}
}

func (c *blockCommits) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, startedStatement{}, data)
}

func (c *blockCommits) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	started, _ := ctx.Value(startedStatement{}).(pgx.TraceQueryStartData)
	c.ended(conn, started.SQL, started.Args, data.CommandTag, data.Err)
}

func (c *blockCommits) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c *blockCommits) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.ended(conn, data.SQL, data.Args, data.CommandTag, data.Err)
}

func (c *blockCommits) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (c *blockCommits) ended(conn *pgx.Conn, sql string, args []any, tag pgconn.CommandTag, err error) {
	if committed := c.record(conn, sql, args, tag, err); committed != nil {
		committed()
	}
}

func (c *blockCommits) record(conn *pgx.Conn, sql string, args []any, tag pgconn.CommandTag, err error) (committed func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.document == "" {
		return nil
	}
	switch tag.String() {
	case "COMMIT":
		if err == nil && c.wrote[conn] {
			committed = c.onCommit
		}
		delete(c.wrote, conn)
	case "ROLLBACK":
		delete(c.wrote, conn)
	default:
		if err == nil && tag.RowsAffected() > 0 && slices.Contains(args, any(c.document)) && writesDocumentBlocks.MatchString(sql) {
			c.wrote[conn] = true
		}
	}
	return committed
}

func numberedItems(from, to int, words string) string {
	var items strings.Builder
	for item := from; item < to; item++ {
		fmt.Fprintf(&items, "- Item %d %s.\n", item, words)
	}
	return items.String()
}

func requirementBlock(id, words string) string {
	return ":::requirement{#" + id + "}\n" + words + "\n:::\n"
}

func planTaskBlock(id, serves, needs, words string) string {
	attributes := "#" + id + ` serves="` + serves + `"`
	if needs != "" {
		attributes += ` needs="` + needs + `"`
	}
	return ":::plan_task{" + attributes + "}\n" + words + "\n:::\n"
}

func specBlockOf(key, id string) string { return refs.BlockRef("dispatch://"+key+"/spec", id) }

func planBlockOf(key, id string) string {
	return refs.BlockRef("dispatch://"+key+"/artifact/plan-md", id)
}

// batchedText is a document of the issue key with items as its plain list. Typed blocks stand before
// the list, where a batch in document order reaches them first, and after it, where the list moves
// them.
type batchedText func(key, items string) string

func firstSpec(key, items string) string {
	return strings.Join([]string{
		requirementBlock("r1", "Every write is idempotent."),
		requirementBlock("r2", "Every read names its version."),
		apitest.CheckServing("k1", specBlockOf(key, "r1")),
		items,
		requirementBlock("r3", "Every refusal names its cause."),
		apitest.CheckServing("k2", specBlockOf(key, "r3")),
	}, "\n")
}

func firstPlan(key, items string) string {
	return strings.Join([]string{
		planTaskBlock("t1", specBlockOf(key, "r1"), "", "Write once."),
		planTaskBlock("t2", specBlockOf(key, "r2"), planBlockOf(key, "t1"), "Name the version."),
		items,
		planTaskBlock("t3", specBlockOf(key, "r3"), "", "Name the cause."),
	}, "\n")
}

func specWithR4(key, items string) string {
	return requirementBlock("r4", "Every retry has an end.") + "\n" + firstSpec(key, items)
}

func changedSpec(key, items string) string {
	return strings.Join([]string{
		requirementBlock("r4", "Every retry has an end."),
		requirementBlock("r1", "Every write is idempotent, a repeated one too."),
		requirementBlock("r2", "Every read names its version."),
		requirementBlock("r5", "Every queue has a bound."),
		apitest.CheckServing("k1", specBlockOf(key, "r2")),
		apitest.CheckServing("k3", specBlockOf(key, "r5")),
		items,
		requirementBlock("r3", "Every refusal names its cause."),
		apitest.CheckServing("k2", specBlockOf(key, "r3")),
	}, "\n")
}

func changedPlan(key, items string) string {
	return strings.Join([]string{
		planTaskBlock("t1", specBlockOf(key, "r1"), "", "Write once, and repeat safely."),
		planTaskBlock("t4", specBlockOf(key, "r5"), planBlockOf(key, "t1"), "Bound the queue."),
		items,
		planTaskBlock("t3", specBlockOf(key, "r3"), "", "Name the cause."),
	}, "\n")
}

type pairedIssue struct {
	key, title string
	documents  map[string]string
	items      map[string]int
}

// batchedIssues are two issues with one history of documents. Those of the subject hold a list past
// the block bound, so a pass indexes them. Those of the twin do not, so their own writes index them,
// each in one transaction: what the twin answers is what the subject has to answer after its last
// batch.
type batchedIssues struct {
	t             *testing.T
	handler       http.Handler
	database      *store.Store
	traced        *store.Store
	commits       *blockCommits
	subject, twin *pairedIssue
}

func newBatchedIssues(t *testing.T, spec batchedText, items string) *batchedIssues {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, DeferBlockIndexBlocks: rowsOfABatch})
	apitest.CreateReferenceAPIProject(t, handler, "BATCH")
	commits := &blockCommits{}
	issues := &batchedIssues{
		t: t, handler: handler, database: database, commits: commits,
		traced:  storetest.TracedStore(t, database, commits),
		subject: &pairedIssue{key: "BATCH-1", title: "A history indexed by the pass"},
		twin:    &pairedIssue{key: "BATCH-2", title: "The same one without its lists"},
	}
	for _, issue := range []*pairedIssue{issues.subject, issues.twin} {
		plain := issues.plainItems(issue, items)
		created := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
			"project": "BATCH", "title": issue.title, "force": true, "spec": spec(issue.key, plain),
		}))
		if created.Key != issue.key {
			t.Fatalf("the project's next issue is %s, want %s, whose address its spec names", created.Key, issue.key)
		}
		issue.documents = map[string]string{batchedSpec: created.PrimaryArtifactID}
		issue.items = map[string]int{batchedSpec: strings.Count(plain, "\n")}
	}
	apitest.RequireIndexedAt(t, database, issues.twin.documents[batchedSpec], 1)
	return issues
}

func (r *batchedIssues) plainItems(issue *pairedIssue, items string) string {
	if issue == r.twin {
		return ""
	}
	return items
}

func (r *batchedIssues) upload(name string, text batchedText, items string) int {
	r.t.Helper()
	versions := map[*pairedIssue]int{}
	for _, issue := range []*pairedIssue{r.subject, r.twin} {
		plain := r.plainItems(issue, items)
		uploaded := apitest.UploadDocument(r.t, r.handler, "/api/v1/issues/"+issue.key, name, text(issue.key, plain))
		issue.documents[name], issue.items[name] = uploaded.Artifact.ID, strings.Count(plain, "\n")
		versions[issue] = uploaded.Version.Number
	}
	if versions[r.subject] != versions[r.twin] {
		r.t.Fatalf("the upload of %s wrote version %d of the subject's and version %d of the twin's, want one history",
			name, versions[r.subject], versions[r.twin])
	}
	apitest.RequireIndexedAt(r.t, r.database, r.twin.documents[name], versions[r.twin])
	return versions[r.subject]
}

// pass runs one tick on a docs service of its own, as after a restart: a killed process leaves the
// next one nothing but the database.
func (r *batchedIssues) pass(ctx context.Context) error {
	r.t.Helper()
	service := docs.New(docs.Deps{
		Store: r.traced, Origins: apitest.TestOrigins, Settle: time.Hour, Logger: apitest.TestServerLogger(r.t),
		DeferBlockIndexBlocks: rowsOfABatch, BlockIndexBatch: rowsOfABatch,
	})
	service.LeaveOwedSettlementsAtStopForTest()
	testcleanup.Add(r.t, func() { _ = docstest.Shutdown(r.t, context.Background(), service) })
	_, err := service.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	return err
}

var blockIndexReads = []struct{ name, path string }{
	{"coverage", "/api/v1/issues/%s/coverage"},
	{"the tree", "/api/v2/issues/%s/tree"},
	{"the Plan", "/api/v2/issues/%s/tree?view=plan"},
}

const planReadAt = 2

func (r *batchedIssues) read(issue *pairedIssue) []*httptest.ResponseRecorder {
	r.t.Helper()
	answers := make([]*httptest.ResponseRecorder, len(blockIndexReads))
	for at, read := range blockIndexReads {
		answers[at] = apitest.DispatchRequest(r.t, r.handler, http.MethodGet, fmt.Sprintf(read.path, issue.key), nil, "alice")
		if at != planReadAt && answers[at].Code != http.StatusOK {
			r.t.Fatalf("%s of %s: status=%d body=%s", read.name, issue.key, answers[at].Code, answers[at].Body.String())
		}
	}
	return answers
}

// lines is the answer as one line for each element of its lists and for each of its other members.
// Where shared is set, it leaves out or renames what the history does not decide: the issue's own
// names, its times and cursors, and the numbers of its blocks, of which it keeps the order.
func (i *pairedIssue) lines(t *testing.T, answer *httptest.ResponseRecorder, shared bool) []string {
	t.Helper()
	if answer.Code != http.StatusOK {
		return []string{fmt.Sprintf("status %d, code %s, Retry-After %q",
			answer.Code, apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Code, answer.Header().Get("Retry-After"))}
	}
	body := answer.Body.String()
	if shared {
		names := []string{i.key, "ISSUE", i.title, "TITLE"}
		for name, id := range i.documents {
			names = append(names, id, name)
		}
		body = strings.NewReplacer(names...).Replace(body)
	}
	var members map[string]any
	if err := json.Unmarshal([]byte(body), &members); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var lines []string
	for member, value := range members {
		elements, list := value.([]any)
		if !list {
			elements = []any{value}
		}
		if shared {
			rankBlocks(t, elements)
		}
		for _, element := range elements {
			if node, object := element.(map[string]any); object && shared {
				i.keepShared(node)
			}
			encoded, err := json.Marshal(element)
			if err != nil {
				t.Fatalf("encode %v: %v", element, err)
			}
			lines = append(lines, member+": "+string(encoded))
		}
	}
	slices.Sort(lines)
	return lines
}

func (i *pairedIssue) keepShared(node map[string]any) {
	for _, own := range []string{"made_at", "children_cursor", "placement_seq"} {
		delete(node, own)
	}
}

// rankBlocks gives each block its place among the listed blocks of its document instead of its number.
func rankBlocks(t *testing.T, elements []any) {
	t.Helper()
	var blocks []map[string]any
	numbers := map[any][]float64{}
	for _, element := range elements {
		node, _ := element.(map[string]any)
		if block, held := node["document"].(map[string]any); held {
			number, numbered := block["position"].(float64)
			if !numbered {
				t.Fatalf("a listed block has no number: %v", block)
			}
			numbers[block["artifact_id"]] = append(numbers[block["artifact_id"]], number)
			blocks = append(blocks, block)
		}
	}
	for _, listed := range numbers {
		slices.Sort(listed)
	}
	for _, block := range blocks {
		number, _ := block["position"].(float64)
		block["position"], _ = slices.BinarySearch(numbers[block["artifact_id"]], number)
	}
}

func unmatchedLines(lines, among []string) []string {
	rest := slices.Clone(among)
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool {
		at := slices.Index(rest, line)
		if at >= 0 {
			rest = slices.Delete(rest, at, at+1)
		}
		return at >= 0
	})
}

func differingLines(want, got []string) string {
	missing, extra := unmatchedLines(want, got), unmatchedLines(got, want)
	if len(missing)+len(extra) == 0 {
		return ""
	}
	return "\nmissing:\n  " + strings.Join(missing, "\n  ") + "\nextra:\n  " + strings.Join(extra, "\n  ")
}

// requireOwedNamed holds coverage and the tree to naming documents, and no other, as behind.
func (r *batchedIssues) requireOwedNamed(answers []*httptest.ResponseRecorder, when string, documents ...string) {
	r.t.Helper()
	for at, read := range blockIndexReads {
		if at == planReadAt {
			continue
		}
		var named []string
		if owed := apitest.DecodeBody[struct {
			IndexOwed *displaymodel.IndexOwed `json:"index_owed"`
		}](r.t, answers[at]).IndexOwed; owed != nil {
			for _, document := range owed.Documents {
				named = append(named, document.ArtifactID)
			}
		}
		if !slices.Equal(named, documents) {
			r.t.Errorf("%s, %s names %v as behind in the block index, want %v: %s", when, read.name, named, documents, answers[at].Body.String())
		}
	}
}

// indexAndCompare kills the pass over the subject's document after each commit, and reads what then
// stands, as each reader between two commits finds it.
func (r *batchedIssues) indexAndCompare(name string, version int) {
	r.t.Helper()
	t, subject, document := r.t, r.subject, r.subject.documents[name]
	if indexed := apitest.BlockIndexVersion(t, r.database, document); indexed != nil {
		t.Fatalf("the write of version %d of %s left it indexed at %d, want its index owed to a pass", version, name, *indexed)
	}
	before := r.read(subject)
	if plan := before[planReadAt]; name == batchedPlan && (plan.Code != http.StatusConflict ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, plan).Code != "BLOCK_INDEX_OWED" || plan.Header().Get("Retry-After") == "") {
		t.Fatalf("the Plan while version %d of %s owes its index: status=%d, Retry-After=%q, body=%s; want 409 BLOCK_INDEX_OWED with a Retry-After",
			version, name, plan.Code, plan.Header().Get("Retry-After"), plan.Body.String())
	}
	r.requireOwedNamed(before, fmt.Sprintf("before the pass over version %d of %s", version, name), document)

	commits := 0
	for passes := 1; ; passes++ {
		if passes > killedPassesAtMost {
			t.Fatalf("%d passes, each killed after a commit, left version %d of %s owed", passes-1, version, name)
		}
		ctx, kill := context.WithCancel(context.Background())
		r.commits.watch(document, func() {
			commits++
			kill()
		})
		err := r.pass(ctx)
		killed := ctx.Err() != nil
		kill()
		r.commits.watch("", nil)
		if err != nil && !killed {
			t.Fatalf("pass %d over version %d of %s, after %d commits: %v", passes, version, name, commits, err)
		}
		if apitest.BlockIndexVersion(t, r.database, document) != nil {
			break
		}
		if !killed {
			t.Fatalf("pass %d over version %d of %s ended with no commit to document_blocks and left the version owed, after %d commits",
				passes, version, name, commits)
		}
		now := r.read(subject)
		for at, read := range blockIndexReads {
			if difference := differingLines(subject.lines(t, before[at], false), subject.lines(t, now[at], false)); difference != "" {
				t.Errorf("after commit %d of the pass over version %d of %s, which is not the last, %s does not answer as before the pass:%s",
					commits, version, name, read.name, difference)
			}
		}
	}
	t.Logf("%d commits wrote document_blocks for version %d of %s", commits, version, name)
	if commits < 2 {
		t.Errorf("version %d of %s is indexed after %d commits that wrote its document_blocks, want at least 2, so that a reader stands between two batches",
			version, name, commits)
	}
	if err := r.pass(context.Background()); err != nil {
		t.Fatalf("the pass after the last commit for version %d of %s: %v", version, name, err)
	}
	apitest.RequireIndexedAt(t, r.database, document, version)

	after, twin := r.read(subject), r.read(r.twin)
	r.requireOwedNamed(after, fmt.Sprintf("after the last commit for version %d of %s", version, name))
	for at, read := range blockIndexReads {
		if twin[at].Code != http.StatusOK {
			t.Fatalf("%s of the twin, which owes no index: status=%d body=%s", read.name, twin[at].Code, twin[at].Body.String())
		}
		if difference := differingLines(r.twin.lines(t, twin[at], true), subject.lines(t, after[at], true)); difference != "" {
			t.Errorf("after the last of %d commits for version %d of %s, %s does not answer as for the same history indexed in one transaction:%s",
				commits, version, name, read.name, difference)
		}
		if at != planReadAt && differingLines(subject.lines(t, before[at], false), subject.lines(t, after[at], false)) == "" {
			t.Errorf("the index of version %d of %s changed nothing in %s, so an early change could not have shown there: %s",
				version, name, read.name, after[at].Body.String())
		}
	}
}

func TestCoverageAndTheTreeAnswerAsBeforeUntilTheLastBatchOfAFirstIndex(t *testing.T) {
	t.Parallel()
	items := numberedItems(0, itemsOfAFirstIndex, "stands")
	issues := newBatchedIssues(t, firstSpec, items)
	issues.indexAndCompare(batchedSpec, 1)
	issues.indexAndCompare(batchedPlan, issues.upload(batchedPlan, firstPlan, items))
}

func TestCoverageAndTheTreeAnswerAsBeforeUntilTheLastBatchOfAHalfChangedDocument(t *testing.T) {
	t.Parallel()
	standing := numberedItems(0, itemsOfAChangedIndex, "stands")
	changed := numberedItems(0, itemsOfAChangedIndex/2, "stands") +
		numberedItems(itemsOfAChangedIndex/2, itemsOfAChangedIndex-5, "changed")

	issues := newBatchedIssues(t, specWithR4, "")
	// The check keeps its pointer while the next version of the spec drops r4. The version that
	// brings r4 back then changes the count of its checks as soon as the row of r4 stands.
	issues.upload(batchedVerification, func(key, _ string) string {
		return apitest.CheckServing("c1", specBlockOf(key, "r4"))
	}, "")
	plan := issues.upload(batchedPlan, firstPlan, standing)
	spec := issues.upload(batchedSpec, firstSpec, standing)
	if err := issues.pass(context.Background()); err != nil {
		t.Fatalf("the pass over the documents before the change: %v", err)
	}
	apitest.RequireIndexedAt(t, issues.database, issues.subject.documents[batchedPlan], plan)
	apitest.RequireIndexedAt(t, issues.database, issues.subject.documents[batchedSpec], spec)

	issues.indexAndCompare(batchedSpec, issues.upload(batchedSpec, changedSpec, changed))
	issues.indexAndCompare(batchedPlan, issues.upload(batchedPlan, changedPlan, changed))
}

// mentionReader follows the mentions of some issues: it asks for those later than the last position
// it was given.
type mentionReader struct {
	t        *testing.T
	handler  http.Handler
	owner    string
	refKeys  map[string]string
	position map[string]int64
	standing map[string]bool
	given    map[string]bool
}

func newMentionReader(t *testing.T, handler http.Handler, holder string) *mentionReader {
	return &mentionReader{
		t: t, handler: handler, owner: holder,
		refKeys: map[string]string{}, position: map[string]int64{}, given: map[string]bool{},
	}
}

func (r *mentionReader) upload(name, content string) apitest.UploadedArtifact {
	r.t.Helper()
	uploaded := apitest.UploadDocument(r.t, r.handler, "/api/v1/issues/"+r.owner, name, content)
	r.refKeys[uploaded.Artifact.ID] = r.owner + "/" + uploaded.Artifact.Slug
	return uploaded
}

func (r *mentionReader) start(targets ...string) {
	r.t.Helper()
	for _, target := range targets {
		r.position[target] = 0
	}
	r.ask()
	r.standing, r.given = r.given, map[string]bool{}
	for _, target := range targets {
		if r.position[target] == 0 {
			r.t.Fatalf("the reader was given no mention of %s before the pass: it stands at %v", target, r.position)
		}
	}
}

func (r *mentionReader) ask() {
	r.t.Helper()
	handler := apitest.UnderTheSharedWait(r.t, "a read of later mentions", r.handler)
	for target, after := range r.position {
		query := url.Values{"to": {"dispatch://" + target}, "kind": {"mentions"}, "after": {strconv.FormatInt(after, 10)}}
		response := apitest.DispatchRequest(r.t, handler, http.MethodGet, "/api/v2/references?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			r.t.Fatalf("GET /api/v2/references?%s: status=%d body=%s", query.Encode(), response.Code, response.Body.String())
		}
		for _, edge := range apitest.DecodeBody[struct {
			Items []model.GraphEdge `json:"items"`
		}](r.t, response).Items {
			if edge.SourceSeq == nil {
				r.t.Fatalf("a read of the mentions of %s after %d answers the link from %s with no position", target, after, r.citer(edge))
			}
			r.given[target+" from "+r.citer(edge)] = true
			r.position[target] = max(r.position[target], *edge.SourceSeq)
		}
	}
}

// citer is the ref key of the document that holds the link, with the id of its block after a `#`
// where a block holds it.
func (r *mentionReader) citer(edge model.GraphEdge) string {
	return cmp.Or(r.refKeys[edge.Node.ID], edge.Node.ID)
}

// requireEveryLinkGiven answers the citers of target. A link that moves from a document to one of
// its blocks keeps its position, so a reader who was given the document's link misses nothing.
func (r *mentionReader) requireEveryLinkGiven(target string) []string {
	r.t.Helper()
	var citers []string
	for _, edge := range apitest.GraphEdges(r.t, r.handler, url.Values{"to": {"dispatch://" + target}, "kind": {"mentions"}}).Edges {
		citer := r.citer(edge)
		citers = append(citers, citer)
		link := target + " from " + citer
		document, _, _ := strings.Cut(link, "#")
		if r.standing[link] || r.given[link] || r.given[document] {
			continue
		}
		position := "no position"
		if edge.SourceSeq != nil {
			position = "position " + strconv.FormatInt(*edge.SourceSeq, 10)
		}
		r.t.Errorf("the reader of later mentions was never given the link to %s, which stands at %s; it now asks for those after %d, stood at %v before the pass and was given %v since",
			link, position, r.position[target], r.standing, r.given)
	}
	slices.Sort(citers)
	return citers
}

func TestAReaderOfLaterMentionsMissesNoLink(t *testing.T) {
	t.Parallel()
	commits := &blockCommits{}
	// The bound leaves to the pass each document of more than one block, so that a short version of a
	// long document is the pass's too.
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
		Settle: time.Hour, Clock: clocktest.Held(), Tracer: commits, DeferBlockIndexBlocks: 1, BlockIndexBatch: rowsOfABatch,
	})
	service := deps.Docs.(*docs.Service)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	createIssue := func(t *testing.T, title string) string {
		t.Helper()
		return apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
			"project": "CORE", "title": title, "force": true,
		})).Key
	}
	holder := createIssue(t, "The issue whose documents cite the others")

	passUntilIndexed := func(t *testing.T, document string, newest func() int, onCommit func()) {
		t.Helper()
		written, early := 0, 0
		commits.watch(document, func() {
			written++
			if apitest.BlockIndexVersion(t, database, document) == nil {
				early++
			}
			onCommit()
		})
		defer commits.watch("", nil)
		for passes := 1; ; passes++ {
			if _, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil); err != nil {
				t.Fatalf("pass %d, after %d commits: %v", passes, written, err)
			}
			indexed := apitest.BlockIndexVersion(t, database, document)
			if indexed != nil && *indexed == newest() {
				break
			}
			if passes == killedPassesAtMost {
				t.Fatalf("%d passes with %d commits left version %d of the document owed", passes, written, newest())
			}
		}
		t.Logf("%d commits wrote document_blocks up to version %d", written, newest())
		if early == 0 {
			t.Errorf("each of the %d commits up to version %d left the document indexed, want at least 2 batches in one pass, so that a reader asks between them",
				written, newest())
		}
	}

	t.Run("a plan task that waits for the last batch takes the link over", func(t *testing.T) {
		reader := newMentionReader(t, handler, holder)
		first := reader.upload("shrinks.md", numberedItems(0, itemsOfAFirstIndex, "stands")).Artifact
		document := first.ID
		ids := testserver.BlockIDsByText(t, handler, document)
		items := slices.DeleteFunc(slices.Collect(maps.Keys(ids)), func(text string) bool { return strings.Contains(text, "\n") })
		// The blocks that a version drops go in the order of their ids, which are random. So the first
		// batch reaches a link for certain only on the blocks with the lowest ids.
		slices.SortFunc(items, func(a, b string) int { return cmp.Compare(ids[a], ids[b]) })

		titles := []string{"First cited", "Second cited", "Third cited"}
		if len(items) < len(titles) {
			t.Fatalf("the document's blocks before its index hold %d items, want at least %d to cite from", len(items), len(titles))
		}
		var targets []string
		var cites []map[string]any
		var tasks strings.Builder
		for at, title := range titles {
			target := createIssue(t, title)
			targets = append(targets, target)
			cites = append(cites, map[string]any{"op": "replace", "find": items[at], "with": "This item cites dispatch://" + target + "."})
			fmt.Fprintf(&tasks, ":::plan_task{#takes-over-%d issue=\"dispatch://%s\"}\nThe work goes on there.\n:::\n\n", at+1, target)
		}
		cited := testserver.EditIssueDocument(t, handler, holder, first.Slug, cites)
		passUntilIndexed(t, document, func() int { return cited.Number }, func() {})
		reader.start(targets...)
		for at, target := range targets {
			if link := target + " from " + reader.refKeys[document] + "#" + ids[items[at]]; !reader.standing[link] {
				t.Fatalf("the links before the pass are %v, want %s, on a block that the first batch reaches", reader.standing, link)
			}
		}

		short := reader.upload("shrinks.md", "The document is short now.\n\n"+tasks.String())
		if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
			t.Fatalf("the write of the short version left the document indexed at %d, want its index owed to a pass", *indexed)
		}
		passUntilIndexed(t, document, func() int { return short.Version.Number }, reader.ask)
		reader.ask()
		for at, target := range targets {
			want := []string{fmt.Sprintf("%s#takes-over-%d", reader.refKeys[document], at+1)}
			if citers := reader.requireEveryLinkGiven(target); !slices.Equal(citers, want) {
				t.Errorf("the citers of %s are %v, want %v alone, a new link that waits for the last batch", target, citers, want)
			}
		}
	})

	t.Run("a link comes back while the pass over the version without it runs", func(t *testing.T) {
		target := createIssue(t, "Cited again")
		reader := newMentionReader(t, handler, holder)
		first := reader.upload("grows.md", "This paragraph cites dispatch://"+target+".\n")
		document := first.Artifact.ID
		apitest.RequireIndexedAt(t, database, document, first.Version.Number)
		reader.start(target)

		items := numberedItems(0, itemsOfAFirstIndex, "stands")
		newest := reader.upload("grows.md", items).Version.Number
		if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
			t.Fatalf("the write of the long version left the document indexed at %d, want its index owed to a pass", *indexed)
		}
		var other apitest.UploadedArtifact
		cameBack := false
		passUntilIndexed(t, document, func() int { return newest }, func() {
			reader.ask()
			if cameBack {
				return
			}
			cameBack = true
			// The other document's link moves the reader past the position of the version that brings
			// the link back.
			newest = reader.upload("grows.md", items+"\nA new paragraph cites dispatch://"+target+" again.\n").Version.Number
			other = reader.upload("other.md", "Another document cites dispatch://"+target+".\n")
			reader.ask()
		})
		reader.ask()
		citers := reader.requireEveryLinkGiven(target)
		documents := make([]string, len(citers))
		for at, citer := range citers {
			documents[at], _, _ = strings.Cut(citer, "#")
		}
		if want := []string{reader.refKeys[document], reader.refKeys[other.Artifact.ID]}; !slices.Equal(documents, want) {
			t.Errorf("the citers of %s are %v, want one block of each of %v", target, citers, want)
		}
	})

	// Each block that cites again takes three writes, its row and two links. rowsOfABatch is no multiple of three, so
	// the first batch ends between the row of a block and its last link.
	t.Run("the links of a block come one batch after its row", func(t *testing.T) {
		reader := newMentionReader(t, handler, holder)
		var targets []string
		var older, newer strings.Builder
		older.WriteString("The older citations:")
		for range rowsOfABatch/3 + 2 {
			pair := []string{createIssue(t, "Cited at the edge of a batch"), createIssue(t, "Cited at the edge of a batch")}
			targets = append(targets, pair...)
			fmt.Fprintf(&older, " dispatch://%s dispatch://%s", pair[0], pair[1])
			fmt.Fprintf(&newer, "The newer citation of dispatch://%s and dispatch://%s.\n\n", pair[0], pair[1])
		}
		first := reader.upload("edge-of-a-batch.md", older.String()+"\n\nAnother paragraph.\n")
		document := first.Artifact.ID
		reader.start(targets...)
		newest := reader.upload("edge-of-a-batch.md", newer.String()+older.String()+"\n\nAnother paragraph.\n").Version.Number
		if stands := apitest.BlockIndexVersion(t, database, document); stands != nil {
			t.Fatalf("the two versions left the document indexed at %d, want the index of both owed to one pass", *stands)
		}
		passUntilIndexed(t, document, func() int { return newest }, func() {})
		reader.ask()
		given := 0
		for text, id := range testserver.BlockIDsByText(t, handler, document) {
			for link := range reader.given {
				if strings.HasPrefix(text, "The newer citation") && strings.HasSuffix(link, " from "+reader.refKeys[document]+"#"+id) {
					given++
				}
			}
		}
		if given != len(targets) {
			t.Errorf("the reader of later mentions was given %d newer citations, want all %d", given, len(targets))
		}
	})

	t.Run("a write that indexes its own version cites the issue again before any pass", func(t *testing.T) {
		target := createIssue(t, "Cited by a version of one block")
		reader := newMentionReader(t, handler, holder)
		first := reader.upload("one-block.md", "The older citation of dispatch://"+target+".\n\nAnother paragraph.\n")
		document := first.Artifact.ID
		if stands := apitest.BlockIndexVersion(t, database, document); stands != nil {
			t.Fatalf("the first version was indexed at %d by its own write, want its index owed to a pass", *stands)
		}
		reader.start(target)
		second := reader.upload("one-block.md", "The newer citation of dispatch://"+target+".\n")
		apitest.RequireIndexedAt(t, database, document, second.Version.Number)
		reader.ask()
		if citers := reader.requireEveryLinkGiven(target); len(citers) != 1 {
			t.Errorf("the citers of %s are %v, want the one block of the document", target, citers)
		}
	})

	for _, indexed := range []bool{false, true} {
		t.Run(fmt.Sprintf("a second version before the pass cites the issue in one more block, with an index before: %t", indexed), func(t *testing.T) {
			target := createIssue(t, "Cited by two versions")
			reader := newMentionReader(t, handler, holder)
			name := fmt.Sprintf("cites-twice-%t.md", indexed)
			items := numberedItems(0, itemsOfAFirstIndex, "stands")
			first := reader.upload(name, items)
			document := first.Artifact.ID
			if indexed {
				passUntilIndexed(t, document, func() int { return first.Version.Number }, func() {})
			}
			once := items + "\nThe older citation of dispatch://" + target + ".\n"
			reader.upload(name, once)
			reader.start(target)
			newest := reader.upload(name, once+"\nThe newer citation of dispatch://"+target+".\n").Version.Number
			if stands := apitest.BlockIndexVersion(t, database, document); stands != nil {
				t.Fatalf("the two versions left the document indexed at %d, want the index of both owed to one pass", *stands)
			}
			if indexed {
				if _, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil); err != nil {
					t.Fatalf("the pass over both versions: %v", err)
				}
				apitest.RequireIndexedAt(t, database, document, newest)
			} else {
				passUntilIndexed(t, document, func() int { return newest }, func() {})
			}
			reader.ask()

			linkOf := func(start string) string {
				t.Helper()
				for text, id := range testserver.BlockIDsByText(t, handler, document) {
					if strings.HasPrefix(text, start) {
						return target + " from " + reader.refKeys[document] + "#" + id
					}
				}
				t.Fatalf("no block starts with %q", start)
				return ""
			}
			if newer := linkOf("The newer citation"); !reader.given[newer] {
				t.Errorf("the reader of later mentions was never given %s, a citation newer than the one that it knows; since the pass it was given %v", newer, reader.given)
			}
			if older := linkOf("The older citation"); reader.given[older] {
				t.Errorf("the reader of later mentions was given %s again, want it at the position of the document's reference, which the reader knows", older)
			}
		})
	}
}
