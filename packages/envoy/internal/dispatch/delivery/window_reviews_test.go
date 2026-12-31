package delivery

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/scanner"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func windowWritersOnly(query string, nodes []any, readers map[string]bool) []any {
	if !strings.Contains(query, "writersOnly:true") {
		return nodes
	}
	kept := []any{}
	for _, node := range nodes {
		review, _ := node.(map[string]any)
		author, _ := review["author"].(map[string]any)
		if login, _ := author["login"].(string); readers[login] {
			continue
		}
		kept = append(kept, node)
	}
	return kept
}

type windowQuerySelection []windowQueryField

type windowQueryField struct {
	name, responseName, onType, text string
	children                         windowQuerySelection
}

type windowQueryParser struct {
	source string
	scan   scanner.Scanner
	token  rune
	err    error
}

func parseWindowQuery(source string) (windowQuerySelection, error) {
	p := windowQueryParser{source: source}
	p.scan.Init(strings.NewReader(source))
	p.scan.Mode = scanner.ScanIdents | scanner.ScanStrings
	p.scan.Whitespace |= 1 << ','
	p.scan.Error = func(_ *scanner.Scanner, message string) { p.fail(message) }
	p.next()
	if p.token == scanner.Ident && p.scan.TokenText() == "query" {
		p.next()
		if p.token == scanner.Ident {
			p.next()
		}
		p.arguments()
	}
	selection := p.selection()
	if p.token != scanner.EOF {
		p.fail("expected end of query")
	}
	return selection, p.err
}

func (p *windowQueryParser) fail(message string) {
	if p.err == nil {
		p.err = fmt.Errorf("fixture GraphQL at %s: %s, got %q", p.scan.Position, message, p.scan.TokenText())
	}
}

func (p *windowQueryParser) next() {
	p.token = p.scan.Scan()
	switch p.token {
	case '@':
		p.fail("directives are unsupported")
	case '#':
		p.fail("comments are unsupported")
	}
}

func (p *windowQueryParser) consume(token rune) bool {
	if p.token != token {
		p.fail("expected " + scanner.TokenString(token))
		return false
	}
	p.next()
	return p.err == nil
}

func (p *windowQueryParser) name() string {
	name := p.scan.TokenText()
	if !p.consume(scanner.Ident) {
		return ""
	}
	return name
}

func (p *windowQueryParser) arguments() {
	if p.token != '(' {
		return
	}
	p.next()
	for depth := 1; p.err == nil && depth > 0; p.next() {
		switch p.token {
		case '(':
			depth++
		case ')':
			depth--
		case scanner.EOF:
			p.fail("unterminated arguments")
		}
	}
}

func (p *windowQueryParser) selection() windowQuerySelection {
	if !p.consume('{') {
		return nil
	}
	var fields windowQuerySelection
	for p.err == nil && p.token != '}' {
		start := p.scan.Position.Offset
		var field windowQueryField
		if p.token == '.' {
			if !p.consume('.') || !p.consume('.') || !p.consume('.') || p.name() != "on" {
				p.fail("only inline fragments with a type condition are supported")
				break
			}
			field.onType = p.name()
			field.children = p.selection()
		} else {
			field.responseName = p.name()
			field.name = field.responseName
			if p.token == ':' {
				p.next()
				field.name = p.name()
			}
			p.arguments()
			if p.token == '{' {
				field.children = p.selection()
			}
		}
		if p.err == nil {
			field.text = p.source[start:p.scan.Position.Offset]
			fields = append(fields, field)
		}
	}
	p.consume('}')
	return fields
}

func windowFixtureQuery(t *testing.T, w http.ResponseWriter, source string) windowQuerySelection {
	t.Helper()
	selection, err := parseWindowQuery(source)
	if err != nil {
		t.Error(err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil
	}
	return selection
}

func (s windowQuerySelection) field(name string) windowQueryField {
	for _, field := range s {
		if field.responseName == name {
			return field
		}
	}
	return windowQueryField{}
}

func (s windowQuerySelection) at(path ...string) windowQuerySelection {
	for _, name := range path {
		s = s.field(name).children
	}
	return s
}

func (s windowQuerySelection) selectedFields(object map[string]any, fields map[string]windowQueryField) {
	for _, field := range s {
		if field.onType != "" {
			if field.onType == object["__typename"] || field.onType == "Node" && object["id"] != nil {
				field.children.selectedFields(object, fields)
			}
			continue
		}
		if prior, exists := fields[field.responseName]; exists {
			field.children = slices.Concat(prior.children, field.children)
		}
		fields[field.responseName] = field
	}
}

func (s windowQuerySelection) projectObject(object map[string]any, readers map[string]bool) map[string]any {
	if object == nil {
		return nil
	}
	fields := make(map[string]windowQueryField, len(s))
	s.selectedFields(object, fields)
	answered := make(map[string]any, len(fields))
	for _, field := range fields {
		value, present := object[field.name]
		if !present {
			continue
		}
		value = windowFixtureFieldValue(field, value, readers)
		answered[field.responseName] = field.children.project(value, readers)
	}
	return answered
}

func windowFixtureFieldValue(field windowQueryField, value any, readers map[string]bool) any {
	record, _ := value.(map[string]any)
	nodes, ok := record["nodes"].([]any)
	if !ok {
		return value
	}
	switch field.name {
	case "checkSuites", "checkRuns":
		nodes = windowApprovalCheckNodes(field.text, field.name, nodes)
	case "latestOpinionatedReviews":
		nodes = windowWritersOnly(field.text, nodes, readers)
	default:
		return value
	}
	filtered := maps.Clone(record)
	filtered["nodes"] = nodes
	return filtered
}

func (s windowQuerySelection) project(value any, readers map[string]bool) any {
	switch value := value.(type) {
	case map[string]any:
		return s.projectObject(value, readers)
	case []any:
		answered := slices.Clone(value)
		for i, node := range value {
			answered[i] = s.project(node, readers)
		}
		return answered
	case []map[string]any:
		answered := slices.Clone(value)
		for i, node := range value {
			answered[i] = s.projectObject(node, readers)
		}
		return answered
	default:
		return value
	}
}

func TestWindowFixtureProjectsPullRequestFields(t *testing.T) {
	query := `query {
		repository(owner:"acme",name:"widgets") {
			p0:pullRequest(number:7) {
				number potentialMergeCommit{oid}
				readinessHead:statusCheckRollup{contexts{nodes{... on StatusContext{state}}}}
			}
			p1:pullRequest(number:8) { state }
		}
	}`
	fields, err := parseWindowQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	pull := map[string]any{
		"number": 7, "potentialMergeCommit": nil, "state": "OPEN", "readinessHead": "wrong source",
		"statusCheckRollup": map[string]any{"contexts": map[string]any{"nodes": []any{
			map[string]any{"__typename": "StatusContext", "state": "SUCCESS", "id": "unselected"},
			map[string]any{"__typename": "CheckRun", "state": "wrong type"},
		}}},
	}
	got := fields.at("repository", "p0").projectObject(pull, nil)
	want := `{"number":7,"potentialMergeCommit":null,"readinessHead":{"contexts":{"nodes":[{"state":"SUCCESS"},{}]}}}`
	encoded, err := json.Marshal(got)
	if err != nil || string(encoded) != want {
		t.Fatalf("pull request projection = %v, want number, explicit null test merge and readinessHead", got)
	}
	sibling := fields.at("repository", "p1").projectObject(pull, nil)
	if len(sibling) != 1 || sibling["state"] != "OPEN" {
		t.Fatalf("sibling projection = %v, want state", sibling)
	}
}

func TestWindowFixtureProjectsNestedFieldsAndAliases(t *testing.T) {
	query := `query{repository{p0:pullRequest(number:7){
		state:mergeable baseRef{target{oid}} baseRef{target{short:oid}} labels{edges{item:node{name}}}
	}}}`
	pull := map[string]any{
		"state": "OPEN", "mergeable": "MERGEABLE",
		"baseRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base", "message": "extra"}},
		"labels": map[string]any{"edges": []any{
			map[string]any{"cursor": "next", "node": map[string]any{"name": "ready", "color": "green"}},
			nil,
		}},
	}
	fields, err := parseWindowQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	got := fields.at("repository", "p0").projectObject(pull, nil)
	if got["state"] != "MERGEABLE" {
		t.Errorf("alias state = %v, want source field mergeable", got["state"])
	}
	want := `{"baseRef":{"target":{"oid":"base","short":"base"}},"labels":{"edges":[{"item":{"name":"ready"}},null]},"state":"MERGEABLE"}`
	encoded, err := json.Marshal(got)
	if err != nil || string(encoded) != want {
		t.Errorf("nested projection = %s (%v), want %s", encoded, err, want)
	}
	for _, sample := range []struct{ query, errorText string }{
		{`{pullRequest{number ...Other state}}`, "only inline fragments"},
		{`{pullRequest{number @skip(if:true) state}}`, "directives are unsupported"},
		{"{pullRequest{number # skipped\n state}}", "comments are unsupported"},
	} {
		if _, err := parseWindowQuery(sample.query); err == nil || !strings.Contains(err.Error(), sample.errorText) {
			t.Errorf("parse %q: %v, want %q", sample.query, err, sample.errorText)
		}
	}
}

func windowReviewLines(t *testing.T, r *WindowReconcile) []string {
	t.Helper()
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	var lines []string
	for _, p := range read.PullRequests {
		for _, review := range p.Reviews {
			lines = append(lines, fmt.Sprintf("#%d %s %s", p.Head.Number, review.Reviewer, review.State))
		}
	}
	return lines
}

func windowReviewNode(reviewer string, number, id int) map[string]any {
	return map[string]any{"databaseId": id, "state": "APPROVED", "submittedAt": fmt.Sprintf("2026-01-01T00:%02d:00Z", id%60),
		"author": map[string]any{"login": reviewer}, "commit": map[string]any{"oid": fmt.Sprintf("head-%d", number)}}
}

func recordWindowApproval(t *testing.T, r *WindowReconcile, author string, number, id int) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"%d","head_sha":"head-%d","author":%q,"review_id":"%d","state":"approved","commit_id":"head-%d","submitted_at":"2026-01-01T00:%02d:00Z"}`,
		number, number, author, id, number, id%60)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
		t.Fatal(err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnApprovalCountsOnlyFromAnAccountThatCanWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		setup       func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub)
		wantNoFacts bool
	}{
		{"the list's first page of reviews", func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub) {
			seven := windowTestPull(7, "main")
			seven["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{windowReviewNode("alice", 7, 7), windowReviewNode("mallory", 7, 71)}}
			fake.pulls = []map[string]any{seven}
		}, false},
		{"a further page of reviews", func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub) {
			seven := windowTestPull(7, "main")
			seven["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-1"}
			fake.pulls, fake.nextReviews = []map[string]any{seven}, map[int][]any{7: {windowReviewNode("mallory", 7, 71)}}
		}, false},
		{"the list without a writer's approval", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			eight := windowTestPull(8, "main")
			eight["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{windowReviewNode("mallory", 8, 81)}}
			fake.pulls = append(fake.pulls, eight)
		}, true},
		{"the direct read", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			recordWindowApproval(t, r, "mallory", 8, 81)
			eight := windowTestPull(8, "main")
			eight["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{windowReviewNode("mallory", 8, 81)}}
			fake.direct[8] = eight
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			fake.mu.Lock()
			fake.readers = map[string]bool{"mallory": true}
			row.setup(t, r, fake)
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
				t.Fatalf("ReadWindow's reviews after the pass = %q, want %q: mallory cannot write here", got, want)
			}
			var kept int
			if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews where reviewer = 'mallory'`).Scan(&kept); err != nil || kept != 0 {
				t.Fatalf("%d rows keep mallory's approval (%v), want none", kept, err)
			}
			if row.wantNoFacts {
				if got := factsRow(t, r, 8); got != "" {
					t.Fatalf("#8's facts = %q, want no row: its only approving reviewer cannot write here", got)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReviewEventsApprovalCountsOnceAWritersOnlyReadReturnsIt(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	refresh := listenConn(t, t.Context(), r.pool, MergeWindowRefreshChannel)
	recordWindowApproval(t, r, "alice", 7, 1)
	recordWindowApproval(t, r, "mallory", 7, 2)
	nextNotification(t, refresh, "the refresh an unconfirmed approval wakes")
	if got := windowReviewLines(t, r); len(got) != 0 {
		t.Fatalf("ReadWindow's reviews after the review events = %q, want none before a writers-only read", got)
	}
	answered := windowTestPull(7, "main")
	answered["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
		"nodes": []any{windowReviewNode("alice", 7, 1), windowReviewNode("mallory", 7, 2)}}
	fake.mu.Lock()
	fake.pulls, fake.readers, fake.direct[7] = nil, map[string]bool{"mallory": true}, answered
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the writers-only read = %q, want %q", got, want)
	}
}

func TestAnUnconfirmedApprovalNamesItsCause(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 1)
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range read.PullRequests {
		if p.Head.Number != 7 {
			continue
		}
		if p.Facts == nil || !slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
			t.Fatalf("#7's facts = %+v; want its reviews unread", p.Facts)
		}
		if cause := p.Facts.UnreadCauses[mergewindow.UnreadReviews]; !strings.Contains(cause, "alice") || !strings.Contains(cause, "no writers-only read") {
			t.Fatalf("#7's reviews are unread with the cause %q; want it to name alice's approval that no writers-only read has returned", cause)
		}
		return
	}
	t.Fatal("ReadWindow answered no #7")
}

// If this test fails because it is brittle, delete it.
func TestAFencedListWriteIsReadAgainDirectlyInThePass(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	recordWindowApproval(t, r, "bob", 7, 8)
	fake.mu.Lock()
	fake.pulls, fake.directRefused = nil, true
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err == nil {
		t.Fatal("the refresh whose direct read GitHub refused returned no error")
	}
	if got := factsRow(t, r, 7); !strings.Contains(got, "unread=[reviews]") {
		t.Fatalf("#7's facts after the refused refresh = %s, want its reviews unread", got)
	}
	both := windowTestPull(7, "main")
	reviews := both["latestOpinionatedReviews"].(map[string]any)
	reviews["nodes"] = append(reviews["nodes"].([]any), map[string]any{"databaseId": 8, "state": "APPROVED", "submittedAt": "2026-01-01T00:08:00Z",
		"author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-7"}})
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.directRefused = []map[string]any{both}, both, false
	fake.beforeList = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the pass whose list read of #7 was fenced off: %v", err)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED", "#7 bob APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the pass = %q, want %q", got, want)
	}
	if got := factsRow(t, r, 7); strings.Contains(got, "reviews") {
		t.Fatalf("#7's facts after the pass = %s, want its reviews read", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFencedListWriteWhoseReviewsAreReadIsLeftToTheRefresh(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	recordWindowApproval(t, r, "bob", 7, 8)
	both := windowTestPull(7, "main")
	reviews := both["latestOpinionatedReviews"].(map[string]any)
	reviews["nodes"] = append(reviews["nodes"].([]any), windowReviewNode("bob", 7, 8))
	fake.mu.Lock()
	fake.pulls, fake.direct[7], fake.directRefused = []map[string]any{both}, both, true
	fake.beforeList = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"pr","action":"labeled","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	_ = r.Pass(t.Context())
	if got := factsRow(t, r, 7); strings.Contains(got, "reviews") {
		t.Fatalf("#7's facts after the pass whose list read of #7 was fenced off = %s, want its reviews not marked unread", got)
	}
	fake.mu.Lock()
	fake.directRefused = false
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got, want := windowReviewLines(t, r), []string{"#7 alice APPROVED", "#7 bob APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews after the refresh = %q, want %q", got, want)
	}
}

func TestARefreshReadsNoApprovalAWritersOnlyReadReturned(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 7)
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, windowTestPull(7, "main")
	fake.mu.Unlock()
	for range 2 {
		if err := r.Refresh(t.Context()); err != nil {
			t.Fatalf("Refresh: %v", err)
		}
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.directReads != 1 {
		t.Fatalf("two refreshes made %d direct reads, want 1: the second had no approval left to read", fake.directReads)
	}
}

func TestADismissalDuringTheWritersOnlyReadStands(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 3)
	answered := windowTestPull(7, "main")
	answered["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{windowReviewNode("alice", 7, 3)}}
	fake.mu.Lock()
	fake.pulls, fake.direct[7] = nil, answered
	fake.beforeDirect = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"review","action":"dismissed","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"alice","review_id":"3","state":"dismissed","commit_id":"head-7","submitted_at":"2026-01-01T00:03:00Z"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := windowReviewLines(t, r); len(got) != 0 {
		t.Fatalf("ReadWindow's reviews after a dismissal during the read = %q, want none: the dismissal stands", got)
	}
	var row string
	if err := r.pool.QueryRow(t.Context(), `select review_id || ' ' || state from pull_request_reviews where repo = 'acme/widgets' and number = 7 and reviewer = 'alice'`).Scan(&row); err != nil || row != "3 DISMISSED" {
		t.Fatalf("alice's row after a dismissal during the read = %q (%v), want 3 DISMISSED", row, err)
	}
}

func TestANonadvancingOpinionCursorLeavesOnlyItsReviewsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	recordWindowApproval(t, r, "alice", 7, 30)
	pull := windowTestPull(7, "main")
	pull["latestOpinionatedReviews"] = map[string]any{
		"pageInfo": map[string]any{"hasNextPage": true},
		"nodes":    []any{windowReviewNode("alice", 7, 30)},
	}
	seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
	fake.mu.Lock()
	fake.pulls = []map[string]any{pull, windowTestPull(8, "main")}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if !windowReviewsUnread(t, r, "acme/widgets", 7) {
		t.Fatal("#7's incomplete reviews are not unread")
	}
	if got, want := windowReviewLines(t, r), []string{"#8 alice APPROVED"}; !slices.Equal(got, want) {
		t.Fatalf("ReadWindow's reviews = %q, want %q from the later subject", got, want)
	}
	var recorded int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_repositories where repo = 'acme/widgets'`).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("%d complete reads recorded (%v), want 1", recorded, err)
	}
}
