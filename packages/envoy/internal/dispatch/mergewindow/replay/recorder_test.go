package replay

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// recSHA is a commit SHA of one repeated digit.
func recSHA(c byte) string { return strings.Repeat(string(c), 40) }

// ts is at(d) as GitHub and Dispatch write it.
func ts(d time.Duration) string { return stamp(at(d)) }

// The recorder fixture's commits: the heads of #1 (h1, h2), #2 (h3, h4, h6; h5 is the before of
// the push that breaks its chain) and #3 (h7), and the default branch's (m00, m0, m1); and the
// heads of #4, which forkFour adds (fk1 to fk5).
var (
	h1, h2, h3, h4, h5, h6, h7 = recSHA('1'), recSHA('2'), recSHA('3'), recSHA('4'), recSHA('5'), recSHA('6'), recSHA('7')
	m00, m0, m1                = recSHA('8'), recSHA('a'), recSHA('b')
	fk1, fk2, fk3, fk4, fk5    = recSHA('c'), recSHA('d'), recSHA('e'), recSHA('f'), recSHA('9')
)

// recorderReadAt is when the fixture's recorder reads, and recorderReset the rate limit's reset.
var (
	recorderReadAt = at(2 * time.Hour)
	recorderReset  = at(3 * time.Hour)
)

// fakeNotFound is an answer of a fake reader that is Dispatch's 404.
type fakeNotFound struct{}

// restAnswer is a REST page and the path of the page after it.
type restAnswer struct {
	body any
	next string
}

// recorderFake is GitHub and Dispatch as the recorder fixture holds them: each answer by its key
// (the operation or route and its variables, as GraphQL, REST and Get spell it), each key failing
// fail[key] times before it answers, and every read counted.
type recorderFake struct {
	t        *testing.T
	graphQL  map[string]any
	limits   map[string]map[string]any
	commits  map[string]any
	rest     map[string]restAnswer
	dispatch map[string]any
	fail     map[string]int
	sent     map[string]int
	// dispatchReads is the path of each Dispatch read, in order.
	dispatchReads []string
	// refuseWideChecks makes a query of the check runs of more than one head fail, as GitHub
	// refuses one that is too large ("Resource limits for this query exceeded").
	refuseWideChecks bool
}

var operationName = regexp.MustCompile(`^query (\w+)\(`)

// take counts a read of key and answers its failure, where one is left.
func (f *recorderFake) take(key string) error {
	f.sent[key]++
	if f.fail[key] > 0 {
		f.fail[key]--
		return fmt.Errorf("the fake fails %s", key)
	}
	return nil
}

func (f *recorderFake) GraphQL(_ context.Context, query string, variables map[string]any) (json.RawMessage, error) {
	op := operationName.FindStringSubmatch(query)
	if op == nil {
		f.t.Errorf("a GraphQL query names no operation: %s", query)
		return nil, errors.New("no operation")
	}
	if !strings.Contains(query, "rateLimit{cost limit remaining resetAt}") {
		f.t.Errorf("the query %s selects no rateLimit", op[1])
	}
	var key string
	switch op[1] {
	case "RecorderPulls":
		// A nil states is sent as null, which reads every state.
		states, _ := json.Marshal(variables["states"])
		key = fmt.Sprintf("pulls|%s|%v", states, variables["after"])
	case "RecorderSearch":
		key = fmt.Sprintf("search|%v|%v", variables["q"], variables["after"])
	case "RecorderPull":
		key = fmt.Sprintf("pull|%v", variables["number"])
	case "RecorderWriters", "RecorderReviews", "RecorderTimeline":
		key = fmt.Sprintf("%s|%v|%v", op[1], variables["number"], variables["after"])
		if op[1] == "RecorderTimeline" && !strings.Contains(query, "itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT") {
			f.t.Errorf("a page of the timeline does not send its itemTypes again: %s", query)
		}
		if op[1] == "RecorderWriters" && !strings.Contains(query, "writersOnly:true") {
			f.t.Errorf("a page of the writers does not send writersOnly again: %s", query)
		}
	case "RecorderCommits":
		key = fmt.Sprintf("commits|%v|%v", variables["number"], variables["after"])
		if !f.fork(variables["number"]) && !f.headBreak(variables["number"]) {
			f.t.Errorf("the recorder read the commits of #%v, which is no fork's pull request and whose branch's activity does not break", variables["number"])
		}
		if !strings.Contains(query, "commits(first:100,after:$after)") || !strings.Contains(query, "checkSuites(first:10)") {
			f.t.Errorf("the commits query does not page the commits by 100 with ten check suites of each: %s", query)
		}
	case "RecorderCommitSuites":
		key = fmt.Sprintf("commitSuites|%v", variables["oid"])
		if !strings.Contains(query, "object(oid:$oid){...on Commit{committedDate checkSuites(first:10){pageInfo{hasNextPage} nodes{createdAt workflowRun{event}}}}}") {
			f.t.Errorf("the commit suites query does not select committedDate and ten check suites by oid: %s", query)
		}
	case "RecorderHistory":
		key = fmt.Sprintf("history|%v|%v", variables["oid"], variables["after"])
		if !strings.Contains(query, "object(oid:$oid){...on Commit{history(first:100,after:$after)") || !strings.Contains(query, "parents(first:2){nodes{oid}}") {
			f.t.Errorf("the history query does not page a commit's history by 100 with the parents of each: %s", query)
		}
	case "RecorderChecks":
		key = "checks"
		if f.refuseWideChecks && strings.Count(query, ":object(oid:") > 1 {
			f.sent[key]++
			return nil, errors.New("Resource limits for this query exceeded")
		}
	}
	if err := f.take(key); err != nil {
		return nil, err
	}
	limit := map[string]any{"cost": 1, "limit": 5000, "remaining": 4900, "resetAt": stamp(recorderReset)}
	maps.Copy(limit, f.limits[key])
	data := map[string]any{"rateLimit": limit}
	if key == "checks" {
		if !strings.Contains(query, `checkName:"ci"`) {
			f.t.Errorf("the check runs query reads no run of the required check ci: %s", query)
		}
		repository := map[string]any{}
		for _, m := range regexp.MustCompile(`c(\d+):object\(oid:"([0-9a-f]{40})"\)`).FindAllStringSubmatch(query, -1) {
			repository["c"+m[1]] = f.commits[m[2]]
		}
		data["repository"] = repository
		return json.Marshal(data)
	}
	answer, ok := f.graphQL[key]
	if !ok {
		f.t.Errorf("unexpected GitHub query %s", key)
		return nil, fmt.Errorf("unexpected GitHub query %s", key)
	}
	maps.Copy(data, answer.(map[string]any))
	return json.Marshal(data)
}

// pullDetail is the fixture's pull request n as its own query answers it.
func (f *recorderFake) pullDetail(n any) map[string]any {
	answer, _ := f.graphQL[fmt.Sprintf("pull|%v", n)].(map[string]any)
	repository, _ := answer["repository"].(map[string]any)
	pull, _ := repository["pullRequest"].(map[string]any)
	return pull
}

// fork is whether the fixture's pull request n is a fork's, as its own query answers it.
func (f *recorderFake) fork(n any) bool {
	return f.pullDetail(n)["isCrossRepository"] == true
}

// headBreak is whether the repository activity of the fixture's pull request n's branch breaks:
// an item on the branch moves it from a commit the item before it did not leave it at.
func (f *recorderFake) headBreak(n any) bool {
	ref := fmt.Sprintf("refs/heads/%v", f.pullDetail(n)["headRefName"])
	var chain []map[string]any // newest first, as the activity answers it
	seen := map[string]bool{}
	for path := activityPage1; !seen[path]; {
		seen[path] = true
		answer, ok := f.rest[path]
		if !ok {
			break
		}
		for _, it := range answer.body.([]any) {
			if a := it.(map[string]any); a["ref"] == ref {
				chain = append(chain, a)
			}
		}
		path = answer.next
	}
	for k := 1; k < len(chain); k++ {
		if chain[k-1]["before"] != chain[k]["after"] {
			return true
		}
	}
	return false
}

func (f *recorderFake) REST(_ context.Context, path string) (json.RawMessage, string, error) {
	if err := f.take(path); err != nil {
		return nil, "", err
	}
	answer, ok := f.rest[path]
	if !ok {
		f.t.Errorf("unexpected GitHub GET %s", path)
		return nil, "", fmt.Errorf("unexpected GitHub GET %s", path)
	}
	body, err := json.Marshal(answer.body)
	return body, answer.next, err
}

// dispatchEventsPath is the route of an issue's event log, the one issue route the recorder
// reads.
var dispatchEventsPath = regexp.MustCompile(`^/api/v1/issues/([A-Z][A-Z0-9]*-[0-9]+)/events$`)

// Get answers a Dispatch read, and fails the test on any that is not the events route of an
// issue, the projects or the resolve of a pull request, or that sends as_of.
func (f *recorderFake) Get(_ context.Context, path string) (json.RawMessage, error) {
	f.dispatchReads = append(f.dispatchReads, path)
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	var key string
	switch events := dispatchEventsPath.FindStringSubmatch(u.Path); {
	case q.Has("as_of"):
		f.t.Errorf("the recorder sent as_of to Dispatch: %s", path)
		return nil, fmt.Errorf("Dispatch GET %s sends as_of", path)
	case u.Path == "/api/v1/issues/resolve":
		if len(q) != 1 {
			f.t.Errorf("a resolve read %s sends more than its ref", path)
		}
		key = "resolve|" + q.Get("ref")
	case u.Path == "/api/v1/projects":
		if len(q) != 0 {
			f.t.Errorf("the projects read %s sends a query", path)
		}
		key = "projects"
	case events != nil:
		key = "events|" + events[1] + "|" + q.Get("after")
		excluded := strings.Split(q.Get("exclude_types"), ",")
		if q.Get("order") != "asc" || q.Get("limit") != "200" || len(excluded) > 50 {
			f.t.Errorf("an event read %s is not ordered asc by 200 with at most 50 excluded types", path)
		}
		for _, kind := range excluded {
			if _, known := slices.BinarySearch(contracts.DispatchEventTypes, kind); !known || slices.Contains(issueStateEvents, kind) || kind == delivery.AttributionEventType {
				f.t.Errorf("an event read excludes %q, which Dispatch refuses or the recorder reads", kind)
			}
		}
	default:
		f.t.Errorf("the recorder read Dispatch by %s, which is none of the events, projects and resolve routes", path)
		return nil, fmt.Errorf("unexpected Dispatch GET %s", path)
	}
	if err := f.take(key); err != nil {
		return nil, err
	}
	answer, ok := f.dispatch[key]
	switch {
	case !ok:
		f.t.Errorf("unexpected Dispatch GET %s (%s)", path, key)
		return nil, fmt.Errorf("unexpected Dispatch GET %s", path)
	case answer == fakeNotFound{}:
		return nil, fmt.Errorf("dispatch answers 404 to %s: %w", path, ErrNotFound)
	}
	return json.Marshal(answer)
}

// pullNode is a pull request as the population walks answer it.
func pullNode(n int, title, head, headSHA, headRepo string, created, updated time.Duration, closed, merged *time.Duration, merge string) map[string]any {
	node := map[string]any{"number": n, "url": fmt.Sprintf("https://github.com/o/r/pull/%d", n), "title": title,
		"createdAt": ts(created), "updatedAt": ts(updated), "closedAt": nil, "mergedAt": nil, "headRefName": head,
		"headRefOid": headSHA, "baseRefName": "main", "isDraft": false, "isCrossRepository": headRepo != "o/r",
		"headRepository": map[string]any{"nameWithOwner": headRepo}, "mergeCommit": nil}
	if closed != nil {
		node["closedAt"] = ts(*closed)
	}
	if merged != nil {
		node["mergedAt"], node["mergeCommit"] = ts(*merged), map[string]any{"oid": merge}
	}
	return node
}

// detail is node with what the pull request's own query adds.
func detail(node map[string]any, body string, writers []string, reviews, timeline map[string]any) map[string]any {
	d := maps.Clone(node)
	nodes := []any{}
	for _, w := range writers {
		nodes = append(nodes, map[string]any{"author": map[string]any{"login": w}})
	}
	d["body"], d["stack"] = body, nil
	d["writers"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": "w1"}, "nodes": nodes}
	d["reviews"], d["timelineItems"] = reviews, timeline
	return map[string]any{"repository": map[string]any{"pullRequest": d}}
}

// page is one page of a connection.
func page(next string, nodes ...any) map[string]any {
	return map[string]any{"pageInfo": map[string]any{"hasNextPage": next != "", "endCursor": cmp.Or(next, "end")}, "nodes": append([]any{}, nodes...)}
}

// commitsPage is a page of a pull request's commits as the commits query answers it.
func commitsPage(next string, commits ...any) map[string]any {
	return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"commits": page(next, commits...)}}}
}

// prCommit is a commit of a pull request as the commits query answers it: committed at d, with
// suites, and more suites past them where more is set.
func prCommit(sha string, d time.Duration, more bool, suites ...any) map[string]any {
	return map[string]any{"commit": map[string]any{"oid": sha, "committedDate": ts(d),
		"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": more}, "nodes": append([]any{}, suites...)}}}
}

// commitSuitesAnswer is one commit as the commit suites query answers it by oid.
func commitSuitesAnswer(d time.Duration, more bool, suites ...any) map[string]any {
	return map[string]any{"repository": map[string]any{"object": map[string]any{"committedDate": ts(d),
		"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": more}, "nodes": append([]any{}, suites...)}}}}
}

// checkSuite is a check suite created at d by a workflow run of event, or by no workflow run
// where event is "".
func checkSuite(event string, d time.Duration) map[string]any {
	s := map[string]any{"createdAt": ts(d), "workflowRun": nil}
	if event != "" {
		s["workflowRun"] = map[string]any{"event": event}
	}
	return s
}

// item is a timeline item.
func item(typename string, d time.Duration, fields map[string]any) map[string]any {
	it := map[string]any{"__typename": typename, "createdAt": ts(d)}
	maps.Copy(it, fields)
	return it
}

// review is a review as GitHub answers it.
func review(id int, author, state string, d time.Duration, commit string) map[string]any {
	return map[string]any{"databaseId": id, "author": map[string]any{"login": author}, "state": state, "submittedAt": ts(d),
		"commit": map[string]any{"oid": commit}}
}

// activity is an item of the repository activity.
func activity(id int, kind, ref, before, after string, d time.Duration) map[string]any {
	return map[string]any{"id": id, "activity_type": kind, "ref": "refs/heads/" + ref, "before": before, "after": after, "timestamp": ts(d)}
}

// issuePayload is a Dispatch issue as its whole-issue events and its reads carry it.
func issuePayload(key string, priority int, rank, parent, status string, created time.Duration, links ...string) map[string]any {
	project, number, _ := strings.Cut(key, "-")
	external := []any{}
	for _, link := range links {
		external = append(external, map[string]any{"url": link, "kind": "url"})
	}
	var parentKey any
	if parent != "" {
		parentKey = parent
	}
	return map[string]any{"key": key, "project": project, "number": atoi(number), "status": status, "priority": priority, "rank": rank,
		"parent": parentKey, "repo": nil, "external_links": external, "created_at": ts(created)}
}

// logEvent is an event of an issue's log.
func logEvent(seq int, kind string, d time.Duration, payload any) map[string]any {
	return map[string]any{"id": seq, "seq": seq, "type": kind, "created_at": ts(d), "payload": payload}
}

// move is an issue.pull_request_attribution_changed payload.
func move(repo string, n int, from, to string) map[string]any {
	var f, t any
	if from != "" {
		f = from
	}
	if to != "" {
		t = to
	}
	return map[string]any{"repo": repo, "number": n, "url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, n), "from": f, "to": t, "source": "branch"}
}

// activityPage1 and activityPage2 are the paths of the repository activity's two pages.
const (
	activityPage1 = "repos/o/r/activity?per_page=100&time_period=month&direction=desc"
	activityPage2 = "repositories/1/activity?per_page=100&time_period=month&direction=desc&after=c1"
)

// recorderFixture is one hour of o/r and its Dispatch issues:
//
//   - #1 (branch one) opens at -30m a draft at h1, is added to stack 7 at 2m, is ready at 5m, is
//     approved by bob at 6m, force-pushed to h2 at 10m, which dismisses bob's approval, approved by
//     alice at 12m, commented on by carol (no writer) at 15m, removed from stack 7 at 20m, queued
//     at 30m, and merged at 40m (m1), which ends its stay. Its timeline is two pages. Its required
//     check ci passes at h2. Dispatch's resolve names RPL-1, whose log moves it to RPL-1 at -29m.
//     Its body's Dispatch: trailer also names RPL-6, whose log holds no event, and RPL-7, which
//     Dispatch answers 404.
//   - #2 (branch two) opens at 5m at h3, is pushed to h4 at 15m and, after a push the activity
//     does not hold (h4 to h5), to h6 at 35m; its base moves from one to main at 20m and its title
//     changes at 25m; ci is in progress at h4. Its commits, which the recorder reads for the break
//     of its branch's activity, give h5 (committed at 20m) a push run's check suite alone, which
//     bounds no push. Dispatch's resolve names no issue. Its body's Dispatch: trailer names RPL-2,
//     and RPL-2's log moves it to RPL-3 at 30m.
//   - #3 (a fork's branch) opens at 50m at h7, committed at 45m, whose one check suite is a push
//     workflow run's, which bounds no push; its reviews' second page fails four times, and
//     Dispatch resolves it to RPL-4, whose event log reads fail four times.
//   - RPL-1's priority falls from 1 to 0 and its rank moves from b to c at 20m, and its parent
//     moves from RPL-9 to RPL-8 (made at 44m) at 45m.
//   - main moves from m0 to m1 at 40m by a merge queue merge.
func recorderFixture(t *testing.T) *recorderFake {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	dur := func(n int) *time.Duration { return new(min(n)) }
	one := pullNode(1, "one", "one", h2, "o/r", min(-30), min(41), dur(40), dur(40), m1)
	two := pullNode(2, "second title", "two", h6, "o/r", min(5), min(36), nil, nil, "")
	three := pullNode(3, "three", "feature", h7, "fork/r", min(50), min(55), nil, nil, "")
	nine := pullNode(9, "nine", "nine", h1, "o/r", -3*time.Hour, -2*time.Hour, new(-2*time.Hour), nil, "")
	url1 := "https://github.com/o/r/pull/1"

	f := &recorderFake{t: t, sent: map[string]int{}, fail: map[string]int{}, commits: map[string]any{}}
	f.graphQL = map[string]any{
		"pulls|null|<nil>": map[string]any{"repository": map[string]any{"nameWithOwner": "o/r",
			"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": m1}},
			"pullRequests":     page("p1", three, one)}},
		"pulls|null|p1": map[string]any{"repository": map[string]any{"nameWithOwner": "o/r",
			"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": m1}},
			"pullRequests":     page("p2", two, nine)}},
		`pulls|["OPEN"]|<nil>`: map[string]any{"repository": map[string]any{"nameWithOwner": "o/r",
			"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": m1}},
			"pullRequests":     page("", three, two)}},
		"search|repo:o/r is:pr created:2026-06-01|<nil>": map[string]any{"search": map[string]any{"issueCount": 2, "pageInfo": page("")["pageInfo"],
			"nodes": []any{one, two}}},
		"search|repo:o/r is:pr closed:2026-06-01|<nil>": map[string]any{"search": map[string]any{"issueCount": 2, "pageInfo": page("")["pageInfo"],
			"nodes": []any{one, nine}}},
		"pull|1": detail(one, "first body\n\nDispatch: RPL-6 RPL-7\n", []string{"alice", "bob"},
			map[string]any{"totalCount": 3, "pageInfo": page("")["pageInfo"], "nodes": []any{
				review(101, "alice", "APPROVED", min(12), h2), review(102, "bob", "DISMISSED", min(6), h1), review(103, "carol", "COMMENTED", min(15), h2)}},
			page("t1",
				map[string]any{"__typename": "PullRequestCommit", "commit": map[string]any{"oid": h1, "committedDate": ts(min(-31))}},
				item("AddedToStackEvent", min(2), map[string]any{"stackId": "S_7", "stackNumber": 7}),
				item("ReadyForReviewEvent", min(5), nil),
				item("HeadRefForcePushedEvent", min(10), map[string]any{"beforeCommit": map[string]any{"oid": h1}, "afterCommit": map[string]any{"oid": h2}}),
				item("ReviewDismissedEvent", min(10), map[string]any{"previousReviewState": "APPROVED", "review": map[string]any{"databaseId": 102}}))),
		"RecorderTimeline|1|t1": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": page("",
			item("RemovedFromStackEvent", min(20), map[string]any{"stackId": "S_7", "stackNumber": 7}),
			item("AddedToMergeQueueEvent", min(30), nil),
			item("MergedEvent", min(40), map[string]any{"commit": map[string]any{"oid": m1}}),
			item("ClosedEvent", min(40)+time.Second, nil))}}}, // GitHub closes a merged pull request a second after its merge
		"pull|2": detail(two, "Fixes the thing.\n\nDispatch: RPL-2\n", nil,
			map[string]any{"totalCount": 0, "pageInfo": page("")["pageInfo"], "nodes": []any{}},
			page("",
				item("BaseRefChangedEvent", min(20), map[string]any{"previousRefName": "one", "currentRefName": "main"}),
				item("RenamedTitleEvent", min(25), map[string]any{"previousTitle": "first title", "currentTitle": "second title"}))),
		"pull|3": detail(three, "from a fork", nil,
			map[string]any{"totalCount": 2, "pageInfo": page("r1")["pageInfo"], "nodes": []any{review(301, "dave", "APPROVED", min(52), h7)}},
			page("", map[string]any{"__typename": "PullRequestCommit", "commit": map[string]any{"oid": h7, "committedDate": ts(min(45))}})),
		"commits|3|<nil>": commitsPage("", prCommit(h7, min(45), false, checkSuite("push", min(46)))),
		"commits|2|<nil>": commitsPage("",
			prCommit(h3, min(4), false, checkSuite("pull_request", min(5))),
			prCommit(h4, min(14), false, checkSuite("pull_request", min(15))),
			prCommit(h5, min(20), false, checkSuite("push", min(21))),
			prCommit(h6, min(34), false, checkSuite("pull_request", min(35)))),
	}
	f.limits = map[string]map[string]any{"pulls|null|<nil>": {"remaining": 100}}
	f.fail["RecorderReviews|3|r1"] = 4

	run := func(id int, status, conclusion string, started time.Duration, completed *time.Duration) map[string]any {
		r := map[string]any{"databaseId": id, "name": "ci", "status": status, "conclusion": nil, "startedAt": ts(started), "completedAt": nil}
		if conclusion != "" {
			r["conclusion"] = conclusion
		}
		if completed != nil {
			r["completedAt"] = ts(*completed)
		}
		return r
	}
	commit := func(runs ...any) map[string]any {
		return map[string]any{"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false},
			"nodes": []any{map[string]any{"r0": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": append([]any{}, runs...)}}}}}
	}
	for _, sha := range []string{h1, h3, h6, h7} {
		f.commits[sha] = commit()
	}
	f.commits[h2] = commit(run(502, "COMPLETED", "SUCCESS", min(11), dur(14)))
	f.commits[h4] = commit(run(503, "IN_PROGRESS", "", min(16), nil))

	zero := strings.Repeat("0", 40)
	f.rest = map[string]restAnswer{
		"repos/o/r/rules/branches/main": {body: []any{
			map[string]any{"type": "deletion"},
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci", "integration_id": 1}}}},
		}},
		activityPage1: {next: activityPage2, body: []any{
			activity(9, "branch_deletion", "one", h2, zero, min(41)),
			activity(8, "merge_queue_merge", "main", m0, m1, min(40)),
			activity(7, "push", "two", h5, h6, min(35)),
			activity(6, "push", "two", h3, h4, min(15)),
			activity(5, "force_push", "one", h1, h2, min(10)),
			activity(4, "branch_creation", "two", zero, h3, min(4)),
		}},
		activityPage2: {next: "repositories/1/activity?after=c2", body: []any{
			activity(3, "branch_creation", "one", zero, h1, min(-40)),
			activity(2, "push", "main", m00, m0, min(-50)),
		}},
	}

	f.dispatch = map[string]any{
		"resolve|o/r#1": map[string]any{"key": "RPL-1"},
		"resolve|o/r#2": fakeNotFound{},
		"resolve|o/r#3": map[string]any{"key": "RPL-4"},
		"events|RPL-1|0": []any{
			logEvent(1, "issue.created", -3*time.Hour, issuePayload("RPL-1", 2, "a", "", "todo", -3*time.Hour)),
			logEvent(2, "issue.updated", -time.Hour, issuePayload("RPL-1", 1, "b", "RPL-9", "in_progress", -3*time.Hour, url1)),
			logEvent(3, delivery.AttributionEventType, min(-29), move("o/r", 1, "", "RPL-1")),
			logEvent(4, "deploy.recorded", min(1), map[string]any{"priority": 3}),
			logEvent(5, "issue.updated", min(20), issuePayload("RPL-1", 0, "c", "RPL-9", "in_progress", -3*time.Hour, url1)),
			logEvent(6, "issue.updated", min(45), issuePayload("RPL-1", 0, "c", "RPL-8", "in_progress", -3*time.Hour, url1)),
		},
		"events|RPL-2|0": []any{
			logEvent(1, "issue.created", -2*time.Hour, issuePayload("RPL-2", 2, "d", "", "todo", -2*time.Hour)),
			logEvent(2, delivery.AttributionEventType, min(30), move("o/r", 2, "RPL-2", "RPL-3")),
			logEvent(3, delivery.AttributionEventType, min(31), move("o/other", 2, "", "RPL-2")),
		},
		"events|RPL-3|0": []any{
			logEvent(1, "issue.created", -4*time.Hour, issuePayload("RPL-3", 1, "e", "", "todo", -4*time.Hour)),
			logEvent(7, delivery.AttributionEventType, min(30), move("o/r", 2, "RPL-2", "RPL-3")),
		},
		"events|RPL-6|0": []any{},
		"events|RPL-7|0": fakeNotFound{},
		"events|RPL-8|0": []any{logEvent(1, "issue.created", min(44), issuePayload("RPL-8", 3, "f", "", "todo", min(44)))},
		"events|RPL-9|0": []any{logEvent(1, "issue.created", -5*time.Hour, issuePayload("RPL-9", 1, "g", "", "in_progress", -5*time.Hour))},
		"projects":       []any{map[string]any{"key": "OTH"}, map[string]any{"key": "RPL", "default_repo": "o/r"}},
	}
	f.fail["events|RPL-4|0"] = 4
	return f
}

// recordFixture records the fixture's window, each wait it asks for appended to waits.
func recordFixture(f *recorderFake, opt RecordOptions) (*Record, []time.Time, error) {
	var waits []time.Time
	opt.Now = func() time.Time { return recorderReadAt }
	opt.Wait = func(_ context.Context, until time.Time) error {
		waits = append(waits, until)
		return nil
	}
	rec, err := RecordWindow(context.Background(), f, f, "o/r", at(0), at(time.Hour), opt)
	return rec, waits, err
}

// same fails the test where got and want differ as JSON.
func same(t *testing.T, field string, got, want any) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(g, w) {
		t.Errorf("%s is\n%s\nwant\n%s", field, g, w)
	}
}

// The recorder reads the default branch's required checks as Dispatch's window does: each
// required_status_checks context and each code_scanning rule's tools, over every page of the
// rules, in one sorted set with no repeat and no empty name. cybermonklabs/legion's main requires
// CodeQL by a code_scanning rule.
func TestRecorderReadsCodeScanningToolsAsRequiredChecks(t *testing.T) {
	t.Parallel()
	const firstPage, secondPage = "repos/o/r/rules/branches/main", "repos/o/r/rules/branches/main?page=2"
	checks := func(contexts ...string) map[string]any {
		var list []any
		for _, c := range contexts {
			list = append(list, map[string]any{"context": c, "integration_id": 1})
		}
		return map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": list}}
	}
	f := &recorderFake{t: t, sent: map[string]int{}, fail: map[string]int{}, rest: map[string]restAnswer{
		firstPage: {next: secondPage, body: []any{map[string]any{"type": "deletion"}, checks("pr-title", "ci-ok")}},
		secondPage: {body: []any{map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{
			map[string]any{"tool": "CodeQL", "alerts_threshold": "errors", "security_alerts_threshold": "high_or_higher"},
			map[string]any{"tool": ""},
			map[string]any{"tool": "ci-ok"},
		}}}}},
	}}
	r := &recorder{gh: f, rec: &Record{Repo: "o/r", DefaultBranch: "main", From: at(0), To: at(time.Hour)}}
	if err := r.readRequiredChecks(t.Context()); err != nil {
		t.Fatal(err)
	}
	same(t, "RequiredChecks", r.rec.RequiredChecks, []string{"CodeQL", "ci-ok", "pr-title"})
	if len(r.unread) > 0 || len(r.notes) > 0 {
		t.Errorf("the read of the rules left unread %v and notes %q", r.unread, r.notes)
	}
}

// The recorder reads the window's pull requests, the default branch, the required checks' runs
// and Dispatch's attribution and issues into a record the replay reads, each field as the fixture
// holds it; a read that fails four times is an Unread over the span it covers, and an answer below
// the rate-limit reserve makes it wait for the reset.
func TestRecorderReadsThePullRequestsHistory(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	f := recorderFixture(t)
	rec, waits, err := recordFixture(f, RecordOptions{})
	if err != nil {
		t.Fatal(err)
	}
	url1 := "https://github.com/o/r/pull/1"

	same(t, "Version, Repo, From, To, ReadAt, DefaultBranch",
		[]any{rec.Version, rec.Repo, rec.From, rec.To, rec.ReadAt, rec.DefaultBranch},
		[]any{RecordVersion, "o/r", at(0), at(time.Hour), recorderReadAt, "main"})
	same(t, "RequiredChecks", rec.RequiredChecks, []string{"ci"})
	same(t, "Main", rec.Main, []MainAt{{At: at(0), SHA: m0}, {At: at(min(40)), SHA: m1}})
	if len(rec.Pulls) != 3 {
		t.Fatalf("the record holds %d pull requests, want #1, #2 and #3", len(rec.Pulls))
	}
	want := []Pull{{
		Number: 1, HeadRef: "one", HeadRepo: "o/r", URL: url1, Opened: at(min(-30)),
		States: []StateAt{{At: at(min(-30)), State: "open"}, {At: at(min(40)), State: "merged"}},
		Heads:  []HeadAt{{At: at(min(-30)), SHA: h1}, {At: at(min(10)), SHA: h2}},
		Bases:  []BaseAt{{At: at(min(-30)), Ref: "main"}},
		Drafts: []DraftAt{{At: at(min(-30)), Draft: true}, {At: at(min(5)), Draft: false}},
		Titles: []TextAt{{At: at(min(-30)), Text: "one"}},
		Bodies: []TextAt{{At: at(min(-30)), Text: "first body\n\nDispatch: RPL-6 RPL-7\n"}},
		Reviews: []Review{
			{ID: 102, Author: "bob", State: "APPROVED", Commit: h1, SubmittedAt: at(min(6)), DismissedAt: atPtr(min(10)), WriteAccess: true},
			{ID: 101, Author: "alice", State: "APPROVED", Commit: h2, SubmittedAt: at(min(12)), WriteAccess: true},
			{ID: 103, Author: "carol", State: "COMMENTED", Commit: h2, SubmittedAt: at(min(15))},
		},
		Queue:       []QueueStay{{Entered: at(min(30)), Left: atPtr(min(40)), Reason: "merged"}},
		Checks:      []CheckRun{{Head: h2, Name: "ci", ID: 502, Status: "completed", Conclusion: "success", StartedAt: at(min(11)), CompletedAt: atPtr(min(14))}},
		Stacks:      []StackAt{{At: at(min(2)), Number: new(7)}, {At: at(min(20))}},
		Attribution: []AttributionAt{{At: at(min(-30)), Issue: ""}, {At: at(min(-29)), Issue: "RPL-1"}},
		MergeCommit: m1,
	}, {
		Number: 2, HeadRef: "two", HeadRepo: "o/r", URL: "https://github.com/o/r/pull/2", Opened: at(min(5)),
		States:      []StateAt{{At: at(min(5)), State: "open"}},
		Heads:       []HeadAt{{At: at(min(5)), SHA: h3}, {At: at(min(15)), SHA: h4}, {At: at(min(35)), SHA: h6}},
		Bases:       []BaseAt{{At: at(min(5)), Ref: "one"}, {At: at(min(20)), Ref: "main"}},
		Drafts:      []DraftAt{{At: at(min(5)), Draft: false}},
		Titles:      []TextAt{{At: at(min(5)), Text: "first title"}, {At: at(min(25)), Text: "second title"}},
		Bodies:      []TextAt{{At: at(min(5)), Text: "Fixes the thing.\n\nDispatch: RPL-2\n"}},
		Checks:      []CheckRun{{Head: h4, Name: "ci", ID: 503, Status: "in_progress", StartedAt: at(min(16))}},
		Attribution: []AttributionAt{{At: at(min(5)), Issue: "RPL-2"}, {At: at(min(30)), Issue: "RPL-3"}},
	}, {
		Number: 3, HeadRef: "feature", HeadRepo: "fork/r", URL: "https://github.com/o/r/pull/3", Opened: at(min(50)),
		States:      []StateAt{{At: at(min(50)), State: "open"}},
		Heads:       []HeadAt{{At: at(min(50)), SHA: h7}},
		Bases:       []BaseAt{{At: at(min(50)), Ref: "main"}},
		Drafts:      []DraftAt{{At: at(min(50)), Draft: false}},
		Titles:      []TextAt{{At: at(min(50)), Text: "three"}},
		Bodies:      []TextAt{{At: at(min(50)), Text: "from a fork"}},
		Attribution: []AttributionAt{{At: at(min(50)), Issue: "RPL-4"}},
	}}
	for i, w := range want {
		got := rec.Pulls[i]
		field := fmt.Sprintf("#%d's ", w.Number)
		same(t, field+"Number, HeadRef, HeadRepo, URL, Opened", []any{got.Number, got.HeadRef, got.HeadRepo, got.URL, got.Opened},
			[]any{w.Number, w.HeadRef, w.HeadRepo, w.URL, w.Opened})
		same(t, field+"States", got.States, w.States)
		same(t, field+"Heads", got.Heads, w.Heads)
		same(t, field+"Bases", got.Bases, w.Bases)
		same(t, field+"Drafts", got.Drafts, w.Drafts)
		same(t, field+"Titles", got.Titles, w.Titles)
		same(t, field+"Bodies", got.Bodies, w.Bodies)
		same(t, field+"Reviews", got.Reviews, w.Reviews)
		same(t, field+"Queue", got.Queue, w.Queue)
		same(t, field+"Checks", got.Checks, w.Checks)
		same(t, field+"Stacks", got.Stacks, w.Stacks)
		same(t, field+"Attribution", got.Attribution, w.Attribution)
		same(t, field+"MergeCommit", got.MergeCommit, w.MergeCommit)
	}

	state := func(d time.Duration, priority *int, rank, parent, status string, links ...string) IssueAt {
		s := IssueAt{At: at(d), Priority: priority, Rank: rank, Parent: parent, Status: status}
		if len(links) > 0 {
			s.ExternalLinks = links
		}
		return s
	}
	same(t, "Issues", rec.Issues, []Issue{
		{Key: "RPL-1", Project: "RPL", Number: 1, States: []IssueAt{
			state(-3*time.Hour, new(2), "a", "", "todo"),
			state(-time.Hour, new(1), "b", "RPL-9", "in_progress", url1),
			state(min(20), new(0), "c", "RPL-9", "in_progress", url1),
			state(min(45), new(0), "c", "RPL-8", "in_progress", url1),
		}},
		{Key: "RPL-2", Project: "RPL", Number: 2, States: []IssueAt{state(-2*time.Hour, new(2), "d", "", "todo")}},
		{Key: "RPL-3", Project: "RPL", Number: 3, States: []IssueAt{state(-4*time.Hour, new(1), "e", "", "todo")}},
		{Key: "RPL-4", Project: "RPL", Number: 4, States: []IssueAt{{At: at(0)}}},
		{Key: "RPL-8", Project: "RPL", Number: 8, States: []IssueAt{state(min(44), new(3), "f", "", "todo")}},
		{Key: "RPL-9", Project: "RPL", Number: 9, States: []IssueAt{state(-5*time.Hour, new(1), "g", "", "in_progress")}},
	})
	same(t, "Projects", rec.Projects, []Project{{Key: "RPL", DefaultRepo: "o/r"}})
	same(t, "Commits, Paths, Answers, ForwardMerges", []any{rec.Commits, rec.Paths, rec.Answers, rec.ForwardMerges}, []any{nil, nil, nil, nil})

	// A read that fails four times is an Unread over its span: #3's reviews (their second page)
	// and the issue RPL-4, whose pull request's attribution is unread with it. The activity's
	// break in #2's branch, #1's stack it left, and #3's fork head are unread too.
	same(t, "Unread", rec.Unread, []Unread{
		{Fact: "the Dispatch issue RPL-4", Issue: "RPL-4", Kind: UnreadIssue, From: at(0), To: at(time.Hour)},
		{Fact: "the stack of #1", Pull: 1, Kind: UnreadStack, From: at(min(2)), To: at(min(20))},
		{Fact: "the head of #2", Pull: 2, Kind: UnreadState, From: at(min(15)), To: at(min(35))},
		{Fact: "the Dispatch issue of #3", Pull: 3, Kind: UnreadAttribution, From: at(min(50)), To: at(time.Hour)},
		{Fact: "the reviews of #3", Pull: 3, Kind: UnreadReviews, From: at(min(50)), To: at(time.Hour)},
		{Fact: "the push time of #3", Pull: 3, Kind: UnreadState, From: at(min(50)), To: at(time.Hour)},
	})
	for key, want := range map[string]int{"RecorderReviews|3|r1": 4, "events|RPL-4|0": 4, "RecorderTimeline|1|t1": 1} {
		if f.sent[key] != want {
			t.Errorf("the recorder sent %s %d times, want %d", key, f.sent[key], want)
		}
	}
	// The first page of the population left 100 of the 5,000 points, below the 2,000 of the
	// default reserve: the recorder waited for the reset. Each failed read waited 1s, 2s and 4s.
	backoffs := []time.Time{recorderReadAt.Add(time.Second), recorderReadAt.Add(2 * time.Second), recorderReadAt.Add(4 * time.Second)}
	same(t, "the waits", waits, slices.Concat([]time.Time{recorderReset}, backoffs, backoffs))

	for _, note := range []string{
		"#3: the population walks found it, and GitHub's search of the day it was created or closed did not",
		"the attribution of #1, #2 is that of the issue.pull_request_attribution_changed events in the event logs of the candidate issues",
		"#3: no attribution event of it exists and the event log of RPL-4, which Dispatch's resolve names, is unread: its attribution to RPL-4 is unread",
		"RPL-6, RPL-7, which a pull request's head branch, title or body names, hold no event in Dispatch's event logs",
		"#3: a fork's branch is no part of the repository activity",
		"WriteAccess is whether its author is among the writers",
	} {
		if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, note) }) {
			t.Errorf("the notes say nothing of %q:\n%s", note, strings.Join(rec.Notes, "\n"))
		}
	}

	// The replay reads the record as it was recorded.
	var encoded bytes.Buffer
	if err := EncodeRecord(&encoded, rec); err != nil {
		t.Fatal(err)
	}
	back, err := DecodeRecord(&encoded)
	if err != nil {
		t.Fatalf("the record does not read back: %v", err)
	}
	if s, ok := back.PullAt(1, at(min(13))); !ok || s.Head != h2 || s.Draft || len(s.Reviews) != 2 || s.Reviews[0].Author != "alice" || s.Reviews[0].State != "APPROVED" ||
		s.Reviews[1].State != "DISMISSED" || s.Stack == nil || s.Stack.Number == nil || *s.Stack.Number != 7 {
		t.Errorf("#1 at 13m is %+v (%v), want h2, ready, alice's approval standing and bob's dismissed, in stack 7", s, ok)
	}
	if s, ok := back.PullAt(1, at(min(35))); !ok || !s.Queued || s.State != "open" {
		t.Errorf("#1 at 35m is %+v (%v), want open and queued", s, ok)
	}
	if s, ok := back.PullAt(2, at(min(26))); !ok || s.Head != h4 || s.Base != "main" || s.Title != "second title" {
		t.Errorf("#2 at 26m is %+v (%v), want h4 on main titled second title", s, ok)
	}
	if issue, ok := back.AttributionAt(2, at(min(31))); !ok || issue != "RPL-3" {
		t.Errorf("#2's attribution at 31m is %q (%v), want RPL-3", issue, ok)
	}
	if issue, ok := back.AttributionAt(1, at(0)); !ok || issue != "RPL-1" {
		t.Errorf("#1's attribution at From is %q (%v), want RPL-1", issue, ok)
	}
	if s, ok := back.IssueAt("RPL-1", at(min(30))); !ok || s.Priority == nil || *s.Priority != 0 || s.Rank != "c" || s.Parent != "RPL-9" {
		t.Errorf("RPL-1 at 30m is %+v (%v), want P0, rank c, under RPL-9", s, ok)
	}
	if p := back.ResolvedPriority("RPL-2", at(0)); p == nil || *p != 2 {
		t.Errorf("RPL-2's resolved priority at From is %v, want 2", p)
	}
	if back.MainAt(at(min(39))) != m0 || back.MainAt(at(min(45))) != m1 {
		t.Errorf("main at 39m and 45m is %s and %s, want m0 and m1", back.MainAt(at(min(39))), back.MainAt(at(min(45))))
	}

	// A reserve of 50 points is below the 100 the first page left: the recorder does not wait.
	_, waits, err = recordFixture(recorderFixture(t), RecordOptions{Reserve: 50})
	if err != nil {
		t.Fatal(err)
	}
	same(t, "the waits with a reserve of 50", waits, slices.Concat(backoffs, backoffs))
}

// The recorder refuses a page of the repository activity that is not in descending order, a page
// it read before, and a GraphQL cursor that does not advance: no retry mends them, and a record
// read past them would hold a history GitHub did not give.
func TestRecorderRefusesAnAnswerOutOfOrder(t *testing.T) {
	for _, row := range []struct {
		name, refusal string
		spoil         func(*recorderFake)
	}{
		{"an activity page out of order", "is not in descending order", func(f *recorderFake) {
			page2 := f.rest[activityPage2]
			page2.body = append([]any{activity(10, "push", "two", h3, h4, 5*time.Minute)}, page2.body.([]any)...)
			f.rest[activityPage2] = page2
		}},
		{"a repeated activity page", "repeats the page " + activityPage2, func(f *recorderFake) {
			page2 := f.rest[activityPage2]
			page2.body, page2.next = []any{activity(3, "branch_creation", "one", strings.Repeat("0", 40), h1, time.Minute)}, activityPage2
			f.rest[activityPage2] = page2
		}},
		{"a stalled timeline cursor", `GitHub's cursor of the timelineItems of #1 did not advance past "t1"`, func(f *recorderFake) {
			timeline := f.graphQL["RecorderTimeline|1|t1"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)
			timeline["timelineItems"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "t1"}
		}},
		{"a stalled population cursor", `GitHub's cursor of the pull requests of o/r did not advance past "p1"`, func(f *recorderFake) {
			f.graphQL["pulls|null|p1"].(map[string]any)["repository"].(map[string]any)["pullRequests"] = page("p1", pullNode(2, "second title", "two", h6, "o/r", 5*time.Minute, 36*time.Minute, nil, nil, ""))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			row.spoil(f)
			_, _, err := recordFixture(f, RecordOptions{})
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("RecordWindow answered %v, want a refusal naming %q", err, row.refusal)
			}
		})
	}
}

// lockedFake serializes access to recorderFake and adds small, varied delays before reads so
// concurrent workers complete out of order.
type lockedFake struct {
	mu    sync.Mutex
	inner *recorderFake
	seq   atomic.Int64
}

func (l *lockedFake) jitter() {
	// Vary latency in reverse-modulo order so later-started jobs frequently finish before earlier ones.
	d := time.Duration(3-(l.seq.Add(1)%4)) * time.Millisecond
	if d > 0 {
		time.Sleep(d)
	}
}

func (l *lockedFake) GraphQL(ctx context.Context, query string, variables map[string]any) (json.RawMessage, error) {
	l.jitter()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.GraphQL(ctx, query, variables)
}

func (l *lockedFake) REST(ctx context.Context, path string) (json.RawMessage, string, error) {
	l.jitter()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.REST(ctx, path)
}

func (l *lockedFake) Get(ctx context.Context, path string) (json.RawMessage, error) {
	l.jitter()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inner.Get(ctx, path)
}

// TestRecorderConcurrencyProducesIdenticalRecord verifies that RecordWindow produces the exact
// same encoded record bytes whatever Concurrency, DispatchConcurrency and DispatchPace are, even
// when concurrent reads finish out of order, and that progress logs cover every phase without
// leaking commit SHAs, titles, bodies, or query text.
func TestRecorderConcurrencyProducesIdenticalRecord(t *testing.T) {
	runOnce := func(concurrency, dispatchConcurrency int, pace time.Duration) ([]byte, string) {
		fake := &lockedFake{inner: recorderFixture(t)}
		var logBuf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
		opt := RecordOptions{
			Concurrency:         concurrency,
			DispatchConcurrency: dispatchConcurrency,
			DispatchPace:        pace,
			Now:                 func() time.Time { return recorderReadAt },
			Wait:                func(context.Context, time.Time) error { return nil },
			Log:                 log,
		}
		rec, err := RecordWindow(context.Background(), fake, fake, "o/r", at(0), at(time.Hour), opt)
		if err != nil {
			t.Fatalf("RecordWindow(Concurrency=%d, DispatchConcurrency=%d, DispatchPace=%s): %v", concurrency, dispatchConcurrency, pace, err)
		}
		var encoded bytes.Buffer
		if err := EncodeRecord(&encoded, rec); err != nil {
			t.Fatalf("EncodeRecord(Concurrency=%d, DispatchConcurrency=%d, DispatchPace=%s): %v", concurrency, dispatchConcurrency, pace, err)
		}
		return encoded.Bytes(), logBuf.String()
	}

	seqBytes, seqLog := runOnce(1, 1, 0)
	parBytes, parLog := runOnce(8, 8, 0)
	for _, row := range []struct {
		name                          string
		concurrency, dispatchesAtOnce int
		pace                          time.Duration
	}{
		{"concurrent GitHub reads and sequential Dispatch reads", 8, 0, 0},
		{"two Dispatch reads at once", 1, 2, 0},
		{"a pace between Dispatch reads", 8, 3, 300 * time.Millisecond},
	} {
		got, _ := runOnce(row.concurrency, row.dispatchesAtOnce, row.pace)
		if !bytes.Equal(seqBytes, got) {
			t.Errorf("encoded record with %s differs from the sequential record:\n--- sequential ---\n%s\n--- %s ---\n%s", row.name, seqBytes, row.name, got)
		}
	}

	if !bytes.Equal(seqBytes, parBytes) {
		t.Fatalf("encoded record differs between Concurrency 1 and 8:\n--- concurrency=1 ---\n%s\n--- concurrency=8 ---\n%s", seqBytes, parBytes)
	}

	for _, logText := range []string{seqLog, parLog} {
		for _, phase := range []string{"population", "pull requests", "rules", "activity", "checks", "attribution", "issues", "projects"} {
			if !strings.Contains(logText, phase) {
				t.Errorf("progress log missing phase %q:\n%s", phase, logText)
			}
		}
		for _, forbidden := range []string{h1, h2, m1, "first body", "second title", "Fixes the thing", "RecorderPulls"} {
			if strings.Contains(logText, forbidden) {
				t.Errorf("progress log leaked %q:\n%s", forbidden, logText)
			}
		}
	}
}

// TestRecorderClampsAStartAfterItsCompletion: GitHub gives a skipped run a completion before its
// start; the record holds the completion as the start, and a run that ends after it starts is kept.
func TestRecorderClampsAStartAfterItsCompletion(t *testing.T) {
	start := time.Date(2026, 6, 1, 9, 0, 9, 0, time.UTC)
	end := start.Add(-9 * time.Second)
	run := CheckRun{ID: 7, Name: "ci", StartedAt: start, CompletedAt: &end}
	was, clamped := startNoLaterThanEnd(&run)
	if !clamped || !was.Equal(start) || !run.StartedAt.Equal(end) {
		t.Fatalf("clamped %v, was %s, start %s: want the start %s moved to the completion %s", clamped, was, run.StartedAt, start, end)
	}
	later := start.Add(time.Minute)
	ok := CheckRun{ID: 8, Name: "ci", StartedAt: start, CompletedAt: &later}
	if _, clamped := startNoLaterThanEnd(&ok); clamped || !ok.StartedAt.Equal(start) {
		t.Fatalf("a run that ends after it starts was changed: clamped %v, start %s", clamped, ok.StartedAt)
	}
	running := CheckRun{ID: 9, Name: "ci", StartedAt: start}
	if _, clamped := startNoLaterThanEnd(&running); clamped {
		t.Fatal("a run still going was changed")
	}
}

// TestRecorderReadsAnOversizedChecksQueryOneHeadAtATime: a query of the check runs of several heads
// that GitHub refuses as too large is read again one head at a time, and the record is the one a
// query that is not refused gives, with no check unread.
func TestRecorderReadsAnOversizedChecksQueryOneHeadAtATime(t *testing.T) {
	record := func(refuse bool) ([]byte, int) {
		fake := recorderFixture(t)
		fake.refuseWideChecks = refuse
		opt := RecordOptions{
			Now:  func() time.Time { return recorderReadAt },
			Wait: func(context.Context, time.Time) error { return nil },
		}
		rec, err := RecordWindow(context.Background(), fake, fake, "o/r", at(0), at(time.Hour), opt)
		if err != nil {
			t.Fatalf("RecordWindow(refuse=%v): %v", refuse, err)
		}
		var encoded bytes.Buffer
		if err := EncodeRecord(&encoded, rec); err != nil {
			t.Fatal(err)
		}
		return encoded.Bytes(), fake.sent["checks"]
	}
	whole, wholeSent := record(false)
	split, splitSent := record(true)
	if splitSent <= wholeSent {
		t.Fatalf("the refused query was not read again: %d reads, against %d of the query GitHub answers", splitSent, wholeSent)
	}
	if !bytes.Equal(whole, split) {
		t.Fatalf("the record read one head at a time differs from the record of the whole query:\n--- whole ---\n%s\n--- split ---\n%s", whole, split)
	}
}

// The recorder reads Dispatch by three routes only: the resolve of each pull request, once and
// without as_of, the event log of each issue, and the projects, never an issue's own route. The
// fake reader fails the test on any other path; this counts what the recorder asked it.
func TestRecorderReadsDispatchByItsCheapRoutesOnly(t *testing.T) {
	f := recorderFixture(t)
	if _, _, err := recordFixture(f, RecordOptions{}); err != nil {
		t.Fatal(err)
	}
	refs, logs, projects := map[string]int{}, map[string]int{}, 0
	for _, path := range f.dispatchReads {
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		switch m := dispatchEventsPath.FindStringSubmatch(u.Path); {
		case strings.Contains(path, "as_of"):
			t.Errorf("a Dispatch read sends as_of: %s", path)
		case u.Path == "/api/v1/issues/resolve":
			refs[u.Query().Get("ref")]++
		case u.Path == "/api/v1/projects":
			projects++
		case m != nil:
			logs[m[1]]++
		default:
			t.Errorf("a Dispatch read is none of the events, projects and resolve routes: %s", path)
		}
	}
	same(t, "the resolves, one for each pull request", refs, map[string]int{"o/r#1": 1, "o/r#2": 1, "o/r#3": 1})
	// Each issue's log is read once however many pull requests and issues name it, RPL-4's four
	// times as its reads fail, and an issue only a branch, title or body trailer names too.
	same(t, "the event logs read", logs, map[string]int{"RPL-1": 1, "RPL-2": 1, "RPL-3": 1, "RPL-4": 4, "RPL-6": 1, "RPL-7": 1, "RPL-8": 1, "RPL-9": 1})
	if projects != 1 {
		t.Errorf("the recorder read the projects %d times, want once", projects)
	}
}

// probedFake counts how many Dispatch reads are in flight at once.
type probedFake struct {
	*lockedFake
	mu             sync.Mutex
	inflight, peak int
}

func (p *probedFake) Get(ctx context.Context, path string) (json.RawMessage, error) {
	p.mu.Lock()
	p.inflight++
	p.peak = max(p.peak, p.inflight)
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.inflight--
		p.mu.Unlock()
	}()
	return p.lockedFake.Get(ctx, path)
}

// DispatchPace keeps its time between the starts of two Dispatch reads, a retry's too, on the
// recorder's own clock, and DispatchConcurrency bounds how many are in flight, whatever
// Concurrency is.
func TestRecorderPacesAndBoundsItsDispatchReads(t *testing.T) {
	const pace = 300 * time.Millisecond
	probe := &probedFake{lockedFake: &lockedFake{inner: recorderFixture(t)}}
	var mu sync.Mutex
	var waits []time.Time
	opt := RecordOptions{
		Concurrency: 8, DispatchConcurrency: 2, DispatchPace: pace,
		Now: func() time.Time { return recorderReadAt },
		Wait: func(_ context.Context, until time.Time) error {
			mu.Lock()
			waits = append(waits, until)
			mu.Unlock()
			return nil
		},
	}
	if _, err := RecordWindow(context.Background(), probe, probe, "o/r", at(0), at(time.Hour), opt); err != nil {
		t.Fatal(err)
	}
	if probe.peak > 2 {
		t.Errorf("%d Dispatch reads were in flight at once, want at most DispatchConcurrency 2", probe.peak)
	}
	// The clock stands at ReadAt, so the k-th Dispatch read waits until ReadAt + k * pace. The
	// backoffs of failed reads (1s, 2s and 4s) are no multiple of the pace; the rate limit's reset,
	// an hour after ReadAt, is one, so it is left out by its time.
	var want, got []time.Time
	for k := 1; k < len(probe.inner.dispatchReads); k++ {
		want = append(want, recorderReadAt.Add(time.Duration(k)*pace))
	}
	for _, until := range waits {
		if !until.Equal(recorderReset) && until.Sub(recorderReadAt)%pace == 0 {
			got = append(got, until)
		}
	}
	slices.SortFunc(got, func(a, b time.Time) int { return a.Compare(b) })
	same(t, "the waits of the Dispatch pace", got, want)
}

// The keys a pull request's head branch, its body's Dispatch: trailer and its titles, the first
// and each change, name are candidates beside the issue its resolve names: not a key elsewhere in
// its body.
func TestRecorderNamesTheCandidateIssuesOfAPullRequest(t *testing.T) {
	p := &pullRead{ghPull: ghPull{
		Title: "now: INFRA-12", HeadRefName: "sam/rpl-3-fix",
		Body: "See RPL-30.\n\nDispatch: RPL-31, RPL-32\n  dispatch: RPL-33",
	}}
	p.resolved = resolution{key: "RPL-9"}
	p.pull.Titles = []TextAt{{Text: "UTF-8 first"}, {Text: "now: INFRA-12"}}
	p.pull.Bodies = []TextAt{{Text: "Dispatch: RPL-40"}}
	same(t, "the candidates", p.candidateKeys(), []string{"RPL-9", "RPL-3", "RPL-31", "RPL-32", "RPL-33", "RPL-40", "INFRA-12", "UTF-8"})
}

// Where the event logs of a pull request's candidates hold no attribution event of it, its
// attribution is the issue its resolve names from the first state of that issue's log with an
// external link naming its URL, else none; where the resolve or a candidate's log is unread, it
// is unread; and the notes say which case decided each.
func TestRecorderDecidesAnAttributionByEventsByLinkOrNone(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	url3, url4 := "https://github.com/o/r/pull/3", "https://github.com/o/r/pull/4"
	// linked makes #3's resolve name RPL-9, whose log adds links at d.
	linked := func(d time.Duration, links ...string) func(*recorderFake) {
		return func(f *recorderFake) {
			f.dispatch["resolve|o/r#3"] = map[string]any{"key": "RPL-9"}
			f.dispatch["events|RPL-9|0"] = []any{
				logEvent(1, "issue.created", -5*time.Hour, issuePayload("RPL-9", 1, "g", "", "in_progress", -5*time.Hour)),
				logEvent(2, "issue.updated", d, issuePayload("RPL-9", 1, "g", "", "in_progress", -5*time.Hour, links...)),
			}
		}
	}
	unread3 := Unread{Fact: "the Dispatch issue of #3", Pull: 3, Kind: UnreadAttribution, From: at(min(50)), To: at(time.Hour)}
	for _, row := range []struct {
		name   string
		spoil  func(*recorderFake)
		pull   int
		want   []AttributionAt
		unread []Unread
		note   string
	}{
		{"a link added after it opened", linked(min(52), url3), 3,
			[]AttributionAt{{At: at(min(50))}, {At: at(min(52)), Issue: "RPL-9"}}, nil,
			"#3: no attribution event of it exists: its attribution is RPL-9, which Dispatch's resolve names, from " + ts(min(52))},
		{"a link older than it", linked(min(-10), url3), 3,
			[]AttributionAt{{At: at(min(50)), Issue: "RPL-9"}}, nil,
			"#3: no attribution event of it exists: its attribution is RPL-9, which Dispatch's resolve names, from " + ts(min(50))},
		{"a link naming another pull request", linked(min(52), url4), 3,
			[]AttributionAt{{At: at(min(50))}}, nil,
			"no state in the event log of RPL-9, which Dispatch's resolve names, holds an external link naming its URL: its attribution is none"},
		{"no resolve and no event", func(f *recorderFake) { f.dispatch["resolve|o/r#3"] = fakeNotFound{} }, 3,
			[]AttributionAt{{At: at(min(50))}}, nil,
			"the attribution of #3 is none, read and found none"},
		{"an unread resolve", func(f *recorderFake) { f.fail["resolve|o/r#3"] = 4 }, 3,
			nil, []Unread{unread3},
			"#3: no candidate's event log holds an attribution event of it and its resolve is unread: its attribution is unread"},
		{"a resolve that names an issue whose log holds no event", func(f *recorderFake) {
			f.dispatch["resolve|o/r#3"] = map[string]any{"key": "RPL-10"}
			f.dispatch["events|RPL-10|0"] = []any{}
		}, 3,
			[]AttributionAt{{At: at(min(50)), Issue: "RPL-10"}}, []Unread{unread3},
			"the issue RPL-10: unread: Dispatch's event log of RPL-10 holds no event"},
		{"a resolve that names an issue created after the window", func(f *recorderFake) {
			f.dispatch["resolve|o/r#3"] = map[string]any{"key": "RPL-10"}
			f.dispatch["events|RPL-10|0"] = []any{logEvent(1, "issue.created", min(70), issuePayload("RPL-10", 1, "h", "", "todo", min(70)))}
		}, 3,
			[]AttributionAt{{At: at(min(50))}}, nil,
			"#3: no attribution event of it exists and Dispatch's resolve names RPL-10, created at or after " + ts(time.Hour)},
		{"a resolve that disagrees with the events", func(f *recorderFake) { f.dispatch["resolve|o/r#2"] = map[string]any{"key": "RPL-9"} }, 2,
			[]AttributionAt{{At: at(min(5)), Issue: "RPL-2"}, {At: at(min(30)), Issue: "RPL-3"}}, nil,
			`#2: Dispatch's event log attributes it to "RPL-3" where its resolve names RPL-9 now; the event log's stands`},
		{"a candidate whose log is unread", func(f *recorderFake) { f.fail["events|RPL-6|0"] = 4 }, 1,
			[]AttributionAt{{At: at(min(-30))}, {At: at(min(-29)), Issue: "RPL-1"}},
			[]Unread{{Fact: "the Dispatch issue of #1", Pull: 1, Kind: UnreadAttribution, From: at(0), To: at(time.Hour)}},
			"#1: the event logs of RPL-6 are unread and name it in no attribution of its own, so its attribution is unread"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			row.spoil(f)
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			same(t, fmt.Sprintf("#%d's Attribution", row.pull), rec.Pulls[row.pull-1].Attribution, row.want)
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Kind == UnreadAttribution && u.Pull == row.pull {
					unread = append(unread, u)
				}
			}
			same(t, fmt.Sprintf("the Unread attribution of #%d", row.pull), unread, row.unread)
			if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, row.note) }) {
				t.Errorf("the notes say nothing of %q:\n%s", row.note, strings.Join(rec.Notes, "\n"))
			}
		})
	}
}

// forkFour adds #4 to the fixture: a fork's pull request (branch patch of fork/r) open from -120m,
// with no review and no Dispatch issue, whose timeline gives its heads:
//
//   - fk1, committed at -130m, whose first pull_request check suite is created at -119m: its head
//     at its opening, its push time read before the window;
//   - fk2, committed at 10m, whose suites are one no workflow run made (11m), a push run's (12m), a
//     pull_request_target run's (18m) and a pull_request run's (15m): its head from 15m, its push
//     time unread from 10m to 15m;
//   - fk3, committed at 30m, with no check suite: its head from its commit date, its push time
//     unread to the next head;
//   - fk4, committed at 35m, whose suites run past the ten read: as fk3, to the force push;
//   - a force push from fk4 to fk5 at 40m: its head from 40m, exactly.
//
// Its commits are two pages: fk1 and fk2, then fk3 and fk4.
func forkFour(f *recorderFake) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	four := pullNode(4, "four", "patch", fk5, "fork/r", -2*time.Hour, min(41), nil, nil, "")
	open := f.graphQL[`pulls|["OPEN"]|<nil>`].(map[string]any)["repository"].(map[string]any)["pullRequests"].(map[string]any)
	open["nodes"] = append(open["nodes"].([]any), four)
	commit := func(sha string, d time.Duration) map[string]any {
		return map[string]any{"__typename": "PullRequestCommit", "commit": map[string]any{"oid": sha, "committedDate": ts(d)}}
	}
	f.graphQL["pull|4"] = detail(four, "from another fork", nil,
		map[string]any{"totalCount": 0, "pageInfo": page("")["pageInfo"], "nodes": []any{}},
		page("", commit(fk1, min(-130)), commit(fk2, min(10)), commit(fk3, min(30)), commit(fk4, min(35)),
			item("HeadRefForcePushedEvent", min(40), map[string]any{"beforeCommit": map[string]any{"oid": fk4}, "afterCommit": map[string]any{"oid": fk5}})))
	f.graphQL["commits|4|<nil>"] = commitsPage("k1",
		prCommit(fk1, min(-130), false, checkSuite("pull_request", min(-119))),
		prCommit(fk2, min(10), false, checkSuite("", min(11)), checkSuite("push", min(12)), checkSuite("pull_request_target", min(18)),
			checkSuite("pull_request", min(15))))
	f.graphQL["commits|4|k1"] = commitsPage("", prCommit(fk3, min(30), false), prCommit(fk4, min(35), true, checkSuite("pull_request", min(36))))
	f.dispatch["resolve|o/r#4"] = fakeNotFound{}
	for _, sha := range []string{fk1, fk2, fk3, fk4, fk5} {
		f.commits[sha] = map[string]any{"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}
	}
}

// A fork's pull request's heads come from its timeline, each commit's push bounded by its first
// check suite of a pull_request or pull_request_target workflow run (forkFour): a commit with such
// a suite is its head from the suite's creation, its push time unread from its commit date to then
// alone, and not at all where the suite comes before the window; a commit with none, or with more
// suites than the ten read, is its head from its commit date, its push time unread to the next
// head; a force push is exact. Where a page of its commits is unread, every commit is its head
// from its commit date as before, the notes say why, and its other facts stand read. The fake
// fails the test on a read of the commits of a pull request that is no fork's and whose branch's
// activity does not break.
func TestRecorderBoundsAForksPushTimesByItsFirstPullRequestSuites(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	opened := -2 * time.Hour
	pushTime := func(from, to time.Duration) Unread {
		return Unread{Fact: "the push time of #4", Pull: 4, Kind: UnreadState, From: at(from), To: at(to)}
	}
	byCommitDate := []HeadAt{{At: at(opened), SHA: fk1}, {At: at(min(10)), SHA: fk2}, {At: at(min(30)), SHA: fk3},
		{At: at(min(35)), SHA: fk4}, {At: at(min(40)), SHA: fk5}}
	unreadByCommitDate := []Unread{pushTime(0, min(10)), pushTime(min(10), min(30)), pushTime(min(30), min(35)), pushTime(min(35), min(40))}
	for _, row := range []struct {
		name   string
		fail   string
		heads  []HeadAt
		unread []Unread
		sent   map[string]int
		note   string
	}{
		{"its commits read", "",
			[]HeadAt{{At: at(opened), SHA: fk1}, {At: at(min(15)), SHA: fk2}, {At: at(min(30)), SHA: fk3}, {At: at(min(35)), SHA: fk4}, {At: at(min(40)), SHA: fk5}},
			[]Unread{pushTime(min(10), min(15)), pushTime(min(30), min(35)), pushTime(min(35), min(40))},
			map[string]int{"commits|3|<nil>": 1, "commits|4|<nil>": 1, "commits|4|k1": 1},
			"#4: " + short(fk4) + ": each holds more check suites than the ten read, so its first pull_request check suite is not known"},
		{"the first page of its commits unread", "commits|4|<nil>", byCommitDate, unreadByCommitDate,
			map[string]int{"commits|4|<nil>": readAttempts, "commits|4|k1": 0},
			"#4: the check suites of its commits are unread (4 reads failed, the last with: the fake fails commits|4|<nil>), so each head its timeline gives by a commit is held from the commit's date"},
		{"the second page of its commits unread", "commits|4|k1", byCommitDate, unreadByCommitDate,
			map[string]int{"commits|4|<nil>": 1, "commits|4|k1": readAttempts},
			"#4: the check suites of its commits are unread (4 reads failed, the last with: the fake fails commits|4|k1)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			forkFour(f)
			if row.fail != "" {
				f.fail[row.fail] = readAttempts
			}
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(rec.Pulls) != 4 || rec.Pulls[3].Number != 4 {
				t.Fatalf("the record holds %d pull requests, want #1 to #4", len(rec.Pulls))
			}
			got := rec.Pulls[3]
			same(t, "#4's Heads", got.Heads, row.heads)
			same(t, "#4's States, Bases, Drafts, Titles, Bodies, Reviews, Attribution",
				[]any{got.States, got.Bases, got.Drafts, got.Titles, got.Bodies, got.Reviews, got.Attribution},
				[]any{[]StateAt{{At: at(opened), State: "open"}}, []BaseAt{{At: at(opened), Ref: "main"}}, []DraftAt{{At: at(opened)}},
					[]TextAt{{At: at(opened), Text: "four"}}, []TextAt{{At: at(opened), Text: "from another fork"}}, []Review(nil),
					[]AttributionAt{{At: at(opened)}}})
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Pull == 4 {
					unread = append(unread, u)
				}
			}
			same(t, "the Unread of #4", unread, row.unread)
			for key, want := range row.sent {
				if f.sent[key] != want {
					t.Errorf("the recorder sent %s %d times, want %d", key, f.sent[key], want)
				}
			}
			for _, note := range []string{
				row.note,
				"#3, #4: a fork's branch is no part of the repository activity, so the heads come from the timeline: a force push's after at its time; " +
					"a commit at the creation of its first check suite of a pull_request or pull_request_target workflow run",
			} {
				if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, note) }) {
					t.Errorf("the notes say nothing of %q:\n%s", note, strings.Join(rec.Notes, "\n"))
				}
			}
		})
	}
}

// pairSHA is a commit SHA of one repeated pair of digits.
func pairSHA(pair string) string { return strings.Repeat(pair, 20) }

// The default branch's commits apiMerges adds: mA and mB, the merge commits of #5 and #6, whose
// branches' commits are b5 and b6; and mX, a commit no pull request merged.
var mA, mB, mX, b5, b6 = pairSHA("a1"), pairSHA("b2"), pairSHA("c3"), pairSHA("d4"), pairSHA("e5")

// histCommit is a commit of a history as the history query answers it: committed at d, with
// parents.
func histCommit(sha string, d time.Duration, parents ...string) map[string]any {
	nodes := []any{}
	for _, parent := range parents {
		nodes = append(nodes, map[string]any{"oid": parent})
	}
	return map[string]any{"oid": sha, "committedDate": ts(d), "parents": map[string]any{"nodes": nodes}}
}

// historyPage is a page of a commit's history as the history query answers it.
func historyPage(next string, commits ...any) map[string]any {
	return map[string]any{"repository": map[string]any{"object": map[string]any{"history": page(next, commits...)}}}
}

// apiMerges adds to the fixture two pull requests opened at 1m that an App merged through the
// API, which the repository activity does not list: #5 (branch five, at b5), merged at five into
// mA, whose first parent is m0, and #6 (branch six, at b6), merged at six into mB, whose first
// parent is mA. The merge queue merge at 40m then moves main from mB, where the push at -50m left
// it at m0. mB's history is two pages: mB and b6, then mA, b5 and m0.
func apiMerges(f *recorderFake, five, six time.Duration) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	merged := func(n int, branch, head, merge string, at time.Duration) map[string]any {
		node := pullNode(n, branch, branch, head, "o/r", min(1), at+2*time.Second, new(at+time.Second), new(at), merge)
		f.graphQL[fmt.Sprintf("pull|%d", n)] = detail(node, "merged through the API", nil,
			map[string]any{"totalCount": 0, "pageInfo": page("")["pageInfo"], "nodes": []any{}},
			page("", item("MergedEvent", at, map[string]any{"commit": map[string]any{"oid": merge}}), item("ClosedEvent", at+time.Second, nil)))
		f.dispatch[fmt.Sprintf("resolve|o/r#%d", n)] = fakeNotFound{}
		f.commits[head] = map[string]any{"checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}
		return node
	}
	nodes := []any{merged(5, "five", b5, mA, five), merged(6, "six", b6, mB, six)}
	for _, key := range []string{"search|repo:o/r is:pr created:2026-06-01|<nil>", "search|repo:o/r is:pr closed:2026-06-01|<nil>"} {
		search := f.graphQL[key].(map[string]any)["search"].(map[string]any)
		search["nodes"] = append(search["nodes"].([]any), nodes...)
	}
	walk := f.graphQL["pulls|null|<nil>"].(map[string]any)["repository"].(map[string]any)["pullRequests"].(map[string]any)
	walk["nodes"] = append(walk["nodes"].([]any), nodes...)
	for _, it := range f.rest[activityPage1].body.([]any) {
		if a := it.(map[string]any); a["id"] == 8 {
			a["before"] = mB
		}
	}
	f.graphQL["history|"+mB+"|<nil>"] = historyPage("g1", histCommit(mB, min(19), mA, b6), histCommit(b6, min(2), m0))
	f.graphQL["history|"+mB+"|g1"] = historyPage("", histCommit(mA, min(19), m0, b5), histCommit(b5, min(1), m0), histCommit(m0, min(-50), m00))
}

// Where the repository activity misses moves of the default branch (apiMerges), the recorder
// follows the first parents of the commit the next item moves it from back to the head the item
// before left it at. Where each commit after that head is the merge commit of a pull request of
// the record merged in the break, the default branch moves to each at its merge, oldest first and
// never back in time, and its head is not unread; where a commit is no merged pull request's, a
// merge lies outside the break, the history does not reach the head before within the pages read,
// or the history is unread, the head is unread over the break, and the notes say why.
func TestRecorderFillsABreakOfTheDefaultBranchFromItsFirstParents(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	// GitHub stamps #6 merged a second before #5, whose merge commit is mB's first parent.
	five, six := min(20)+time.Second, min(20)
	unfilled := []MainAt{{At: at(0), SHA: m0}, {At: at(min(40)), SHA: m1}}
	unread := []Unread{{Fact: "the default branch", Kind: UnreadState, From: at(0), To: at(min(40))}}
	breakWords := "the repository activity's merge_queue_merge 8 at " + ts(min(40)) + " moves refs/heads/main from " + short(mB) +
		", and the item before it left it at " + short(m0)
	unfilledNote := "the default branch: unread from " + ts(min(-50)) + " to " + ts(min(40)) + ": " + breakWords +
		"; its first-parent history does not fill the break: "
	neverHeads := []string{
		"#5 merged at " + ts(five) + ", and its merge commit " + short(mA) + " is never a head of main in the window",
		"#6 merged at " + ts(six) + ", and its merge commit " + short(mB) + " is never a head of main in the window",
	}
	historyKey, nextKey := "history|"+mB+"|<nil>", "history|"+mB+"|g1"
	for _, row := range []struct {
		name   string
		six    time.Duration
		spoil  func(*recorderFake)
		main   []MainAt
		unread []Unread
		sent   map[string]int
		notes  []string
	}{
		{"two merges, the later stamped a second earlier", six, nil,
			[]MainAt{{At: at(0), SHA: m0}, {At: at(five), SHA: mA}, {At: at(five), SHA: mB}, {At: at(min(40)), SHA: m1}}, nil,
			map[string]int{historyKey: 1, nextKey: 1},
			[]string{"the default branch: read from " + ts(min(-50)) + " to " + ts(min(40)) + " by its first-parent history: " + breakWords +
				"; the commits after " + short(m0) + " up to " + short(mB) + " along its first parents are the merge commits of pull requests merged in between, " +
				"and the head moves to each, oldest first, at its pull request's merge, or at the move before it where that is later: " +
				short(mA) + " of #5 (merged at " + ts(five) + ") at " + ts(five) + ", " + short(mB) + " of #6 (merged at " + ts(six) + ") at " + ts(five)}},
		{"a first parent that no merged pull request names", six, func(f *recorderFake) {
			f.graphQL[historyKey] = historyPage("", histCommit(mB, min(19), mX), histCommit(mX, min(10), mA), histCommit(mA, min(19), m0, b5))
		}, unfilled, unread, map[string]int{historyKey: 1, nextKey: 0},
			append([]string{unfilledNote + short(mX) + ", a first parent between " + short(m0) + " and " + short(mB) +
				", is the merge commit of no pull request of the record that merged"}, neverHeads...)},
		{"a merge after the break", min(45), nil, unfilled, unread, map[string]int{historyKey: 1, nextKey: 0},
			[]string{unfilledNote + short(mB) + " is the merge commit of #6, merged at " + ts(min(45)) + ", outside the break", neverHeads[0]}},
		{"a history that does not reach the head before within the pages read", six, func(f *recorderFake) {
			f.graphQL[historyKey] = historyPage("g1", histCommit(mB, min(19), mA))
			for k := 1; k < historyPages; k++ {
				f.graphQL[fmt.Sprintf("history|%s|g%d", mB, k)] = historyPage(fmt.Sprintf("g%d", k+1), histCommit(b6, min(-k), m0))
			}
		}, unfilled, unread, map[string]int{historyKey: 1, "history|" + mB + "|g9": 1, "history|" + mB + "|g10": 0},
			append([]string{unfilledNote + "its history read from " + short(mB) + ", 10 commits back to one committed at " + ts(min(-9)) +
				", does not reach " + short(m0) + " by first parents"}, neverHeads...)},
		{"its history unread", six, func(f *recorderFake) { f.fail[historyKey] = readAttempts }, unfilled, unread,
			map[string]int{historyKey: readAttempts, nextKey: 0},
			append([]string{unfilledNote + "its history from " + short(mB) + " is unread: 4 reads failed, the last with: the fake fails " + historyKey}, neverHeads...)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			apiMerges(f, five, row.six)
			if row.spoil != nil {
				row.spoil(f)
			}
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			same(t, "Main", rec.Main, row.main)
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Fact == "the default branch" {
					unread = append(unread, u)
				}
			}
			same(t, "the Unread of the default branch", unread, row.unread)
			for key, want := range row.sent {
				if f.sent[key] != want {
					t.Errorf("the recorder sent %s %d times, want %d", key, f.sent[key], want)
				}
			}
			for _, note := range row.notes {
				if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, note) }) {
					t.Errorf("the notes say nothing of %q:\n%s", note, strings.Join(rec.Notes, "\n"))
				}
			}
			if row.unread == nil && slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, "is never a head of main") }) {
				t.Errorf("the notes say a merge commit the default branch holds is never its head:\n%s", strings.Join(rec.Notes, "\n"))
			}
		})
	}
}

// Where the repository activity misses a push to a pull request's branch (the fixture's #2, from
// h4 to h5), the recorder reads the pull request's commits. Where the first check suite of a
// pull_request or pull_request_target workflow run at the commit the next item moves the branch
// from (h5) was created in the break while the pull request is open, h5 is its head from then, and
// the head is unread only from the later of the item before and h5's commit date to then; else the
// head is unread over the break, and the notes say why.
func TestRecorderBoundsABreakOfAPullRequestsBranchByItsFirstSuite(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	headUnread := func(from, to time.Duration) []Unread {
		return []Unread{{Fact: "the head of #2", Pull: 2, Kind: UnreadState, From: at(from), To: at(to)}}
	}
	unbounded := []HeadAt{{At: at(min(5)), SHA: h3}, {At: at(min(15)), SHA: h4}, {At: at(min(35)), SHA: h6}}
	bounded := []HeadAt{{At: at(min(5)), SHA: h3}, {At: at(min(15)), SHA: h4}, {At: at(min(25)), SHA: h5}, {At: at(min(35)), SHA: h6}}
	breakWords := "the repository activity's push 7 at " + ts(min(35)) + " moves refs/heads/two from " + short(h5) +
		", and the item before it left it at " + short(h4)
	unboundNote := "the head of #2: unread from " + ts(min(15)) + " to " + ts(min(35)) + ": " + breakWords +
		"; no check suite bounds the push of " + short(h5) + ": "
	// h5Commit makes the fixture's commits of #2 give h5 a commit date and check suites, more past
	// them where more is set.
	h5Commit := func(committed time.Duration, more bool, suites ...any) func(*recorderFake) {
		return func(f *recorderFake) {
			commits := f.graphQL["commits|2|<nil>"].(map[string]any)["repository"].(map[string]any)["pullRequest"].(map[string]any)["commits"].(map[string]any)
			commits["nodes"].([]any)[2] = prCommit(h5, committed, more, suites...)
		}
	}
	for _, row := range []struct {
		name   string
		spoil  func(*recorderFake)
		heads  []HeadAt
		unread []Unread
		sent   int
		note   string
	}{
		{"a suite in the break", h5Commit(min(20), false, checkSuite("push", min(21)), checkSuite("pull_request", min(25))), bounded, headUnread(min(20), min(25)), 1,
			"the head of #2: " + short(h5) + " from " + ts(min(25)) + ", unread from " + ts(min(20)) + " to then: " + breakWords +
				"; the first check suite of a pull_request or pull_request_target workflow run at " + short(h5) + " was created at " + ts(min(25)) +
				", and its push came after the item before and after its commit date " + ts(min(20))},
		{"a commit date before the item before", h5Commit(min(10), false, checkSuite("pull_request_target", min(25))), bounded, headUnread(min(15), min(25)), 1,
			"the head of #2: " + short(h5) + " from " + ts(min(25)) + ", unread from " + ts(min(15)) + " to then: " + breakWords},
		{"no pull_request suite", nil, unbounded, headUnread(min(15), min(35)), 1,
			unboundNote + "it is no commit of #2 that GitHub answers with a check suite of a pull_request or pull_request_target workflow run among the ten read"},
		{"a suite after the break", h5Commit(min(20), false, checkSuite("pull_request", min(36))), unbounded, headUnread(min(15), min(35)), 1,
			unboundNote + "its first pull_request check suite, created at " + ts(min(36)) + ", is not within the break while #2 is open"},
		{"more suites than the ten read", h5Commit(min(20), true, checkSuite("pull_request", min(25))), unbounded, headUnread(min(15), min(35)), 1,
			unboundNote + "it holds more check suites than the ten read, so its first pull_request check suite is not known"},
		{"its commits unread", func(f *recorderFake) { f.fail["commits|2|<nil>"] = readAttempts }, unbounded, headUnread(min(15), min(35)), readAttempts,
			unboundNote + "the check suites of its commits are unread (4 reads failed, the last with: the fake fails commits|2|<nil>)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			f.commits[h5] = f.commits[h3]
			if row.spoil != nil {
				row.spoil(f)
			}
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			same(t, "#2's Heads", rec.Pulls[1].Heads, row.heads)
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Fact == "the head of #2" {
					unread = append(unread, u)
				}
			}
			same(t, "the Unread of #2's head", unread, row.unread)
			if f.sent["commits|2|<nil>"] != row.sent {
				t.Errorf("the recorder sent commits|2|<nil> %d times, want %d", f.sent["commits|2|<nil>"], row.sent)
			}
			if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, row.note) }) {
				t.Errorf("the notes say nothing of %q:\n%s", row.note, strings.Join(rec.Notes, "\n"))
			}
		})
	}
}

// Where a pull request's timeline ends open and GitHub answers it closed now (not merged) with a
// closedAt after the timeline's last state change, the recorder closes it at closedAt with a Note
// and no Unread. A closedAt at or before the last state change, or a pull request GitHub answers
// merged now, keeps the Unread and its Note.
func TestRecorderClosesAPullRequestFromClosedAtWithoutClosedEvent(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	dur := func(n int) *time.Duration { return new(min(n)) }
	stateUnread := []Unread{{Fact: "the state of #2", Pull: 2, Kind: UnreadState, From: at(min(5)), To: at(time.Hour)}}
	for _, row := range []struct {
		name     string
		closed   *time.Duration
		merged   *time.Duration
		merge    string
		timeline []any
		states   []StateAt
		unread   []Unread
		note     string
	}{
		{"closed with no ClosedEvent", dur(30), nil, "", nil,
			[]StateAt{{At: at(min(5)), State: "open"}, {At: at(min(30)), State: "closed"}}, nil,
			"the state of #2: closed at " + ts(min(30)) + " from closedAt: its timeline ends open with no ClosedEvent, and GitHub answers it closed now"},
		{"reopened then closed with no second ClosedEvent", dur(30), nil, "",
			[]any{item("ClosedEvent", min(10), nil), item("ReopenedEvent", min(20), nil)},
			[]StateAt{{At: at(min(5)), State: "open"}, {At: at(min(10)), State: "closed"}, {At: at(min(20)), State: "open"}, {At: at(min(30)), State: "closed"}}, nil,
			"the state of #2: closed at " + ts(min(30)) + " from closedAt: its timeline ends open with no ClosedEvent, and GitHub answers it closed now"},
		{"closedAt before last state change", dur(15), nil, "",
			[]any{item("ClosedEvent", min(10), nil), item("ReopenedEvent", min(20), nil)},
			[]StateAt{{At: at(min(5)), State: "open"}, {At: at(min(10)), State: "closed"}, {At: at(min(20)), State: "open"}}, stateUnread,
			"the state of #2: unread: its timeline ends open, and GitHub answers it closed now"},
		{"closedAt at last state change", dur(20), nil, "",
			[]any{item("ClosedEvent", min(10), nil), item("ReopenedEvent", min(20), nil)},
			[]StateAt{{At: at(min(5)), State: "open"}, {At: at(min(10)), State: "closed"}, {At: at(min(20)), State: "open"}}, stateUnread,
			"the state of #2: unread: its timeline ends open, and GitHub answers it closed now"},
		{"merged with no MergedEvent", dur(30), dur(30), m1, nil,
			[]StateAt{{At: at(min(5)), State: "open"}}, stateUnread,
			"the state of #2: unread: its timeline ends open, and GitHub answers it merged now"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			two := pullNode(2, "second title", "two", h6, "o/r", min(5), min(36), row.closed, row.merged, row.merge)
			items := append([]any{
				item("BaseRefChangedEvent", min(20), map[string]any{"previousRefName": "one", "currentRefName": "main"}),
				item("RenamedTitleEvent", min(25), map[string]any{"previousTitle": "first title", "currentTitle": "second title"}),
			}, row.timeline...)
			f.graphQL["pull|2"] = detail(two, "Fixes the thing.\n\nDispatch: RPL-2\n", nil,
				map[string]any{"totalCount": 0, "pageInfo": page("")["pageInfo"], "nodes": []any{}},
				page("", items...))
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			same(t, "#2's States", rec.Pulls[1].States, row.states)
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Fact == "the state of #2" {
					unread = append(unread, u)
				}
			}
			same(t, "the Unread of #2's state", unread, row.unread)
			if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, row.note) }) {
				t.Errorf("the notes say nothing of %q:\n%s", row.note, strings.Join(rec.Notes, "\n"))
			}
		})
	}
}

// GitHub cannot add a queued pull request to the merge queue, so where a timeline adds one again
// with no removal between (cybermonklabs/legion#4601 on 2026-11-25), it left the queue at a time
// the timeline does not give: the recorder ends the stay at the second entry with no reason,
// opens a stay there that the merge ends, and records the pull request's queue stays as unread
// from the first entry to the second.
func TestRecorderEndsAQueueStayUnreadAtAnEntryWithNoRemovalBefore(t *testing.T) {
	t.Parallel()
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	f := recorderFixture(t)
	f.graphQL["RecorderTimeline|1|t1"] = map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": page("",
		item("RemovedFromStackEvent", min(20), map[string]any{"stackId": "S_7", "stackNumber": 7}),
		item("AddedToMergeQueueEvent", min(30), nil),
		item("AddedToMergeQueueEvent", min(35), nil),
		item("MergedEvent", min(40), map[string]any{"commit": map[string]any{"oid": m1}}),
		item("ClosedEvent", min(40)+time.Second, nil))}}}
	rec, _, err := recordFixture(f, RecordOptions{})
	if err != nil {
		t.Fatal(err)
	}
	same(t, "#1's Queue", rec.Pulls[0].Queue, []QueueStay{
		{Entered: at(min(30)), Left: atPtr(min(35)), Reason: ""},
		{Entered: at(min(35)), Left: atPtr(min(40)), Reason: "merged"},
	})
	var unread []Unread
	for _, u := range rec.Unread {
		if u.Kind == UnreadQueue {
			unread = append(unread, u)
		}
	}
	same(t, "the Unread of the merge queue", unread, []Unread{
		{Fact: "the merge queue stays of #1", Pull: 1, Kind: UnreadQueue, From: at(min(30)), To: at(min(35))},
	})
	note := "the merge queue stays of #1: unread from " + ts(min(30)) + " to " + ts(min(35)) + ": its timeline adds it to the merge queue again then"
	if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, note) }) {
		t.Errorf("the notes say nothing of %q:\n%s", note, strings.Join(rec.Notes, "\n"))
	}
}

// Where a pull request's commits no longer list a head commit (for instance after a later force
// push), the recorder reads the commit alone by oid and bounds its push by the same first
// pull_request or pull_request_target check suite rule. A failed oid read, a missing object, or
// more than ten check suites keeps the Unread with the reason in its Note. The same holds for a
// fork pull request's timeline commit that its commits list omits.
func TestRecorderReadsAnUnlistedHeadCommitByOID(t *testing.T) {
	min := func(n int) time.Duration { return time.Duration(n) * time.Minute }
	headUnread := func(from, to time.Duration) []Unread {
		return []Unread{{Fact: "the head of #2", Pull: 2, Kind: UnreadState, From: at(from), To: at(to)}}
	}
	unbounded := []HeadAt{{At: at(min(5)), SHA: h3}, {At: at(min(15)), SHA: h4}, {At: at(min(35)), SHA: h6}}
	bounded := []HeadAt{{At: at(min(5)), SHA: h3}, {At: at(min(15)), SHA: h4}, {At: at(min(25)), SHA: h5}, {At: at(min(35)), SHA: h6}}
	breakWords := "the repository activity's push 7 at " + ts(min(35)) + " moves refs/heads/two from " + short(h5) +
		", and the item before it left it at " + short(h4)
	unboundNote := "the head of #2: unread from " + ts(min(15)) + " to " + ts(min(35)) + ": " + breakWords +
		"; no check suite bounds the push of " + short(h5) + ": "
	omitH5 := func(f *recorderFake) {
		f.graphQL["commits|2|<nil>"] = commitsPage("",
			prCommit(h3, min(4), false, checkSuite("pull_request", min(5))),
			prCommit(h4, min(14), false, checkSuite("pull_request", min(15))),
			prCommit(h6, min(34), false, checkSuite("pull_request", min(35))))
	}
	for _, row := range []struct {
		name   string
		setup  func(*recorderFake)
		heads  []HeadAt
		unread []Unread
		sent   int
		note   string
	}{
		{"read by oid with a suite", func(f *recorderFake) {
			f.graphQL["commitSuites|"+h5] = commitSuitesAnswer(min(20), false, checkSuite("push", min(21)), checkSuite("pull_request", min(25)))
		}, bounded, headUnread(min(20), min(25)), 1,
			"the head of #2: " + short(h5) + " from " + ts(min(25)) + ", unread from " + ts(min(20)) + " to then: " + breakWords +
				"; the first check suite of a pull_request or pull_request_target workflow run at " + short(h5) + " (read by oid) was created at " + ts(min(25))},
		{"oid read fails", func(f *recorderFake) {
			f.fail["commitSuites|"+h5] = readAttempts
		}, unbounded, headUnread(min(15), min(35)), readAttempts,
			unboundNote + "its check suites read by oid are unread (4 reads failed, the last with: the fake fails commitSuites|" + h5 + ")"},
		{"oid object missing", func(f *recorderFake) {
			f.graphQL["commitSuites|"+h5] = map[string]any{"repository": map[string]any{"object": nil}}
		}, unbounded, headUnread(min(15), min(35)), 1,
			unboundNote + "GitHub holds no commit " + short(h5)},
		{"oid has more than ten suites", func(f *recorderFake) {
			f.graphQL["commitSuites|"+h5] = commitSuitesAnswer(min(20), true, checkSuite("pull_request", min(25)))
		}, unbounded, headUnread(min(15), min(35)), 1,
			unboundNote + "it holds more check suites than the ten read, so its first pull_request check suite is not known"},
		{"oid has no pull_request suite", func(f *recorderFake) {
			f.graphQL["commitSuites|"+h5] = commitSuitesAnswer(min(20), false, checkSuite("push", min(21)))
		}, unbounded, headUnread(min(15), min(35)), 1,
			unboundNote + "GitHub answers it by oid with no check suite of a pull_request or pull_request_target workflow run among the ten read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			f.commits[h5] = f.commits[h3]
			omitH5(f)
			row.setup(f)
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			same(t, "#2's Heads", rec.Pulls[1].Heads, row.heads)
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Fact == "the head of #2" {
					unread = append(unread, u)
				}
			}
			same(t, "the Unread of #2's head", unread, row.unread)
			if f.sent["commitSuites|"+h5] != row.sent {
				t.Errorf("the recorder sent commitSuites|%s %d times, want %d", h5, f.sent["commitSuites|"+h5], row.sent)
			}
			if !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, row.note) }) {
				t.Errorf("the notes say nothing of %q:\n%s", row.note, strings.Join(rec.Notes, "\n"))
			}
		})
	}

	opened := -2 * time.Hour
	pushTime := func(from, to time.Duration) Unread {
		return Unread{Fact: "the push time of #4", Pull: 4, Kind: UnreadState, From: at(from), To: at(to)}
	}
	for _, row := range []struct {
		name   string
		setup  func(*recorderFake)
		heads  []HeadAt
		unread []Unread
		sent   int
		note   string
	}{
		{"fork timeline commit read by oid with a suite", func(f *recorderFake) {
			f.graphQL["commitSuites|"+fk2] = commitSuitesAnswer(min(10), false, checkSuite("pull_request_target", min(18)), checkSuite("pull_request", min(15)))
		},
			[]HeadAt{{At: at(opened), SHA: fk1}, {At: at(min(15)), SHA: fk2}, {At: at(min(30)), SHA: fk3}, {At: at(min(35)), SHA: fk4}, {At: at(min(40)), SHA: fk5}},
			[]Unread{pushTime(min(10), min(15)), pushTime(min(30), min(35)), pushTime(min(35), min(40))}, 1, ""},
		{"fork timeline commit oid read fails", func(f *recorderFake) {
			f.fail["commitSuites|"+fk2] = readAttempts
		},
			[]HeadAt{{At: at(opened), SHA: fk1}, {At: at(min(10)), SHA: fk2}, {At: at(min(30)), SHA: fk3}, {At: at(min(35)), SHA: fk4}, {At: at(min(40)), SHA: fk5}},
			[]Unread{pushTime(min(10), min(30)), pushTime(min(30), min(35)), pushTime(min(35), min(40))}, readAttempts,
			"#4: " + short(fk2) + ": its check suites read by oid are unread (4 reads failed, the last with: the fake fails commitSuites|" + fk2 + ")"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recorderFixture(t)
			forkFour(f)
			f.graphQL["commits|4|<nil>"] = commitsPage("k1", prCommit(fk1, min(-130), false, checkSuite("pull_request", min(-119))))
			row.setup(f)
			rec, _, err := recordFixture(f, RecordOptions{})
			if err != nil {
				t.Fatal(err)
			}
			same(t, "#4's Heads", rec.Pulls[3].Heads, row.heads)
			var unread []Unread
			for _, u := range rec.Unread {
				if u.Pull == 4 {
					unread = append(unread, u)
				}
			}
			same(t, "the Unread of #4", unread, row.unread)
			if f.sent["commitSuites|"+fk2] != row.sent {
				t.Errorf("the recorder sent commitSuites|%s %d times, want %d", fk2, f.sent["commitSuites|"+fk2], row.sent)
			}
			if row.note != "" && !slices.ContainsFunc(rec.Notes, func(n string) bool { return strings.Contains(n, row.note) }) {
				t.Errorf("the notes say nothing of %q:\n%s", row.note, strings.Join(rec.Notes, "\n"))
			}
		})
	}
}
