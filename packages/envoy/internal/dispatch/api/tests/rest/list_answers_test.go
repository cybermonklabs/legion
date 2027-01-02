//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// An unchanged list answers a reader holding its own ETag a 304 with no body, and a reader holding
// a stale one the whole answer again, under the ETag it had all along. Both lists, both readings.
func TestAnUnchangedListAnswersNotModifiedToItsOwnETag(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	_, comments, feed := apitest.ListTargets(t, handler, "ETAG", 3)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		for _, read := range []struct {
			name  string
			trees bool
		}{
			{"with trees", true},
			{"without trees", false},
		} {
			t.Run(list.name+" "+read.name, func(t *testing.T) {
				what := "GET " + list.target + " " + read.name
				first := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: read.trees})
				etag := apitest.ListETagOf(t, first, what)

				again := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: read.trees, Etag: etag})
				apitest.RequireNotModified(t, again, etag, what+" holding its own ETag")

				stale := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: read.trees, Etag: `"a validator of another answer"`})
				if got := apitest.ListETagOf(t, stale, what+" holding a stale ETag"); got != etag {
					t.Errorf("%s holding a stale ETag answers %s, want the %s the list stands at", what, got, etag)
				}
				if !bytes.Equal(stale.Body.Bytes(), first.Body.Bytes()) {
					t.Errorf("%s holding a stale ETag answers %d bytes, want the %d the whole answer carries",
						what, stale.Body.Len(), first.Body.Len())
				}
			})
		}
	}
}

func TestTimedCommentListGetsAFreshIDWhenNotModified(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	_, comments, _ := apitest.ListTargets(t, handler, "TIMED", 1)
	before := len(apitest.AccessLines(t, logged))

	first := testserver.ListRead(t, handler, comments, apitest.ListReadOptions{Timed: true})
	etag := apitest.ListETagOf(t, first, comments)
	again := testserver.ListRead(t, handler, comments, apitest.ListReadOptions{Timed: true, Etag: etag})
	apitest.RequireNotModified(t, again, etag, comments)

	lines := apitest.AccessLines(t, logged)[before:]
	if len(lines) != 2 {
		t.Fatalf("two requests wrote %d access-log lines: %v", len(lines), lines)
	}
	ids := [2]string{}
	for i, response := range []*httptest.ResponseRecorder{first, again} {
		result := response.Result()
		values := result.Header.Values(contracts.DispatchTimingIDHeader)
		defer result.Body.Close()
		if len(values) != 1 {
			t.Fatalf("status %d timing headers = %q, want one", response.Code, values)
		}
		id, err := uuid.Parse(values[0])
		if err != nil || id.Version() != 4 || id.String() != values[0] {
			t.Fatalf("status %d timing ID %q is not a canonical v4 UUID", response.Code, values[0])
		}
		ids[i] = values[0]
		if accesslogtest.Field(lines[i], "status") != fmt.Sprint(response.Code) ||
			accesslogtest.Field(lines[i], "request_id") != ids[i] {
			t.Errorf("status %d timing ID %q does not match access-log line: %s", response.Code, ids[i], lines[i])
		}
	}
	if ids[0] == ids[1] {
		t.Errorf("304 reused the 200 timing ID %q", ids[0])
	}
}

// Both lists tell every cache between a browser and Dispatch that the trees header and the
// accepted encoding each choose their bytes, on the answer and on the 304 that revalidates it: a
// 304 that named neither would let a cache hand a caller the answer written for the other.
func TestBothListsVaryOnTheTreesHeaderAndTheAcceptedEncoding(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	_, comments, feed := apitest.ListTargets(t, handler, "VARY", 2)
	for _, target := range []string{comments, feed} {
		answered := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
		etag := apitest.ListETagOf(t, answered, "GET "+target)
		testserver.RequireListVary(t, answered, "the 200 of GET "+target)

		notModified := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: etag})
		apitest.RequireNotModified(t, notModified, etag, "GET "+target+" holding its own ETag")
		testserver.RequireListVary(t, notModified, "the 304 of GET "+target)
	}
}

// An edited comment moves the comment list's ETag and the answer carries the new wording: the
// negative control of a warm read that is served from what was kept.
func TestAnEditedCommentChangesTheCommentListsETag(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "EDITL", "An edited comment", "A spec")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "The **first** wording of this comment.")
	target := "/api/v1/issues/" + issue.Key + "/comments"

	first := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	etag := apitest.ListETagOf(t, first, "GET "+target)

	const edited = "The **second** wording, which the list has to answer."
	apitest.RequireEdit(t, "edit the comment", apitest.EditCommentAs(t, handler, comment.ID, edited, nil, nil))

	again := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: etag})
	what := "GET " + target + " after the edit, holding the ETag from before it"
	if got := apitest.ListETagOf(t, again, what); got == etag {
		t.Fatalf("%s answers the same ETag %s, so a reader of the edited comment would be told nothing changed", what, etag)
	}
	apitest.RequireAnsweredTree(t, again, "0.body_tree", edited)
}

// A delivery attempt opened on a mentioned comment moves the comment list's ETag although it
// appends no event and leaves the issue's last_seq where it was. This is the case the strong
// validator exists for: an ETag over that column would answer 304 to a reader whose list now
// shows an attempt it has never seen.
func TestANewDeliveryAttemptChangesTheCommentListsETagWithNoEventAppended(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DLVRL", "A delivery attempt", "A spec")
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A comment a session is to be told about.")
	target := "/api/v1/issues/" + issue.Key + "/comments"

	first := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	etag := apitest.ListETagOf(t, first, "GET "+target)
	before := apitest.IssueLastSeq(t, database, issue.Key)

	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
		values ($1, 'session:s1', 1, 'steer', 's1', 'pending', now())
	`, comment.ID); err != nil {
		t.Fatalf("open the delivery attempt: %v", err)
	}
	if after := apitest.IssueLastSeq(t, database, issue.Key); after != before {
		t.Fatalf("the issue's last_seq moved from %d to %d; this case needs a write that appends no event", before, after)
	}

	again := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true, Etag: etag})
	what := "GET " + target + " after the attempt was opened, holding the ETag from before it"
	if got := apitest.ListETagOf(t, again, what); got == etag {
		t.Fatalf("%s answers the same ETag %s though the list now carries a delivery attempt", what, etag)
	}
	if _, held := apitest.ValueAt(t, again, "0.deliveries.0"); !held {
		t.Errorf("the answer carries no delivery attempt:\n\t%s", again.Body.String())
	}
}

// The feed's validator covers the query that chooses its page: two pages of one issue never share
// an ETag, and a reader holding one page's validator is answered the whole of another.
func TestTheActivityFeedsETagChangesWithItsPagingQuery(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	_, _, feed := apitest.ListTargets(t, handler, "PAGEL", 3)
	etags := map[string]string{}
	for _, query := range []string{"", "?limit=1", "?limit=2", "?order=desc", "?after=1", "?ids=1"} {
		what := "GET " + feed + query
		etag := apitest.ListETagOf(t, testserver.ListRead(t, handler, feed+query, apitest.ListReadOptions{Trees: true}), what)
		for earlier, held := range etags {
			if held == etag {
				t.Errorf("%s answers the ETag of GET %s (%s): its paging query is not in the validator",
					what, feed+earlier, etag)
			}
		}
		etags[query] = etag
	}
	crossed := testserver.ListRead(t, handler, feed+"?limit=1", apitest.ListReadOptions{Trees: true, Etag: etags[""]})
	if crossed.Code != http.StatusOK {
		t.Errorf("GET %s?limit=1 holding the whole feed's ETag: status=%d, want 200", feed, crossed.Code)
	}
}

// A caller that asks for the display trees and one that sends no header never share a validator,
// for either list: the reading is hashed into the ETag, so neither can be answered 304 against the
// other's.
func TestATreesRequestAndOneWithoutNeverShareAListETag(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	_, comments, feed := apitest.ListTargets(t, handler, "TREEL", 2)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			with := apitest.ListETagOf(t, testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true}), "GET "+list.target+" with trees")
			without := apitest.ListETagOf(t, testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{}), "GET "+list.target+" without trees")
			if with == without {
				t.Fatalf("%s answers one ETag %s for both readings", list.name, with)
			}
			crossed := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Etag: with})
			if crossed.Code != http.StatusOK {
				t.Errorf("GET %s without trees, holding the trees reading's ETag: status=%d, want 200",
					list.target, crossed.Code)
			}
		})
	}
}

// An issue with no comments answers the same bytes to both readings, and still answers an ETag of
// its own to each: this is the list a validator over the bytes alone would hand to the wrong
// caller, which is why the reading is hashed in beside them.
func TestAnEmptyCommentListAnswersOneETagPerReading(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "EMPTYL", "No comments at all", "A spec")
	target := "/api/v1/issues/" + issue.Key + "/comments"

	with := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: true})
	without := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
	withETag := apitest.ListETagOf(t, with, "GET "+target+" with trees")
	withoutETag := apitest.ListETagOf(t, without, "GET "+target+" without trees")
	if !bytes.Equal(with.Body.Bytes(), without.Body.Bytes()) {
		t.Fatalf("an empty comment list answers %q with trees and %q without; this case needs the one answer",
			with.Body.String(), without.Body.String())
	}
	if withETag == withoutETag {
		t.Errorf("both readings of the empty comment list answer the ETag %s", withETag)
	}
}

// A second read of an unchanged list is written from what the first read kept. Each is answered
// before its rows are read at all - the feed from the issue's event sequence, the comment list
// from its watermark (answerCommentList) - so no statement of either touches the table its answer
// is built from, and both are written without encoding or compressing anything again. The sight
// gate's resolve of what the caller sees, which every request of the route sends before its
// handler, is left out of the count (withoutViewerResolve).
// If this test fails because it is brittle, delete it.
func TestASecondReadOfEachListIsAnsweredFromTheKeptBytes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &testserver.RoundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    traced,
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	})
	key, comments, feed := apitest.ListTargets(t, handler, "WARML", 5)
	for _, list := range []struct {
		name, target string
		basis        func(ctx context.Context) error
	}{
		{"the comment list", comments, func(ctx context.Context) error {
			_, err := api.ServerReadCommentListBasisForTest(served, ctx, core.IssueOwnerForTest(key))
			return err
		}},
		{"the activity feed", feed, func(ctx context.Context) error {
			options, err := core.ParseEventListOptionsForTest(httptest.NewRequest(http.MethodGet, feed, nil))
			if err != nil {
				return err
			}
			page, arguments, err := core.EventPageForTest(ctx, core.IssueOwnerForTest(key), options)
			if err != nil {
				return err
			}
			_, err = api.ServerIssueEventBasisForTest(served, ctx, page, arguments)
			return err
		}},
	} {
		for _, trees := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s with trees=%t", list.name, trees), func(t *testing.T) {
				first := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: trees})
				etag := apitest.ListETagOf(t, first, "the first read of "+list.target)

				counter.Take()
				if err := list.basis(context.WithValue(context.Background(), apitest.CountedRead{}, true)); err != nil {
					t.Fatalf("read the basis of %s: %v", list.target, err)
				}
				basis := counter.Take()
				if len(basis) != 1 {
					t.Fatalf("the basis of %s ran %d statements, want one:\n%s", list.target, len(basis), strings.Join(apitest.RoundTripLines(basis), "\n"))
				}

				answered := core.ListAnswerCacheAnsweredForTest((*api.ServerListAnswersForTest(served)))
				second := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: trees, Counted: true})
				counted := apitest.WithoutViewerResolve(t, counter.Take())

				if got := apitest.ListETagOf(t, second, "the second read of "+list.target); got != etag {
					t.Fatalf("the second read of %s answers %s, want the %s the first gave", list.target, got, etag)
				}
				if !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
					t.Errorf("the second read of %s answers %d bytes, want the %d the first answered",
						list.target, second.Body.Len(), first.Body.Len())
				}
				if written := core.ListAnswerCacheAnsweredForTest((*api.ServerListAnswersForTest(served))) - answered; written != 1 {
					t.Errorf("the cache wrote %d answers over the second read of %s, want the one it kept:\n%s",
						written, list.target, strings.Join(apitest.RoundTripLines(counted), "\n"))
				}
				if len(counted) != 1 || counted[0] != basis[0] {
					t.Errorf("the second read of %s ran %d statements besides the sight gate's resolve, want the one statement of its basis alone:\n%s\nits basis:\n%s",
						list.target, len(counted), strings.Join(apitest.RoundTripLines(counted), "\n"), strings.Join(apitest.RoundTripLines(basis), "\n"))
				}
			})
		}
	}
}

// GET /api/v2/events keeps the page of an issue as the lists above keep theirs: a reader without the
// page's tag gets the same bytes, and the server reads only what the tag is made of.
func TestASecondReadOfTheEventsOfAnIssueReadsNoEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &testserver.RoundTrips{}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)},
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	})
	key, _, _ := apitest.ListTargets(t, handler, "WARMEV", 5)
	for _, query := range []string{"", "&limit=2", "&sort=-id", "&after_seq=1"} {
		for _, trees := range []bool{true, false} {
			target := "/api/v2/events?issue=" + key + query
			read := func() (answer *httptest.ResponseRecorder, ofEvents []string) {
				counter.Take()
				answer = testserver.ListRead(t, handler, target, apitest.ListReadOptions{Trees: trees, Counted: true})
				ofEvents = slices.DeleteFunc(counter.Take(), func(statement string) bool {
					return !strings.Contains(statement, "from events") || strings.HasPrefix(statement, "select i.last_seq, i.created_at")
				})
				return answer, ofEvents
			}
			first, readFirst := read()
			if etag := apitest.ListETagOf(t, first, "the first read of "+target); len(readFirst) == 0 {
				t.Fatalf("the first read of %s (%s) read no event: this case can find nothing", target, etag)
			}
			second, readAgain := read()
			if len(readAgain) != 0 {
				t.Errorf("the second read of %s with trees=%t read the events again:\n%s", target, trees, strings.Join(apitest.RoundTripLines(readAgain), "\n"))
			}
			if second.Code != http.StatusOK || !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) || second.Header().Get("ETag") != first.Header().Get("ETag") {
				t.Errorf("the second read of %s with trees=%t answers %d, tag %s, %d bytes; want the first's tag %s and %d bytes",
					target, trees, second.Code, second.Header().Get("ETag"), second.Body.Len(), first.Header().Get("ETag"), first.Body.Len())
			}
		}
	}
}

// A warm read that takes gzip is written the kept compressed bytes: one gzip stream, not two, and
// what it decodes to is the JSON the same read is answered without the header. Serving the
// compressed form is why these answers set their own Content-Encoding, which is what keeps the
// compression layer from compressing them a second time (list_answers.go).
func TestAWarmGzipReadOfAListIsCompressedOnce(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	_, comments, feed := apitest.ListTargets(t, handler, "GZWARM", 6)
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			plain := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true})
			apitest.ListETagOf(t, plain, "GET "+list.target+" taking no encoding")
			if plain.Body.Len() <= core.CompressibleMinimumForTest {
				t.Fatalf("%s answers %d bytes, which is under the %d this case has to be above",
					list.name, plain.Body.Len(), core.CompressibleMinimumForTest)
			}

			first := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true})
			etag := apitest.ListETagOf(t, first, "GET "+list.target+" taking gzip")
			if got := first.Header().Get("Content-Encoding"); got != core.CompressedEncodingForTest {
				t.Fatalf("GET %s taking gzip: Content-Encoding = %q, want %q", list.target, got, core.CompressedEncodingForTest)
			}

			second := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: `"a validator of another answer"`})
			if got := apitest.ListETagOf(t, second, "the second gzip read of "+list.target); got != etag {
				t.Fatalf("the second gzip read of %s answers %s, want the %s the first gave", list.target, got, etag)
			}
			if got := second.Header().Get("Content-Encoding"); got != core.CompressedEncodingForTest {
				t.Errorf("the second gzip read of %s: Content-Encoding = %q, want %q", list.target, got, core.CompressedEncodingForTest)
			}
			if !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("the second gzip read of %s answers %d bytes, want the %d the first answered",
					list.target, second.Body.Len(), first.Body.Len())
			}
			if decoded := apitest.Gunzip(t, second.Body.Bytes()); !bytes.Equal(decoded, plain.Body.Bytes()) {
				t.Errorf("the kept gzip answer of %s decodes to %d bytes, want the %d the same read answers without the header",
					list.target, len(decoded), plain.Body.Len())
			}
		})
	}
}

func emptyIssuesAsAScenarioResetDoes(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`truncate table issues cascade`,
		`update projects set next_number = 1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("empty the issues (%s): %v", statement, err)
		}
	}
}

// A key a new issue takes from an old one is never answered either of the old issue's lists.
// Both validators stand on counters a new issue of the key can reach again: the feed's on
// issues.last_seq, a counter of the issue row that starts again with it, and the comment list's
// on that and on the list's watermark, which a new issue with no comment keeps at the old count
// and a database restored under a running server starts again. So two issues of one key, each
// with one comment over a watermark that started again, stand at one sequence and one count and
// would otherwise be given one ETag: the second issue's reader would be answered 304, or
// written the bytes this server kept for the first. The issue's created_at is hashed in beside
// the counters so neither can happen, which is what the browser harness needs of it - it empties
// `issues` and restarts each project's numbering between scenarios, under a server process that
// keeps running - and what a database restored under a running server needs of it. The /api/v2
// lists that answer for the two are held to the same, so a client that moves off /api/v1 keeps it.
func TestANewIssueUnderARecycledKeyIsNeverAnsweredTheOldIssuesLists(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	first := apitest.CreateInteractionIssue(t, handler, "RECYCL", "The first issue of this key", "")
	apitest.CreateReferenceAPIComment(t, handler, first.Key, "A comment on the first issue")
	lists := []struct{ name, target, was, is string }{
		{"comment list", apitest.CommentListOf(first.Key), "A comment on the first issue", "A comment on the second issue"},
		{"activity feed", "/api/v1/issues/" + first.Key + "/events", "The first issue of this key", "The second issue of this key"},
		{"/api/v2 comment list", "/api/v2/issues/" + first.Key + "/comments", "A comment on the first issue", "A comment on the second issue"},
		{"/api/v2 activity feed", "/api/v2/issues/" + first.Key + "/events", "The first issue of this key", "The second issue of this key"},
		{"list of events", "/api/v2/events?issue=" + first.Key, "The first issue of this key", "The second issue of this key"},
	}
	beforeETags := make([]string, len(lists))
	for i, list := range lists {
		before := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true})
		beforeETags[i] = apitest.ListETagOf(t, before, "the first issue's "+list.name)
		if !strings.Contains(before.Body.String(), list.was) {
			t.Fatalf("the first issue's %s answers %s, want %q in it", list.name, before.Body.String(), list.was)
		}
	}
	beforeSeq := apitest.IssueLastSeq(t, database, first.Key)
	beforeCount := apitest.CommentWatermark(t, database, first.Key)

	emptyIssuesAsAScenarioResetDoes(t, database)
	if _, err := database.Pool.Exec(context.Background(), `truncate table comment_watermarks, comment_list_marks`); err != nil {
		t.Fatalf("empty the comment lists' counters and marks: %v", err)
	}

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "RECYCL", "title": "The second issue of this key", "spec": "",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the second issue: status=%d body=%s", created.Code, created.Body.String())
	}
	second := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created)
	if second.Key != first.Key {
		t.Fatalf("the second issue is %s, want the %s the first had: this case needs the key back", second.Key, first.Key)
	}
	apitest.CreateReferenceAPIComment(t, handler, second.Key, "A comment on the second issue")
	if seq := apitest.IssueLastSeq(t, database, second.Key); seq != beforeSeq {
		t.Fatalf("the two issues of %s stand at sequences %d and %d: this case needs the one sequence",
			first.Key, beforeSeq, seq)
	}
	if count := apitest.CommentWatermark(t, database, second.Key); count != beforeCount {
		t.Fatalf("the two comment lists of %s stand at counts %d and %d: this case needs the one count",
			first.Key, beforeCount, count)
	}

	for i, list := range lists {
		t.Run(list.name, func(t *testing.T) {
			after := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true})
			afterETag := apitest.ListETagOf(t, after, "the second issue's "+list.name)
			if afterETag == beforeETags[i] {
				t.Errorf("both issues of %s answer the %s ETag %s", first.Key, list.name, afterETag)
			}
			if body := after.Body.String(); !strings.Contains(body, list.is) || strings.Contains(body, list.was) {
				t.Errorf("the %s of %s answers %s, want the one of the issue that holds the key now: %q in it and %q not",
					list.name, first.Key, body, list.is, list.was)
			}

			holding := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true, Etag: beforeETags[i]})
			if got := apitest.ListETagOf(t, holding, "the "+list.name+" read holding the first issue's ETag"); got != afterETag {
				t.Fatalf("a reader holding the first issue's validator is answered %s, want the %s the %s stands at",
					got, afterETag, list.name)
			}
			if !bytes.Equal(holding.Body.Bytes(), after.Body.Bytes()) {
				t.Errorf("a reader holding the first issue's validator is answered %d bytes, want the %d the %s carries",
					holding.Body.Len(), after.Body.Len(), list.name)
			}
		})
	}
}

// Two builds never share a list validator, however alike the data under them. A deploy can
// change what these lists carry without moving the display parser version - a new field, a
// shaper that fills one it filled wrongly - and the browser revalidates with the body it holds,
// so an ETag that named only the data would answer every open tab 304 against the build before
// this one, and the two builds of a rolling deploy would give one validator for two answers.
//
// The two builds are two servers, each handed the commit it was built from (Deps.BuildCommit),
// on the one database: the rows they answer are the same rows, so the only thing that can part
// their validators is the build.
func TestTwoBuildsNeverShareAListValidator(t *testing.T) {
	t.Parallel()
	before, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{BuildCommit: strings.Repeat("a", 40)})
	_, comments, feed := apitest.ListTargets(t, before, "BUILDL", 2)
	after, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, BuildCommit: strings.Repeat("b", 40)})
	for _, list := range []struct{ name, target string }{
		{"the comment list", comments},
		{"the activity feed", feed},
	} {
		t.Run(list.name, func(t *testing.T) {
			first := testserver.ListRead(t, before, list.target, apitest.ListReadOptions{Trees: true})
			given := apitest.ListETagOf(t, first, "GET "+list.target)

			answered := testserver.ListRead(t, after, list.target, apitest.ListReadOptions{Trees: true, Etag: given})
			what := "GET " + list.target + " from the build after it"
			if got := apitest.ListETagOf(t, answered, what); got == given {
				t.Errorf("%s answers the ETag %s the build before it gave", what, given)
			}
			if !bytes.Equal(answered.Body.Bytes(), first.Body.Bytes()) {
				t.Errorf("%s answers %d bytes, want the %d of the same data the build before it answered",
					what, answered.Body.Len(), first.Body.Len())
			}
		})
	}
}

// A kept answer is charged what the entry really holds: the whole buffer handed over, the bytes
// of the key's own strings and a fixed cost for the entry. The owner in that key is the path the
// caller spelled, which it chooses and can make as long as it likes, so an answer of a few bytes
// under a key of a megabyte costs the megabyte and a bounded number of them evicts. Charged the
// answer's length alone, 64 MiB of bound would hold 22 million such entries and the keys alone
// would fill the pod.
func TestAKeptListAnswerIsChargedTheKeyAndTheBufferItHolds(t *testing.T) {
	t.Parallel()
	cache := requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest)
	const ownerBytes = 1 << 20
	body := make(core.ListAnswerBytesForTest, 3, 4096)
	key := *core.NewListAnswerKeyForTest(core.ListAnswerKeyFieldsForTest{Route: issues.EventFeedRouteForTest, Owner: strings.Repeat("k", ownerBytes), Etag: `"a validator"`})

	core.ListAnswerCacheKeepForTest(cache, key, body)
	want := int64(cap(body)+ownerBytes+len(core.ListAnswerKeyRouteForTest(&key))+len(core.ListAnswerKeyEtagForTest(&key))) + core.ListAnswerEntryBytesForTest
	if held := cache.Held(); held != want {
		t.Fatalf("a %d-byte answer under a %d-byte key is charged %d bytes, want the %d the entry holds",
			len(body), ownerBytes, held, want)
	}

	for i := range int(requestkit.ListAnswerCacheBytesForTest/want) + 1 {
		next := key
		(*core.ListAnswerKeyOwnerForTest(&next)) = fmt.Sprintf("%s-%d", (*core.ListAnswerKeyOwnerForTest(&key)), i)
		core.ListAnswerCacheKeepForTest(cache, next, body)
		if held := cache.Held(); held > requestkit.ListAnswerCacheBytesForTest {
			t.Fatalf("after %d answers under keys of %d bytes the cache is charged %d, over its %d bound",
				i+2, ownerBytes, held, int64(requestkit.ListAnswerCacheBytesForTest))
		}
	}
	if _, held := cache.Get(key); held {
		t.Error("the first answer was kept though the keys that followed it passed the cache's whole bound")
	}
}

// A list of an owner no row holds is answered the empty list, as both routes have always
// answered one, and nothing of it is kept. The key would be the owner exactly as the request
// spelled it, so a signed-in caller asking for one made-up key after another - each as long as a
// URL may be - would otherwise fill this cache with empty lists under keys of its own choosing.
func TestAListOfAnOwnerNoRowHoldsKeepsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	missing := "NOSUCH-" + strings.Repeat("k", 4096)
	for _, list := range []struct{ name, target string }{
		{"the comment list", "/api/v1/issues/" + missing + "/comments"},
		{"the activity feed", "/api/v1/issues/" + missing + "/events"},
	} {
		t.Run(list.name, func(t *testing.T) {
			before := (*api.ServerListAnswersForTest(served)).Held()
			answered := testserver.ListRead(t, handler, list.target, apitest.ListReadOptions{Trees: true})
			apitest.ListETagOf(t, answered, "GET "+list.target)
			if body := strings.TrimSpace(answered.Body.String()); body != "[]" {
				t.Fatalf("GET %s answers %q, want the empty list this case is about", list.target, body)
			}
			if held := (*api.ServerListAnswersForTest(served)).Held(); held != before {
				t.Errorf("GET %s left the cache charged %d bytes, want the %d it held before: nothing of an owner with no row is kept",
					list.target, held, before)
			}
		})
	}
}
