package githubapp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A reader that pages by GitHub's Link header reads each page conditionally and still returns the
// whole list. GitHub's ETag covers a page's body alone and its 304 carries no Link, so a page whose
// body has not changed can since have gained a next page, and a full last page a page after it,
// though the Link kept with its answer names neither. Each row but 9 and 10 reads twice from
// linkGitHub with one of the three readers, and between the two readings the list grows, or in
// the rows of 8 nothing changes. The second reading sends, for every page the first read, the ETag
// of the first reading's answer as If-None-Match (linkRevalidated), and returns every item the
// list then holds, each by its identity and in GitHub's order (linkRead). Where nothing changed,
// GitHub answers every request of the second reading 304, with no body and no Link, and the
// reading still reaches each page the first reached and returns what the first returned: the
// kept bodies and the kept Links are what it read (linkReplayed). ReadConditionalWithin keeps its
// callers' own validators (rows 9 and 10): it sends the one it is given and answers GitHub's 304
// as it came, and with none it sends none and keeps nothing for a later automatic read.
func TestALinkPagedReadIsConditionalAndComplete(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read linkReader
		// seed fills the stand-in before the first reading, and grow changes it before the second;
		// a nil grow changes nothing.
		seed, grow func(*linkGitHub)
		// first and then are the identities the first and the second reading return, in order.
		first, then []string
		// moved names each page of the first reading that the change moved, so that the second
		// asks for it no more: a delivery listing's cursor names the attempt a page starts at, and
		// a newer attempt moves every page but the newest along by one.
		moved []string
	}{
		{
			name:  "1 ListIssueCommentsSince, 100 comments then 101",
			read:  linkComments,
			seed:  func(f *linkGitHub) { f.addComments(100) },
			grow:  func(f *linkGitHub) { f.addComments(1) },
			first: linkIDs("comment", 1, 100),
			then:  linkIDs("comment", 1, 101),
		},
		{
			name:  "2 ListIssueCommentsSince, 200 comments then 201",
			read:  linkComments,
			seed:  func(f *linkGitHub) { f.addComments(200) },
			grow:  func(f *linkGitHub) { f.addComments(1) },
			first: linkIDs("comment", 1, 200),
			then:  linkIDs("comment", 1, 201),
		},
		{
			name:  "3 ListIssueCommentsSince, 150 comments then 201",
			read:  linkComments,
			seed:  func(f *linkGitHub) { f.addComments(150) },
			grow:  func(f *linkGitHub) { f.addComments(51) },
			first: linkIDs("comment", 1, 150),
			then:  linkIDs("comment", 1, 201),
		},
		{
			name:  "4 NewestIssueCloseEventSince, 100 events then a close after them",
			read:  linkCloseEvent,
			seed:  func(f *linkGitHub) { f.addEvents(100, 40) },
			grow:  func(f *linkGitHub) { f.addEvents(1, 101) },
			first: linkClose(40),
			then:  linkClose(101),
		},
		{
			name:  "5 NewestIssueCloseEventSince, 200 events then a close after them",
			read:  linkCloseEvent,
			seed:  func(f *linkGitHub) { f.addEvents(200, 150) },
			grow:  func(f *linkGitHub) { f.addEvents(1, 201) },
			first: linkClose(150),
			then:  linkClose(201),
		},
		{
			name:  "6 NewestIssueCloseEventSince, 150 events then 51 more ending in a close",
			read:  linkCloseEvent,
			seed:  func(f *linkGitHub) { f.addEvents(150, 120) },
			grow:  func(f *linkGitHub) { f.addEvents(51, 201) },
			first: linkClose(120),
			then:  linkClose(201),
		},
		{
			name:  "7 DeliveryPage, 150 attempts then a newer one",
			read:  linkDeliveries,
			seed:  func(f *linkGitHub) { f.addDeliveries(150) },
			grow:  func(f *linkGitHub) { f.addDeliveries(1) },
			first: linkIDs("delivery", 150, 1),
			then:  linkIDs("delivery", 151, 1),
			moved: []string{"deliveries cursor v1_50"},
		},
		{
			name:  "8 ListIssueCommentsSince, 250 comments unchanged",
			read:  linkComments,
			seed:  func(f *linkGitHub) { f.addComments(250) },
			first: linkIDs("comment", 1, 250),
			then:  linkIDs("comment", 1, 250),
		},
		{
			name:  "8 NewestIssueCloseEventSince, 250 events unchanged",
			read:  linkCloseEvent,
			seed:  func(f *linkGitHub) { f.addEvents(250, 180) },
			first: linkClose(180),
			then:  linkClose(180),
		},
		{
			name:  "8 DeliveryPage, 150 attempts unchanged",
			read:  linkDeliveries,
			seed:  func(f *linkGitHub) { f.addDeliveries(150) },
			first: linkIDs("delivery", 150, 1),
			then:  linkIDs("delivery", 150, 1),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, github := newLinkGitHub(t)
			token := linkToken(t, client)
			row.seed(github)
			linkRead(t, "first", row.read, client, token, row.first)
			first := github.take()
			if len(first) == 0 {
				t.Fatal("the first reading asked GitHub for no page")
			}
			if row.grow != nil {
				row.grow(github)
			}
			linkRead(t, "second", row.read, client, token, row.then)
			second := github.take()
			linkRevalidated(t, first, second, row.moved)
			if row.grow == nil {
				linkReplayed(t, first, second)
			}
		})
	}

	t.Run("9 ReadConditionalWithin sends its caller's validator and answers GitHub's 304 as it came", func(t *testing.T) {
		t.Parallel()
		client, github := newLinkGitHub(t)
		token := linkToken(t, client)
		github.addComments(150)
		// The client's own automatic read of the page comes first, so a client that keeps answers
		// holds one for this URL, which ReadConditionalWithin neither sends nor answers with.
		body, status, header, err := client.Read(t.Context(), token, linkCommentsPage)
		if err != nil || status != http.StatusOK || header.Get("Link") == "" {
			t.Fatalf("read %s: status %d, Link %q, %v; want 200 with a Link", linkCommentsPage, status, header.Get("Link"), err)
		}
		current, link := header.Get("ETag"), header.Get("Link")
		if read := github.take(); len(read) != 1 || read[0].etag != current {
			t.Fatalf("the automatic read sent %+v, want one GET answered under the ETag %s it returned", read, current)
		}
		for _, row := range []struct {
			name, validator string
			status          int
		}{
			{name: "the ETag of the page's answer", validator: current, status: http.StatusNotModified},
			{name: "the ETag of an answer since changed", validator: `"0000000000000000"`, status: http.StatusOK},
		} {
			got, status, header, err := client.ReadConditionalWithin(t.Context(), token, linkCommentsPage, row.validator, responseLimit)
			sent := github.take()
			if err != nil {
				t.Errorf("ReadConditionalWithin with %s: %v", row.name, err)
				continue
			}
			if len(sent) != 1 || sent[0].ifNoneMatch != row.validator {
				t.Errorf("ReadConditionalWithin with %s sent %+v, want one GET with If-None-Match %s", row.name, sent, row.validator)
			}
			if row.status == http.StatusNotModified {
				if status != http.StatusNotModified || len(got) != 0 || header.Get("Link") != "" {
					t.Errorf("ReadConditionalWithin with %s answered status %d, %d bytes and Link %q, want GitHub's 304 as it came: no body and no Link", row.name, status, len(got), header.Get("Link"))
				}
			} else if status != http.StatusOK || string(got) != string(body) || header.Get("Link") != link {
				t.Errorf("ReadConditionalWithin with %s answered status %d, %d bytes and Link %q, want GitHub's 200 with the page's %d bytes and Link %q", row.name, status, len(got), header.Get("Link"), len(body), link)
			}
		}
	})

	t.Run("10 ReadConditionalWithin with no validator sends none and keeps nothing", func(t *testing.T) {
		t.Parallel()
		client, github := newLinkGitHub(t)
		token := linkToken(t, client)
		github.addComments(150)
		body, status, header, err := client.ReadConditionalWithin(t.Context(), token, linkCommentsPage, "", responseLimit)
		sent := github.take()
		if err != nil || status != http.StatusOK || len(sent) != 1 || sent[0].ifNoneMatch != "" {
			t.Fatalf("ReadConditionalWithin with no validator: status %d, %v, sent %+v; want 200 to one GET with no If-None-Match", status, err, sent)
		}
		link := header.Get("Link")
		// Two automatic reads of the page follow. The first finds nothing kept of
		// ReadConditionalWithin's answer, so it sends no If-None-Match; the second sends the ETag of
		// the first's answer, so the client does keep what its automatic reads are answered, and kept
		// nothing of ReadConditionalWithin's.
		for i, want := range []string{"", sent[0].etag} {
			got, status, header, err := client.Read(t.Context(), token, linkCommentsPage)
			asked := github.take()
			if err != nil || status != http.StatusOK || string(got) != string(body) || header.Get("Link") != link {
				t.Errorf("automatic read %d: status %d, %v, %d bytes and Link %q; want 200 with the page's %d bytes and Link %q", i+1, status, err, len(got), header.Get("Link"), len(body), link)
			}
			if len(asked) != 1 || asked[0].ifNoneMatch != want {
				t.Errorf("automatic read %d sent %+v, want one GET with If-None-Match %q", i+1, asked, want)
			}
		}
	})
}

// A pull request's commits, which walkPages lists by GitHub's Link, stay complete when a 304
// replays a full page. The first reading of 100 commits is one full page whose Link names no
// other. After a 101st commit GitHub answers that page 304, with no body and no Link, so the
// replayed page carries the kept Link, which names no next page. The second reading still reads
// the page after it and returns all 101 commits, each in its place, and it sends the first
// reading's ETag for page 1 (linkRevalidated).
func TestAPagedCommitListThatGainsAPageBehindANotModifiedIsComplete(t *testing.T) {
	t.Parallel()
	client, github := newLinkGitHub(t)
	token := linkToken(t, client)
	github.addCommits(100)
	linkRead(t, "first", linkCommitMessages, client, token, linkIDs("commit", 1, 100))
	first := github.take()
	github.addCommits(1)
	linkRead(t, "second", linkCommitMessages, client, token, linkIDs("commit", 1, 101))
	second := github.take()
	linkRevalidated(t, first, second, nil)
	var ok, notModified int
	for _, request := range second {
		switch request.status {
		case http.StatusOK:
			ok++
		case http.StatusNotModified:
			notModified++
		}
	}
	t.Logf("GitHub's answers to the second reading of the commits: %d 200, %d 304", ok, notModified)
	if notModified == 0 {
		t.Errorf("GitHub answered no page of the second reading 304: no page was replayed")
	}
}

// A pull request's files and a commit's pull requests, which walkPages lists by GitHub's Link,
// stay complete when a 304 replays a full page, as a pull request's commits do. The first reading
// is one full page, of the reader's page size, whose Link names no other. After one more item
// GitHub answers that page 304, with no body and no Link, so the replayed page carries the kept
// Link, which names no next page. The second reading still reads the page after it and returns
// every item, each in its place, and it sends the first reading's ETag for page 1
// (linkRevalidated).
func TestAPagedFileOrPullListThatGainsAPageBehindANotModifiedIsComplete(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kind string
		full       int
		add        func(*linkGitHub, int)
		read       linkReader
	}{
		{name: "a pull request's files", kind: "file", full: 100, add: (*linkGitHub).addFiles, read: linkPullFiles},
		{name: "a commit's pull requests", kind: "pull", full: commitPullsPerPage, add: (*linkGitHub).addPulls, read: linkCommitPulls},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, github := newLinkGitHub(t)
			token := linkToken(t, client)
			row.add(github, row.full)
			linkRead(t, "first", row.read, client, token, linkIDs(row.kind, 1, row.full))
			first := github.take()
			row.add(github, 1)
			linkRead(t, "second", row.read, client, token, linkIDs(row.kind, 1, row.full+1))
			second := github.take()
			linkRevalidated(t, first, second, nil)
			if !slices.ContainsFunc(second, func(request linkRequest) bool { return request.status == http.StatusNotModified }) {
				t.Errorf("GitHub answered no page of the second reading 304: no page was replayed")
			}
		})
	}
}

// A listing that fails rather than stand short at its cap does so behind a replayed page too: a
// commit's pull requests read with a cap of one page are one full page, and after one more pull
// request GitHub answers that page 304, whose kept Link names no next page. The page may not be the
// last, so the second reading fails with the cap's PageLimitError, as it would on a page whose Link
// named a next page, and sends no request past its cap.
func TestAListingAtItsCapAfterAReplayedFullPageFails(t *testing.T) {
	t.Parallel()
	client, github := newLinkGitHub(t)
	read := func() ([]string, error) {
		var numbers []string
		err := client.ListCommitPullRequests(t.Context(), "acme", "widgets", mainCommit, 1, nil, func(body []byte) error {
			var pulls []struct {
				Number int `json:"number"`
			}
			if err := json.Unmarshal(body, &pulls); err != nil {
				return err
			}
			for _, pull := range pulls {
				numbers = append(numbers, "pull "+strconv.Itoa(pull.Number))
			}
			return nil
		})
		return numbers, err
	}
	github.addPulls(commitPullsPerPage)
	if got, err := read(); err != nil || !slices.Equal(got, linkIDs("pull", 1, commitPullsPerPage)) {
		t.Fatalf("the first reading answered %d pull requests, %v; want the %d of its one page", len(got), err, commitPullsPerPage)
	}
	github.take()
	github.addPulls(1)
	_, err := read()
	var capped PageLimitError
	if !errors.As(err, &capped) || capped != 1 {
		t.Fatalf("the second reading, at its cap behind a replayed full page, answered %v, want PageLimitError(1)", err)
	}
	second := github.take()
	if len(second) != 1 || second[0].status != http.StatusNotModified {
		t.Fatalf("the second reading was answered %+v, want its one page 304 and no request past its cap", second)
	}
}

// BranchRuleChecks keeps its caller's validator, so when GitHub answers its first page 304 with a
// Link, its read of that page again sends no If-None-Match, though the client keeps an answer to
// that very URL from a Read before it, and its result holds the checks of both pages.
func TestTheRulesReReadAfterANotModifiedIsUnconditional(t *testing.T) {
	t.Parallel()
	const rules = "/repos/acme/widgets/rules/branches/main"
	const etag = `"rules-1"`
	type sent struct {
		page, ifNoneMatch string
		status            int
	}
	var mu sync.Mutex
	var requests []sent
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_rules_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET "+rules, func(w http.ResponseWriter, r *http.Request) {
		request := sent{page: cmp.Or(r.URL.Query().Get("page"), "1"), ifNoneMatch: r.Header.Get("If-None-Match"), status: http.StatusOK}
		body := `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"two"}]}}]`
		if request.page == "1" {
			second := fmt.Sprintf("http://%s%s?page=2&per_page=100", r.Host, rules)
			w.Header().Set("ETag", etag)
			w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next", <%s>; rel="last"`, second, second))
			body = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"one"}]}}]`
			if request.ifNoneMatch == etag {
				request.status = http.StatusNotModified
			}
		}
		mu.Lock()
		requests = append(requests, request)
		mu.Unlock()
		if request.status == http.StatusNotModified {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = fmt.Fprint(w, body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	token := linkToken(t, client)
	// The URL BranchRuleChecks reads its first page at, so the client keeps an answer to it.
	if _, status, _, err := client.Read(t.Context(), token, rules+"?page=1&per_page=100"); err != nil || status != http.StatusOK {
		t.Fatalf("read the first page of the rules: status %d, %v; want 200", status, err)
	}
	discarded := false
	result, err := client.BranchRuleChecks(t.Context(), token, "acme", "widgets", "main", 10, etag, nil, func() { discarded = true })
	if err != nil {
		t.Fatalf("BranchRuleChecks: %v", err)
	}
	mu.Lock()
	got := slices.Clone(requests)
	mu.Unlock()
	want := []sent{
		{page: "1", status: http.StatusOK},
		{page: "1", ifNoneMatch: etag, status: http.StatusNotModified},
		{page: "1", status: http.StatusOK},
		{page: "2", status: http.StatusOK},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("GitHub was sent %+v, want %+v: the Read, the caller's validator answered 304 with a Link, and the read of page 1 again with no If-None-Match before page 2", got, want)
	}
	if !discarded || result.NotModified || !slices.Equal(result.Required, []string{"one", "two"}) {
		t.Fatalf("BranchRuleChecks answered %+v and discarded its validator %t, want the checks one and two of both pages and the validator discarded", result, discarded)
	}
}

// linkCommitMessages is PullRequestCommitMessages of the stand-in's pull request: each commit by
// its message, which names it as linkIDs does.
func linkCommitMessages(ctx context.Context, client *Client, token string) ([]string, error) {
	messages, _, err := client.PullRequestCommitMessages(ctx, "acme", "widgets", 7, 10, responseLimit, func() (string, error) { return token, nil }, nil)
	return messages, err
}

// linkPullFiles is ListPullRequestFiles of the stand-in's pull request: each file by its name.
func linkPullFiles(ctx context.Context, client *Client, _ string) ([]string, error) {
	var names []string
	err := client.ListPullRequestFiles(ctx, "acme", "widgets", 7, 100, 10, nil, func(body []byte) error {
		var files []struct {
			Filename string `json:"filename"`
		}
		if err := json.Unmarshal(body, &files); err != nil {
			return err
		}
		for _, file := range files {
			names = append(names, file.Filename)
		}
		return nil
	})
	return names, err
}

// linkCommitPulls is ListCommitPullRequests of mainCommit: each pull request by its number.
func linkCommitPulls(ctx context.Context, client *Client, _ string) ([]string, error) {
	var numbers []string
	err := client.ListCommitPullRequests(ctx, "acme", "widgets", mainCommit, 10, nil, func(body []byte) error {
		var pulls []struct {
			Number int `json:"number"`
		}
		if err := json.Unmarshal(body, &pulls); err != nil {
			return err
		}
		for _, pull := range pulls {
			numbers = append(numbers, "pull "+strconv.Itoa(pull.Number))
		}
		return nil
	})
	return numbers, err
}

// linkCloser is the actor of the close events the close event reader's match accepts.
const linkCloser = "legion-implementer[bot]"

// linkCommentsPage is the first page of the stand-in issue's comments, as ReadConditionalWithin's
// callers name a path.
const linkCommentsPage = "/repos/acme/widgets/issues/7/comments?per_page=100"

// linkEpoch is the since of every reading; the nth item of each of the stand-in's lists is dated
// n seconds after it (linkMoment).
var linkEpoch = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// linkMoment is the date of the nth item of a list, as GitHub writes a date.
func linkMoment(n int) string {
	return linkEpoch.Add(time.Duration(n) * time.Second).Format(time.RFC3339)
}

// linkReader is one of the readers that page by GitHub's Link header, reading the stand-in: the
// identities of what it returned, in the order it returned them.
type linkReader func(ctx context.Context, client *Client, token string) ([]string, error)

// linkComments is ListIssueCommentsSince of the stand-in's issue: each comment by its ID.
func linkComments(ctx context.Context, client *Client, token string) ([]string, error) {
	comments, err := client.ListIssueCommentsSince(ctx, token, "acme", "widgets", 7, linkEpoch)
	var ids []string
	for _, comment := range comments {
		ids = append(ids, "comment "+strconv.FormatInt(comment.ID, 10))
	}
	return ids, err
}

// linkCloseEvent is NewestIssueCloseEventSince of the stand-in's issue, for a close by linkCloser:
// the event it found by its place on the issue's timeline (its date, linkMoment), its kind and its
// actor, and nothing where it found none.
func linkCloseEvent(ctx context.Context, client *Client, token string) ([]string, error) {
	event, found, err := client.NewestIssueCloseEventSince(ctx, token, "acme", "widgets", 7, linkEpoch, func(event IssueEvent) bool {
		return event.Actor.Login == linkCloser
	})
	if err != nil || !found {
		return nil, err
	}
	return []string{fmt.Sprintf("event %d %s by %s", int(event.CreatedAt.Sub(linkEpoch)/time.Second), event.Event, event.Actor.Login)}, nil
}

// linkDeliveries is the App webhook's attempts, read with DeliveryPage from the first page through
// each page's Next to the last, as the redelivery sweep's listing reads them: each attempt by its
// ID.
func linkDeliveries(ctx context.Context, client *Client, _ string) ([]string, error) {
	var ids []string
	link := ""
	for {
		page, err := client.DeliveryPage(ctx, link)
		if err != nil {
			return ids, err
		}
		for _, delivery := range page.Attempts {
			ids = append(ids, "delivery "+strconv.FormatInt(delivery.ID, 10))
		}
		if page.Next == "" {
			return ids, nil
		}
		link = page.Next
	}
}

// linkIDs is the identities of kind numbered from from to to, counting down where to is below
// from, as linkComments and linkDeliveries name them.
func linkIDs(kind string, from, to int) []string {
	step := 1
	if to < from {
		step = -1
	}
	var ids []string
	for n := from; n != to+step; n += step {
		ids = append(ids, kind+" "+strconv.Itoa(n))
	}
	return ids
}

// linkClose is the identity linkCloseEvent gives the nth event of the timeline, a close by
// linkCloser.
func linkClose(n int) []string {
	return []string{fmt.Sprintf("event %d closed by %s", n, linkCloser)}
}

// linkToken is a token the client minted for installation 1, so each read with it carries that
// installation's scope (TokenScope).
func linkToken(t *testing.T, client *Client) string {
	t.Helper()
	token, err := client.Token(t.Context(), 1)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	return token
}

// linkRead reads with read and fails t unless it returns want, each identity in its place.
func linkRead(t *testing.T, reading string, read linkReader, client *Client, token string, want []string) {
	t.Helper()
	got, err := read(t.Context(), client, token)
	if err != nil {
		t.Fatalf("the %s reading: %v", reading, err)
	}
	if !slices.Equal(got, want) {
		at := 0
		for at < len(got) && at < len(want) && got[at] == want[at] {
			at++
		}
		t.Errorf("the %s reading returned %d items, want %d; the first that differs is item %d, %s where want %s", reading, len(got), len(want), at+1, linkItem(got, at), linkItem(want, at))
	}
}

// linkItem is the identity at in list, or "none" past its end.
func linkItem(list []string, at int) string {
	if at < len(list) {
		return list[at]
	}
	return "none"
}

// linkRevalidated fails t unless second, the requests of a reading, asked for each page that
// first, the requests of the reading before it, was answered 200, other than those moved names,
// at least once with the ETag of first's answer as its If-None-Match.
func linkRevalidated(t *testing.T, first, second []linkRequest, moved []string) {
	t.Helper()
	for _, read := range first {
		if read.status != http.StatusOK || slices.Contains(moved, read.page) {
			continue
		}
		var sent []string
		for _, again := range second {
			if again.page == read.page {
				sent = append(sent, again.ifNoneMatch)
			}
		}
		if !slices.Contains(sent, read.etag) {
			t.Errorf("the second reading asked for %s with If-None-Match %q, want the ETag of the first reading's answer, %s", read.page, sent, read.etag)
		}
	}
}

// linkReplayed fails t unless second, a reading of a list nothing changed in since first read it,
// asked for the pages first asked for, and GitHub answered every one of them 304, with no body and
// no Link, so the reading reached each page past the first by what the client kept.
func linkReplayed(t *testing.T, first, second []linkRequest) {
	t.Helper()
	pages := func(requests []linkRequest) []string {
		var pages []string
		for _, request := range requests {
			pages = append(pages, request.page)
		}
		slices.Sort(pages)
		return pages
	}
	if got, want := pages(second), pages(first); !slices.Equal(got, want) {
		t.Errorf("the second reading asked for %q, want the pages the first asked for, %q", got, want)
	}
	for _, again := range second {
		if again.status != http.StatusNotModified {
			t.Errorf("GitHub answered the second reading's request for %s %d to If-None-Match %q, want 304 to the ETag of the first reading's answer", again.page, again.status, again.ifNoneMatch)
		}
	}
}

// linkGitHub is a GitHub that mints a token for any installation, finds acme/widgets in
// installation 1, and pages six lists, each page of per_page items (30 where a request names none,
// as GitHub's default): the comments and the events of acme/widgets#7, the commits and the files
// of pull request 7 and the pull requests of mainCommit by page number, oldest first, and the
// App's webhook deliveries by cursor, newest first. It answers each page under an ETag of the
// page's body alone, as GitHub's ETag covers it, with a Link naming the pages around it that
// GitHub's would name; a repository's pages are linked in the /repositories/{id} form GitHub links
// them in, which names the same pages as the /repos/{owner}/{repo} form the readers start from.
// It answers 304, with no body and no Link, to an If-None-Match naming the ETag it would answer
// the page under.
type linkGitHub struct {
	mu sync.Mutex
	// comments, commits, files, pulls and deliveries are how many of each the stand-in holds, the
	// nth with ID n.
	comments, commits, files, pulls, deliveries int
	// events is the issue's timeline, oldest first.
	events []linkEvent
	// seen is every page the stand-in answered since the last take, in order.
	seen []linkRequest
}

// linkEvent is one event of the issue's timeline: its kind and its actor's login and type.
type linkEvent struct{ kind, login, actorType string }

// linkRequest is one page linkGitHub answered: the page (its list and its number, or its cursor),
// the If-None-Match the request carried, the ETag of the page's body and the status answered.
type linkRequest struct {
	page, ifNoneMatch, etag string
	status                  int
}

// newLinkGitHub is the stand-in and an App client pointed at it.
func newLinkGitHub(t *testing.T) (*Client, *linkGitHub) {
	t.Helper()
	f := &linkGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_link_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/acme/widgets/installation", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":1,"app_slug":"dispatch-test","permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
	})
	for _, repository := range []string{"/repos/acme/widgets", "/repositories/42"} {
		for _, list := range []string{"issues/7/comments", "issues/7/events", "pulls/7/commits", "pulls/7/files", "commits/" + mainCommit + "/pulls"} {
			mux.HandleFunc("GET "+repository+"/"+list, func(w http.ResponseWriter, r *http.Request) {
				f.numbered(w, r, list)
			})
		}
	}
	mux.HandleFunc("GET /app/hook/deliveries", f.cursored)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		githubtest.Unexpected(t, w, r)
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client, f
}

// addComments adds count comments to the issue.
func (f *linkGitHub) addComments(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments += count
}

// addCommits adds count commits to the pull request.
func (f *linkGitHub) addCommits(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits += count
}

// addFiles adds count files to the pull request.
func (f *linkGitHub) addFiles(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files += count
}

// addPulls adds count pull requests to those of mainCommit.
func (f *linkGitHub) addPulls(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pulls += count
}

// addEvents adds count events to the issue's timeline. The nth event of the timeline is a close
// by linkCloser where closes names n, else a close by someone else where n is a multiple of ten,
// which the close event reader's match turns down, and else a label.
func (f *linkGitHub) addEvents(count int, closes ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for range count {
		n := len(f.events) + 1
		switch {
		case slices.Contains(closes, n):
			f.events = append(f.events, linkEvent{kind: "closed", login: linkCloser, actorType: "Bot"})
		case n%10 == 0:
			f.events = append(f.events, linkEvent{kind: "closed", login: "someone", actorType: "User"})
		default:
			f.events = append(f.events, linkEvent{kind: "labeled", login: "someone", actorType: "User"})
		}
	}
}

// addDeliveries adds count attempts to the webhook's log, each newer than the last.
func (f *linkGitHub) addDeliveries(count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deliveries += count
}

// numbered answers the page of list, the issue's comments or its events, the pull request's
// commits or its files, or mainCommit's pull requests, that r names by number (1 where it names
// none), with GitHub's Link: the previous and the first page past the first, and the next and the
// last page before the last.
func (f *linkGitHub) numbered(w http.ResponseWriter, r *http.Request, list string) {
	query := r.URL.Query()
	page, pageErr := strconv.Atoi(cmp.Or(query.Get("page"), "1"))
	perPage, perPageErr := strconv.Atoi(cmp.Or(query.Get("per_page"), "30"))
	if pageErr != nil || perPageErr != nil || page < 1 || perPage < 1 || perPage > 100 {
		http.Error(w, `{"message":"bad page"}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	count := f.comments
	item := func(n int) string {
		return fmt.Sprintf(`{"id":%d,"body":"comment %d","created_at":%q}`, n, n, linkMoment(n))
	}
	switch list {
	case "issues/7/events":
		count = len(f.events)
		item = func(n int) string {
			event := f.events[n-1]
			return fmt.Sprintf(`{"event":%q,"actor":{"login":%q,"type":%q},"created_at":%q}`, event.kind, event.login, event.actorType, linkMoment(n))
		}
	case "pulls/7/commits":
		count = f.commits
		item = func(n int) string {
			return fmt.Sprintf(`{"sha":"%040d","commit":{"message":"commit %d"}}`, n, n)
		}
	case "pulls/7/files":
		count = f.files
		item = func(n int) string {
			return fmt.Sprintf(`{"filename":"file %d"}`, n)
		}
	case "commits/" + mainCommit + "/pulls":
		count = f.pulls
		item = func(n int) string {
			return fmt.Sprintf(`{"number":%d}`, n)
		}
	}
	var items []string
	for n := (page-1)*perPage + 1; n <= min(count, page*perPage); n++ {
		items = append(items, item(n))
	}
	last := max(1, (count+perPage-1)/perPage)
	var links []string
	link := func(to int, relation string) {
		query.Set("page", strconv.Itoa(to))
		links = append(links, fmt.Sprintf(`<http://%s/repositories/42/%s?%s>; rel=%q`, r.Host, list, query.Encode(), relation))
	}
	if page > 1 {
		link(page-1, "prev")
		link(1, "first")
	}
	if page < last {
		link(page+1, "next")
		link(last, "last")
	}
	f.answer(w, r, path.Base(list)+" page "+strconv.Itoa(page), "["+strings.Join(items, ",")+"]", strings.Join(links, ", "))
}

// cursored answers the page of the webhook's deliveries that r names, newest first: from the
// attempt its cursor names (v1_ and the attempt's ID, as GitHub's cursor reads), or from the
// newest where it names none, with a Link naming the next page by its first attempt where an
// older attempt follows.
func (f *linkGitHub) cursored(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	perPage, err := strconv.Atoi(cmp.Or(query.Get("per_page"), "30"))
	if err != nil || perPage < 1 || perPage > 100 {
		http.Error(w, `{"message":"bad page"}`, http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	from, page := f.deliveries, "deliveries newest"
	if cursor := query.Get("cursor"); cursor != "" {
		id, err := strconv.Atoi(strings.TrimPrefix(cursor, "v1_"))
		if err != nil || !strings.HasPrefix(cursor, "v1_") || id < 1 {
			http.Error(w, `{"message":"bad cursor"}`, http.StatusBadRequest)
			return
		}
		from, page = min(id, f.deliveries), "deliveries cursor "+cursor
	}
	var items []string
	for id := from; id >= 1 && len(items) < perPage; id-- {
		items = append(items, fmt.Sprintf(`{"id":%d,"guid":"guid-%d","delivered_at":%q,"redelivery":false,"status":"OK","status_code":200,"event":"issues","action":"opened","repository_id":42}`, id, id, linkMoment(id)))
	}
	link := ""
	if next := from - len(items); next >= 1 {
		query.Set("cursor", "v1_"+strconv.Itoa(next))
		link = fmt.Sprintf(`<http://%s/app/hook/deliveries?%s>; rel="next"`, r.Host, query.Encode())
	}
	f.answer(w, r, page, "["+strings.Join(items, ",")+"]", link)
}

// answer answers page, whose items are body, under an ETag of body alone, with link as its Link,
// or 304 with no body and no Link to an If-None-Match naming that ETag, and records it. f.mu is
// held.
func (f *linkGitHub) answer(w http.ResponseWriter, r *http.Request, page, body, link string) {
	digest := sha256.Sum256([]byte(body))
	request := linkRequest{page: page, ifNoneMatch: r.Header.Get("If-None-Match"), etag: `"` + hex.EncodeToString(digest[:8]) + `"`, status: http.StatusOK}
	if request.ifNoneMatch == request.etag {
		request.status = http.StatusNotModified
	}
	f.seen = append(f.seen, request)
	w.Header().Set("ETag", request.etag)
	if request.status == http.StatusNotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if link != "" {
		w.Header().Set("Link", link)
	}
	_, _ = fmt.Fprint(w, body)
}

// take is every page the stand-in answered since the last take, in order.
func (f *linkGitHub) take() []linkRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	taken := f.seen
	f.seen = nil
	return taken
}
