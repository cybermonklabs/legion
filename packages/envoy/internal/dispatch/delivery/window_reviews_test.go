package delivery

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"text/scanner"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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

func windowQueryFields(query string, path ...string) map[string]string {
	var scan scanner.Scanner
	scan.Init(strings.NewReader(query))
	scan.Mode = scanner.ScanIdents | scanner.ScanStrings
	scan.Whitespace |= 1 << ','
	skipGroup := func(open, close rune) rune {
		for depth := 1; depth > 0; {
			switch scan.Scan() {
			case open:
				depth++
			case close:
				depth--
			case scanner.EOF:
				return scanner.EOF
			}
		}
		return scan.Scan()
	}
	for token := scan.Scan(); token != '{'; {
		switch token {
		case scanner.EOF:
			return nil
		case '(':
			token = skipGroup('(', ')')
		default:
			token = scan.Scan()
		}
	}
	fields := map[string]string{}
	for token := scan.Scan(); token == scanner.Ident; {
		start, name := scan.Position.Offset, scan.TokenText()
		token = scan.Scan()
		if token == ':' {
			scan.Scan()
			token = scan.Scan()
		}
		if token == '(' {
			token = skipGroup('(', ')')
		}
		if token == '{' {
			token = skipGroup('{', '}')
		}
		fields[name] = query[start:scan.Position.Offset]
	}
	if len(path) > 0 {
		return windowQueryFields(fields[path[0]], path[1:]...)
	}
	return fields
}

func windowWritersPull(fields map[string]string, pull map[string]any, readers map[string]bool) map[string]any {
	if pull == nil {
		return nil
	}
	answered := make(map[string]any, len(pull))
	for field := range fields {
		if value, ok := pull[field]; ok {
			answered[field] = value
		}
	}
	if check, ok := answered["approvalCheck"].(map[string]any); ok && check != nil {
		answered["approvalCheck"] = windowApprovalCheckAnswered(fields["approvalCheck"], check)
	}
	if reviews, ok := answered["latestOpinionatedReviews"].(map[string]any); ok && reviews != nil {
		nodes, _ := reviews["nodes"].([]any)
		answered["latestOpinionatedReviews"] = map[string]any{"pageInfo": reviews["pageInfo"], "nodes": windowWritersOnly(fields["latestOpinionatedReviews"], nodes, readers)}
	}
	return answered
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
	pull := map[string]any{
		"number": 7, "potentialMergeCommit": nil, "readinessHead": "rollup",
		"state": "OPEN", "statusCheckRollup": "unaliased",
	}
	got := windowWritersPull(windowQueryFields(query, "repository", "p0"), pull, nil)
	merge, hasMerge := got["potentialMergeCommit"]
	if len(got) != 3 || got["number"] != 7 || got["readinessHead"] != "rollup" || !hasMerge || merge != nil {
		t.Fatalf("pull request projection = %v, want number, explicit null test merge and readinessHead", got)
	}
	sibling := windowWritersPull(windowQueryFields(query, "repository", "p1"), pull, nil)
	if len(sibling) != 1 || sibling["state"] != "OPEN" {
		t.Fatalf("sibling projection = %v, want state", sibling)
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
