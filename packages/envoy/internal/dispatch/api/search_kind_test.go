package api

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// seedKindSearchCorpus seeds one issue of its own project whose four indexed kinds all match the
// one word "astrolabe": the issue by its title, its primary document by its spec, and a comment,
// an ask and a message by their text, the message being a comment with the same id. A query for
// that word therefore matches one row of each kind and two comments, so a kind named in the
// request is told apart from the rows it leaves out.
func seedKindSearchCorpus(t *testing.T, handler http.Handler, project, title string) searchCorpus {
	t.Helper()
	issue := createInteractionIssue(t, handler, project, title, "The astrolabe measures altitude.\n")

	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "The astrolabe needs a new rete.",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}

	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Astrolabe calibrated.",
	}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}

	return searchCorpus{
		issueKey:          issue.Key,
		primaryArtifactID: issue.PrimaryArtifactID,
		commentID:         decodeBody[model.Comment](t, comment).ID,
		askID:             createSearchAsk(t, handler, issue.Key, "Which astrolabe do we keep?", "Brass"),
		messageID:         decodeBody[model.Message](t, message).ID,
	}
}

// kindOf is the rows of seedKindSearchCorpus of each kind a request can name, by kind: the
// message kind names comments, the comment and the message alike.
func kindOf(corpus searchCorpus) map[string][]string {
	comments := []string{corpus.commentID, corpus.messageID}
	return map[string][]string{
		"issue":    {corpus.issueKey},
		"document": {corpus.primaryArtifactID},
		"comment":  comments,
		"ask":      {corpus.askID},
		"message":  comments,
	}
}

// resultKinds is the kind of each hit, in the order the page lists them.
func resultKinds(results []displaymodel.SearchResult) []string {
	kinds := make([]string, 0, len(results))
	for _, result := range results {
		kinds = append(kinds, result.Kind)
	}
	return kinds
}

// kindsPresent is the kinds a page holds, sorted. A test about which kinds a search ranks says
// nothing about the order they come back in: every match is ranked on one list, by the rank fusion
// of its BM25 and meaning lists at the present (searchBM25FusedSQL) and by one weighted score at a
// cut (searchFusedSQL), so what leads is the best match and not the first kind.
func kindsPresent(results []displaymodel.SearchResult) []string {
	return slices.Sorted(slices.Values(resultKinds(results)))
}

// A kind names the rows the search ranks, counts and pages: results, total, reachable, limit and
// offset are that kind's rows alone, and the rows of other kinds the same query matches are
// absent; the message kind names the comments, a message among them. With no kind the route
// answers what it always has, every kind and the same counts, which is this test's negative
// control. This is the degraded keyword path (no embedder is configured);
// TestSearchKindHoldsInTheMeaningPath is the meaning one.
func TestSearchByKindRanksAndCountsThatKindAlone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")

	every := searchResponse(t, handler, "q=astrolabe")
	if every.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q: no embedder is configured", every.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	wantEvery := []string{"ask", "comment", "comment", "document", "issue"}
	if !slices.Equal(kindsPresent(every.Results), wantEvery) || every.Total != 5 || every.Reachable != 5 {
		t.Fatalf("no kind: kinds=%v total=%d reachable=%d, want %v, 5 and 5",
			kindsPresent(every.Results), every.Total, every.Reachable, wantEvery)
	}

	for kind, ids := range kindOf(corpus) {
		t.Run(kind, func(t *testing.T) {
			body := searchResponse(t, handler, "q=astrolabe&kind="+kind)
			hitKind := kind
			if kind == "message" {
				hitKind = "comment"
			}
			var found []string
			for _, result := range body.Results {
				if result.Kind != hitKind {
					t.Fatalf("kind=%s answers a %s hit %s", kind, result.Kind, result.ID)
				}
				found = append(found, result.ID)
			}
			if !slices.Equal(slices.Sorted(slices.Values(found)), slices.Sorted(slices.Values(ids))) {
				t.Fatalf("results = %v, want %v", found, ids)
			}
			if body.Total != len(ids) || body.Reachable != len(ids) || body.Limit != searchDefaultLimit || body.Offset != 0 {
				t.Fatalf("total=%d reachable=%d limit=%d offset=%d, want %d, %d, %d and 0",
					body.Total, body.Reachable, body.Limit, body.Offset, len(ids), len(ids), searchDefaultLimit)
			}
		})
	}
}

// A repeated kind names a set: both kinds' rows are ranked, counted and paged, and no other
// kind's are; the message kind names the comments.
func TestSearchByTwoKindsRanksBothAndNoOther(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	corpus := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")

	body := searchResponse(t, handler, "q=astrolabe&kind=issue&kind=message")
	want := []string{"comment", "comment", "issue"}
	if !slices.Equal(kindsPresent(body.Results), want) || body.Total != 3 || body.Reachable != 3 {
		t.Fatalf("kinds=%v total=%d reachable=%d, want %v, 3 and 3",
			kindsPresent(body.Results), body.Total, body.Reachable, want)
	}
	for _, id := range []string{corpus.issueKey, corpus.commentID, corpus.messageID} {
		if !slices.ContainsFunc(body.Results, func(result displaymodel.SearchResult) bool { return result.ID == id }) {
			t.Fatalf("results = %v, want %s among them", resultKinds(body.Results), id)
		}
	}
}

// The project, limit and offset rules are the ones the route has always had: a kind narrows what
// is ranked and nothing else. Two projects hold an issue matching the query, so the kind alone
// answers both, the project one, and limit and offset page the two in one order while total and
// reachable still count both.
func TestSearchByKindKeepsTheProjectLimitAndOffsetRules(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	first := seedKindSearchCorpus(t, handler, "KIND", "Astrolabe survey")
	second := seedKindSearchCorpus(t, handler, "OTHER", "Astrolabe census")

	both := searchResponse(t, handler, "q=astrolabe&kind=issue")
	if len(both.Results) != 2 || both.Total != 2 || both.Reachable != 2 {
		t.Fatalf("kind=issue over both projects: results=%d total=%d reachable=%d, want 2, 2 and 2",
			len(both.Results), both.Total, both.Reachable)
	}

	scoped := searchResponse(t, handler, "q=astrolabe&kind=issue&project=KIND")
	if len(scoped.Results) != 1 || scoped.Results[0].ID != first.issueKey || scoped.Total != 1 {
		t.Fatalf("kind=issue&project=KIND: results=%v total=%d, want only the issue %s",
			resultKinds(scoped.Results), scoped.Total, first.issueKey)
	}
	if scoped.Results[0].Owner.Key != first.issueKey {
		t.Fatalf("scoped hit owner = %#v, want %s", scoped.Results[0].Owner, first.issueKey)
	}

	page := func(offset int) displaymodel.SearchResponse {
		t.Helper()
		body := searchResponse(t, handler, fmt.Sprintf("q=astrolabe&kind=issue&limit=1&offset=%d", offset))
		if len(body.Results) != 1 || body.Total != 2 || body.Reachable != 2 || body.Limit != 1 || body.Offset != offset {
			t.Fatalf("offset %d: results=%d total=%d reachable=%d limit=%d offset=%d, want 1, 2, 2, 1 and %d",
				offset, len(body.Results), body.Total, body.Reachable, body.Limit, body.Offset, offset)
		}
		return body
	}
	walked := []string{page(0).Results[0].ID, page(1).Results[0].ID}
	slices.Sort(walked)
	wantWalked := []string{first.issueKey, second.issueKey}
	slices.Sort(wantWalked)
	if !slices.Equal(walked, wantWalked) {
		t.Fatalf("the two pages list %v, want the two issues %v", walked, wantWalked)
	}
	if past := searchResponse(t, handler, "q=astrolabe&kind=issue&limit=1&offset=2"); len(past.Results) != 0 || past.Total != 2 {
		t.Fatalf("offset past the kind's rows: results=%d total=%d, want none and 2", len(past.Results), past.Total)
	}
}

// The kind filter holds in the meaning path as it does in the degraded keyword path: the query
// shares no word with anything, so every hit here comes from a meaning leg, and a kind still
// leaves out the item of another kind the same query matches. The item beside the issue is a
// moved post, which the moved posts' arm finds by meaning (searchMovedCommentArm) as the comment
// with its id, and which the message kind names.
func TestSearchKindHoldsInTheMeaningPath(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "MEAN", title, spec)
	messageID := baseIssueMessage(t, database, issue.Key, "alice", "The rete turns freely again.")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+messageID, angledVector(0.9, 3))
	processAllPending(t, database, embedder)
	requireMovedPostCopied(t, database, messageID)

	every := searchResponse(t, handler, "q=wibbleflorp")
	if every.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", every.Degraded)
	}
	wantEvery := []string{"comment", "issue"}
	if !slices.Equal(kindsPresent(every.Results), wantEvery) || every.Total != 2 || every.Reachable != 2 {
		t.Fatalf("no kind: kinds=%v total=%d reachable=%d, want %v, 2 and 2",
			kindsPresent(every.Results), every.Total, every.Reachable, wantEvery)
	}

	only := searchResponse(t, handler, "q=wibbleflorp&kind=message")
	if only.Degraded != "" {
		t.Fatalf("kind=message Degraded = %q, want empty", only.Degraded)
	}
	if len(only.Results) != 1 || only.Results[0].Kind != "comment" || only.Results[0].ID != messageID {
		t.Fatalf("kind=message results = %#v, want the one moved post %s", only.Results, messageID)
	}
	if only.Total != 1 || only.Reachable != 1 {
		t.Fatalf("kind=message total=%d reachable=%d, want 1 and 1: the issue the query matches is left out",
			only.Total, only.Reachable)
	}
}

// A kind the index does not hold is refused by name, as a project that is not a project key is,
// rather than answering an empty page; a party and a component are read from their own routes. A
// query under two characters is refused for the query whatever the kind says.
func TestSearchRefusesAKindItDoesNotIndex(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	wantKindRefusal := "kind must be one of issue, document, comment, ask, message"

	for _, query := range []string{
		"q=astrolabe&kind=party",
		"q=astrolabe&kind=component",
		"q=astrolabe&kind=issue&kind=person",
		"q=astrolabe&kind=",
		"q=astrolabe&kind=Issue",
		"q=astrolabe&kind=issues",
	} {
		t.Run(query, func(t *testing.T) {
			response := searchRequest(t, handler, query)
			body := decodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || body.Error != wantKindRefusal {
				t.Fatalf("search %q: status=%d refusal=%+v, want 400 INVALID_QUERY %q", query, response.Code, body, wantKindRefusal)
			}
		})
	}

	response := searchRequest(t, handler, "q=a&kind=issue")
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" || body.Error != "q must be at least 2 characters" {
		t.Fatalf("one-character query with a kind: status=%d refusal=%+v, want 400 INVALID_QUERY for the query", response.Code, body)
	}
}

// The kind filter is literal SQL built from searchIndexedKinds alone - the kinds left out, named
// positively, which searchKindsCTE negates - and it binds nothing: the related-item check's
// derived statements number their own parameters on from search's, and a bound parameter here
// would renumber them. A set that leaves nothing out is the zero value, which is what a search
// naming no kind and every other caller of the run functions searches. The message kind names
// the comment kind, as every stored post is a comment.
func TestSearchKindFilterIsLiteralSQLThatBindsNothing(t *testing.T) {
	t.Parallel()
	cases := []struct {
		values []string
		kinds  searchKinds
		want   string
	}{
		{values: nil, kinds: 0, want: ""},
		{values: []string{"issue", "document", "comment", "ask", "message"}, kinds: 0, want: ""},
		{values: []string{"issue"}, want: "kind in ('document', 'comment', 'ask')"},
		{values: []string{"issue", "issue"}, want: "kind in ('document', 'comment', 'ask')"},
		{values: []string{"ask", "message"}, want: "kind in ('issue', 'document')"},
		{values: []string{"message"}, want: "kind in ('issue', 'document', 'ask')"},
	}
	for _, test := range cases {
		t.Run(strings.Join(test.values, ","), func(t *testing.T) {
			kinds, known := parseSearchKinds(test.values)
			if !known {
				t.Fatalf("parseSearchKinds(%v) refused known kinds", test.values)
			}
			if test.want == "" && kinds != test.kinds {
				t.Fatalf("parseSearchKinds(%v) = %d, want %d", test.values, kinds, test.kinds)
			}
			if got := kinds.exclusion(); got != test.want {
				t.Fatalf("exclusion = %q, want %q", got, test.want)
			}
		})
	}
	if got := searchNoKind.exclusion(); got != "kind in ('issue', 'document', 'comment', 'ask')" {
		t.Fatalf("searchNoKind's exclusion = %q, want every kind left out", got)
	}

	kinds, _ := parseSearchKinds([]string{"ask"})
	statements := kinds.statements()
	every := searchKinds(0).statements()
	// Binding nothing is read as binding what the unfiltered statement binds: the filter adds no
	// parameter of its own, whatever numbers the statement already carries.
	if got, want := highestParameter(statements.keyword), highestParameter(every.keyword); got != want {
		t.Fatalf("the keyword statement over one kind binds up to $%d, every kind's up to $%d", got, want)
	}
	for path := range searchBM25Paths {
		if got, want := highestParameter(statements.bm25Read[path]), highestParameter(every.bm25Read[path]); got != want {
			t.Fatalf("the bm25 read on path %d over one kind binds up to $%d, every kind's up to $%d", path, got, want)
		}
	}
	// The three meaning statements are the three project scopes, each over this set's kinds, so
	// each is compared with the unfiltered text of its own scope.
	meanings := [...][2]string{
		{statements.meaningEvery, every.meaningEvery},
		{statements.meaningScoped, every.meaningScoped},
		{statements.meaningJoined, every.meaningJoined},
	}
	for _, pair := range meanings {
		if got, want := highestParameter(pair[0]), highestParameter(pair[1]); got != want {
			t.Fatalf("a meaning statement over one kind binds up to $%d, its own scope up to $%d", got, want)
		}
		if !strings.Contains(pair[0], "kind in ('issue', 'document', 'comment')") {
			t.Fatal("a meaning statement does not carry the kinds it leaves out as literal SQL")
		}
	}
	if !strings.Contains(statements.keyword, "kind in ('issue', 'document', 'comment')") {
		t.Fatal("the keyword statement does not carry the kinds it leaves out as literal SQL")
	}
	// The bm25 read keeps the kinds the search asks for, so its depth is theirs alone.
	for path := range searchBM25Paths {
		if !strings.Contains(statements.bm25Read[path], "s.kind in ('ask')") {
			t.Fatalf("the bm25 read on path %d does not carry the kind it asks for as literal SQL", path)
		}
	}
	// The set that leaves nothing out runs the statements with no kind filter at all: statements()
	// builds every set the same way, and an empty exclusion writes none, so a search naming no kind
	// runs text that filters no kind, in each of the three scopes and its bm25 read.
	fields := every.fields()
	for _, text := range append(fields[:], searchStatementField{"bm25Read wide", every.bm25Read[searchBM25Wide]},
		searchStatementField{"bm25Read narrow", every.bm25Read[searchBM25Narrow]}) {
		if strings.Contains(text.text, "kind in (") {
			t.Fatalf("every kind's %s carries a kind filter", text.name)
		}
	}
}

// highestParameter is the largest $n a statement names, so two statements can be compared for
// what they bind without pinning a number this package's own statements may renumber.
func highestParameter(statement string) int {
	highest := 0
	for _, match := range regexp.MustCompile(`\$(\d+)`).FindAllStringSubmatch(statement, -1) {
		if number, err := strconv.Atoi(match[1]); err == nil && number > highest {
			highest = number
		}
	}
	return highest
}
