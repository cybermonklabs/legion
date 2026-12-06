package delivery

// The merge window's evidence that a reviewer can write to the repository: every read of reviews
// asks GitHub for the writers' alone, and a review event's approval counts only once such a read
// returns it.

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
)

// windowWritersOnly is nodes, a page of reviews, as GitHub answers it to query: with
// writersOnly:true, without each review of an account in readers; without it, whole.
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

// windowWritersPull copies pull, omits an unrequested mergeable field, and applies
// windowWritersOnly to its requested latest opinions. It projects historical review fields,
// writer authority and states, with cursor-based pagination, without changing the fixture.
func windowWritersPull(query string, pull map[string]any, readers map[string]bool, cursor string) map[string]any {
	answered := maps.Clone(pull)
	asked := false
	for word := range strings.FieldsFuncSeq(query, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if word == "mergeable" {
			asked = true
			break
		}
	}
	if !asked {
		delete(answered, "mergeable")
	}
	reviews, _ := pull["latestOpinionatedReviews"].(map[string]any)
	if reviews != nil && strings.Contains(query, "latestOpinionatedReviews(") {
		nodes, _ := reviews["nodes"].([]any)
		answered["latestOpinionatedReviews"] = map[string]any{"pageInfo": reviews["pageInfo"], "nodes": windowWritersOnly(query, nodes, readers)}
	} else {
		delete(answered, "latestOpinionatedReviews")
	}
	if !strings.Contains(query, "reviews(first:") {
		delete(answered, "reviews")
		return answered
	}
	rawHistory, explicit := pull["reviews"]
	history, _ := rawHistory.(map[string]any)
	if explicit && history == nil {
		answered["reviews"] = nil
		return answered
	}
	if history == nil {
		history = reviews
	}
	if history == nil {
		return answered
	}
	_, selection, _ := strings.Cut(strings.Join(strings.Fields(query), ""), "reviews(first:")
	args, _, _ := strings.Cut(selection, ")")
	_, stateList, filtered := strings.Cut(args, "states:[")
	stateList, _, _ = strings.Cut(stateList, "]")
	states := strings.Split(stateList, ",")
	nodes, _ := history["nodes"].([]any)
	projected := make([]any, 0, len(nodes))
	for _, node := range nodes {
		review, _ := node.(map[string]any)
		if review == nil {
			projected = append(projected, nil)
			continue
		}
		if state, _ := review["state"].(string); filtered && !slices.Contains(states, state) {
			continue
		}
		review = maps.Clone(review)
		if strings.Contains(selection, "authorCanPushToRepository") {
			if _, set := review["authorCanPushToRepository"]; !set {
				author, _ := review["author"].(map[string]any)
				login, _ := author["login"].(string)
				review["authorCanPushToRepository"] = !readers[login]
			}
		} else {
			delete(review, "authorCanPushToRepository")
		}
		for _, field := range []string{"databaseId", "state", "submittedAt"} {
			if !strings.Contains(selection, field) {
				delete(review, field)
			}
		}
		if !strings.Contains(selection, "author{login}") {
			delete(review, "author")
		}
		if !strings.Contains(selection, "commit{oid}") {
			delete(review, "commit")
		}
		projected = append(projected, review)
	}
	page := history["pageInfo"]
	if len(projected) > 20 || strings.HasPrefix(cursor, "review-") {
		start, _ := strconv.Atoi(strings.TrimPrefix(cursor, "review-"))
		end := min(start+20, len(projected))
		page = map[string]any{"hasNextPage": end < len(projected), "endCursor": fmt.Sprintf("review-%d", end)}
		projected = projected[start:end]
	}
	answeredHistory := map[string]any{"nodes": projected}
	if strings.Contains(selection, "pageInfo{") {
		answeredHistory["pageInfo"] = page
	}
	answered["reviews"] = answeredHistory
	return answered
}

// windowReviewLines is every review ReadWindow answers of acme/widgets, as "#<n> <reviewer>
// <state>", in its order.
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

// windowReviewNode is reviewer's approval of #number at its head, review id, as GitHub answers it.
func windowReviewNode(reviewer string, number, id int) map[string]any {
	return map[string]any{"databaseId": id, "state": "APPROVED", "submittedAt": fmt.Sprintf("2026-01-01T00:%02d:00Z", id%60),
		"author": map[string]any{"login": reviewer}, "commit": map[string]any{"oid": fmt.Sprintf("head-%d", number)}}
}

// recordWindowApproval records author's submitted approval of acme/widgets#number at its head, as
// review id, through the intake.
func recordWindowApproval(t *testing.T, r *WindowReconcile, author string, number, id int) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"%d","head_sha":"head-%d","author":%q,"review_id":"%d","state":"approved","commit_id":"head-%d","submitted_at":"2026-01-01T00:%02d:00Z"}`,
		number, number, author, id, number, id%60)
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
		t.Fatal(err)
	}
}

// GitHub counts an approval only from an account that can write to the repository, and a public
// repository takes an approving review from any account. Each read of reviews asks GitHub for the
// writers' alone (windowReviewArgs), so mallory, who cannot write here, approves in vain on each
// of them: the first page of #7's reviews the search answers, a further page of them, and the
// direct read of #8, which only mallory's review event approved. Alice's approval of #7 counts.
// Negative control: a read without writersOnly:true is answered mallory's approval, which the
// reconcile then writes as a writer's.
func TestAnApprovalCountsOnlyFromAnAccountThatCanWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub)
	}{
		{"the search's first page of reviews", func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub) {
			seven := windowTestPull(7, "main")
			seven["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
				"nodes": []any{windowReviewNode("alice", 7, 7), windowReviewNode("mallory", 7, 71)}}
			fake.pulls = []map[string]any{seven}
		}},
		{"a further page of reviews", func(_ *testing.T, _ *WindowReconcile, fake *windowTestGitHub) {
			seven := windowTestPull(7, "main")
			seven["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-1"}
			fake.pulls, fake.nextReviews = []map[string]any{seven}, map[int][]any{7: {windowReviewNode("mallory", 7, 71)}}
		}},
		{"the direct read", func(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			recordWindowApproval(t, r, "mallory", 8, 81)
			eight := windowTestPull(8, "main")
			eight["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{windowReviewNode("mallory", 8, 81)}}
			fake.direct[8] = eight
		}},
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
		})
	}
}

// A review event proves no write access, so its approval counts only once a writers-only read of
// GitHub returns it. Until then ReadWindow answers no approval of #7. The event wakes that read
// (MergeWindowRefreshChannel); the refresh reads #7 directly, writers only, and alice's approval
// then counts, while mallory's, whose account cannot write here, is gone. Negative control: an
// event approval that counted at once would show both before the refresh.
func TestAReviewEventsApprovalCountsOnceAWritersOnlyReadReturnsIt(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	refresh := listenConn(t, t.Context(), r.pool, MergeWindowRefreshChannel)
	recordWindowApproval(t, r, "alice", 7, 1)
	recordWindowApproval(t, r, "mallory", 7, 2)
	if nextNotification(t, t.Context(), refresh, 2*time.Second) == nil {
		t.Fatal("an approval no writers-only read returned woke no refresh")
	}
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

// A refresh reads directly only an approval no writers-only read has returned: once the read of
// #7 returned alice's approval, the next refresh asks GitHub nothing.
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

// A dismissal an event delivers while the writers-only read of the approval it dismisses is in
// flight stands over that read, as every reconcile write stands back for an event that reached
// the row after its read began.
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

// Historical approvals record independent reads, not standing readiness. A complete import
// retains the first approved boundary, reconstructs dismissed origins and proves writer access.
func TestWindowApprovalHistory(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"full history", "comment replies do not exhaust approval history", "second page", "first approval dismissed", "dismissed request was not an approval", "later changes requested", "nonwriter first approval", "missing authority", "missing history", "history exceeds bound", "dismissal read refused", "older writer invalidates history", "first boundary survives missing old review"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			recordWindowApproval(t, r, "alice", 7, 30)
			first := windowReviewNode("bill", 7, 1)
			first["commit"] = map[string]any{"oid": "first-approved"}
			earlier := windowReviewNode("bill", 7, 2)
			earlier["commit"] = map[string]any{"oid": "earlier-read"}
			readonly := windowReviewNode("mallory", 7, 3)
			readonly["authorCanPushToRepository"] = false
			head := windowReviewNode("alice", 7, 30)
			pull := windowTestPull(7, "main")
			page := map[string]any{"hasNextPage": false}
			history := []any{first, earlier, readonly, head}
			pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": page, "nodes": []any{head}}
			wantFirst, wantIDs, refused := "first-approved", []int64{1, 2, 30}, false
			switch mode {
			case "comment replies do not exhaust approval history":
				seedLinkIssues(t, t.Context(), r.pool, 1)
				seedReadHead(t, t.Context(), r.pool, "acme/widgets", 7, "open", "LINK-1")
				comments := make([]any, 240)
				for i := range comments {
					comment := windowReviewNode("alice", 7, 100+i)
					comment["state"] = "COMMENTED"
					comments[i] = comment
				}
				history = append(comments, history...)
				// More than one filtered page also exercises the follow-up query's states.
				for i := range 21 {
					approval := windowReviewNode("bill", 7, 1000+i)
					approval["submittedAt"] = "2026-01-02T00:00:00Z"
					history = append(history, approval)
					wantIDs = append(wantIDs, int64(1000+i))
				}
			case "second page":
				pull["reviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "history-0"}, "nodes": []any{head}}
				fake.nextHistory = map[int][]any{7: {first, earlier, readonly}}
			case "first approval dismissed", "dismissed request was not an approval", "dismissal read refused":
				first["state"] = "DISMISSED"
				previous := "APPROVED"
				wantIDs = []int64{2, 30}
				if mode == "dismissed request was not an approval" {
					previous, wantFirst = "CHANGES_REQUESTED", "earlier-read"
				}
				fake.dismissals = map[int][]any{7: {map[string]any{"previousReviewState": previous, "review": map[string]any{"databaseId": 1}}}}
				fake.dismissalsRefused, refused = mode == "dismissal read refused", mode == "dismissal read refused"
			case "later changes requested":
				changes := windowReviewNode("bill", 7, 31)
				changes["state"] = "CHANGES_REQUESTED"
				pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": page, "nodes": []any{head, changes}}
				history = append(history, changes)
			case "nonwriter first approval":
				first["authorCanPushToRepository"] = false
				wantIDs = []int64{2, 30}
			case "missing authority":
				earlier["authorCanPushToRepository"], refused = nil, true
			case "missing history":
				pull["reviews"], refused = nil, true
			case "history exceeds bound":
				pull["reviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "history-0"}, "nodes": history}
				fake.endlessHistory, refused = true, true
			}
			if _, explicit := pull["reviews"]; !explicit {
				pull["reviews"] = map[string]any{"pageInfo": page, "nodes": history}
			}
			fake.pulls, fake.direct[7] = []map[string]any{pull}, pull
			err := r.Pass(t.Context())
			if refused {
				if err == nil || !windowReviewsUnread(t, r, "acme/widgets", 7) {
					t.Fatalf("incomplete history was accepted: err=%v unread=%t", err, windowReviewsUnread(t, r, "acme/widgets", 7))
				}
				if mode == "history exceeds bound" && fake.historyPages != windowReviewPages-1 {
					t.Fatalf("read %d further history pages, want %d", fake.historyPages, windowReviewPages-1)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			read := func() {
				t.Helper()
				s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
				if err != nil || len(s.PullRequests) != 1 {
					t.Fatalf("history snapshot = %+v (%v)", s, err)
				}
				p := s.PullRequests[0]
				ids := make([]int64, 0, len(p.ApprovalReads))
				for _, approval := range p.ApprovalReads {
					ids = append(ids, approval.ReviewID)
				}
				slices.Sort(ids)
				if p.FirstApproved != wantFirst || !slices.Equal(ids, wantIDs) || len(p.Approvals) != 1 || p.Approvals[0].ReviewID != 30 {
					t.Fatalf("history first=%q reads=%v standing=%+v, want first=%q reads=%v and only the head approval", p.FirstApproved, ids, p.Approvals, wantFirst, wantIDs)
				}
			}
			read()
			if mode == "comment replies do not exhaust approval history" {
				if fake.historyPages != 1 {
					t.Fatalf("read %d further approval pages, want 1", fake.historyPages)
				}
				requireVerdicts(t, "after reading approvals among 240 comment replies", windowVerdicts(t, t.Context(), r.pool),
					map[string]string{"head-7": windowFree(7)})
			}
			switch mode {
			case "older writer invalidates history":
				if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set updated_at = updated_at + interval '1 microsecond' where repo = 'acme/widgets' and number = 7`); err != nil {
					t.Fatal(err)
				}
				s, err := windowAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", time.Now())
				if err != nil || len(s.PullRequests) != 1 || s.PullRequests[0].ApprovalReads != nil {
					t.Fatalf("an older writer certified stale history: %+v (%v)", s, err)
				}
				if err := r.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				read()
			case "first boundary survives missing old review":
				fake.mu.Lock()
				pull["reviews"] = map[string]any{"pageInfo": page, "nodes": []any{earlier, readonly, head}}
				fake.mu.Unlock()
				wantIDs = []int64{2, 30}
				if err := r.Pass(t.Context()); err != nil {
					t.Fatal(err)
				}
				read()
			}
		})
	}
}
