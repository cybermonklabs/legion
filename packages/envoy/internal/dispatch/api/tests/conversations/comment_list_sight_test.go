//go:build testhooks

package conversations_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const hiddenWriterSession = "session-hidden-item-writer"

func namesHiddenWriter(body string) bool {
	return strings.Contains(body, hiddenWriterSession) || strings.Contains(body, `"`+apitest.PrivateTestProject+`"`)
}

func commentListKeyFor(t *testing.T, served *api.ServerForTest, issue, login string) core.CommentListKey {
	t.Helper()
	ctx := served.RequestContext(core.WithRequestViewer(t.Context(), model.BrowserActor(login)))
	if _, err := served.RequestViewer(ctx); err != nil {
		t.Fatalf("resolve the comment list reader %s: %v", login, err)
	}
	reader, err := core.ServerCommentListReaderForTest(served.Server, ctx)
	if err != nil {
		t.Fatalf("read whose comment list %s reads: %v", login, err)
	}
	basis, err := served.ReadCommentListBasis(ctx, core.IssueOwner(issue))
	if err != nil {
		t.Fatalf("read what the comment list of %s depends on: %v", issue, err)
	}
	return *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: issue, Trees: true, Sight: basis.Sight, Reader: reader})
}

// Two people who see everything share one kept list: the second one's read asks for no comment, and
// answers the very rows that the first one's read made.
func TestTwoPeopleWhoSeeEverythingShareOneKeptCommentList(t *testing.T) {
	t.Parallel()
	list := newLongCommentList(t, "TWOPL")
	list.grow(t, 60)
	key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: list.world.Issue, Trees: true})
	read := func(login string) (kept *core.CommentListForTest, wholeReads int) {
		t.Helper()
		what := fmt.Sprintf("%s's read of %s", login, list.target)
		list.served.ListAnswers = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
		list.recorder.Take()
		answer := testserver.CommentListBody(t, testserver.ListRead(t, list.handler, list.target, apitest.ListReadOptions{Login: login, Trees: true, Gzip: true, Counted: true}), what)
		for _, statement := range list.recorder.Take() {
			if strings.Contains(statement.Sql, `anchor->>'artifact_id' = $2`) && !strings.Contains(statement.Sql, `$3`) {
				wholeReads++
			}
		}
		if whole := wholeCommentList(t, list.served, apitest.PrivateNodeAuthor(), core.IssueOwner(list.world.Issue), "", true); !bytes.Equal(answer, whole) {
			t.Fatalf("%s answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s", what, abbreviate(answer), abbreviate(whole))
		}
		if kept = core.CommentListCacheGetForTest(list.served.CommentLists, key); kept == nil {
			t.Fatalf("%s kept no list that everybody shares", what)
		}
		return kept, wholeReads
	}
	first, wholeReads := read("alice")
	if wholeReads != 1 {
		t.Fatalf("the first read asked for every comment %d times, want once: the counts below would prove nothing", wholeReads)
	}
	for _, login := range []string{"bob", "alice"} {
		next, again := read(login)
		if again != 0 || !slices.Equal(core.CommentListRowsForTest(next), core.CommentListRowsForTest(first)) {
			t.Fatalf("%s's read after the other's asked for every comment %d times and answers the same rows: %t, want none and true",
				login, again, slices.Equal(core.CommentListRowsForTest(next), core.CommentListRowsForTest(first)))
		}
	}
}

// While a project is private, full members share a kept list with whoever sees the same projects, and a limited member
// shares none. Each answer is the one that the same reader gets where nothing is kept: on a first read, after more was
// written, and once a member has lost the project. A reader's entity tag gets 304 for that reader alone.
func TestACommentListIsSharedOnlyByReadersWhoSeeTheSameProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	issue := rig.Issue(t, apitest.BrokerTestProject, "A public issue", nil)
	rig.MakePrivate(t)
	const insider, member, outsider, neighbour, limited, limitedToo = apitest.BrokerTestPerson, "dora", "bob", "erin", "carol", "frank"
	testserver.SeedMember(t, rig.Database, rig.Deps, member, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, neighbour, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedToo, "restricted", apitest.BrokerTestProject)

	write := hiddenWriterWrites(t, rig)
	comments := "/api/v1/issues/" + issue + "/comments"
	write(http.MethodPost, comments, map[string]any{"body": "The hidden writer's words."}, http.StatusCreated)
	apitest.SeedExec(t, rig.Database, "a status comment that names the hidden issue",
		`insert into comments (issue_key, author, body) values ($1, jsonb_build_object('kind', 'system', 'id', $2::text), $3)`,
		issue, contracts.DispatchStatusCommentActor, "- "+hidden+" moved from `todo` to `done` (`include_children`)")
	testserver.AwaitBackgroundWrites(t, rig.Served)

	alone := func(login string) []byte {
		t.Helper()
		lists, answers := rig.Served.CommentLists, rig.Served.ListAnswers
		rig.Served.CommentLists, rig.Served.ListAnswers = api.NewCommentListCacheForTest(api.CommentListCacheBytesForTest), api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
		defer func() { rig.Served.CommentLists, rig.Served.ListAnswers = lists, answers }()
		return testserver.CommentListBody(t, testserver.ListRead(t, rig.Handler, comments, apitest.ListReadOptions{Login: login, Trees: true, Gzip: true}), login+"'s read with nothing kept")
	}
	etags := map[string]string{}
	read := func(login string, inside bool, when string) (before, after *core.CommentListForTest) {
		t.Helper()
		what := login + "'s read " + when
		key := commentListKeyFor(t, rig.Served, issue, login)
		before = core.CommentListCacheGetForTest(rig.Served.CommentLists, key)
		response := testserver.ListRead(t, rig.Handler, comments, apitest.ListReadOptions{Login: login, Trees: true, Gzip: true, Etag: etags[login]})
		answer := testserver.CommentListBody(t, response, what)
		if own := alone(login); !bytes.Equal(answer, own) {
			t.Fatalf("%s answers other bytes than a read with nothing kept:\n\tread:  %s\n\talone: %s", what, answer, own)
		}
		namesWriter, namesIssue := namesHiddenWriter(string(answer)), strings.Contains(string(answer), hidden)
		if namesWriter != inside || namesIssue != inside {
			t.Fatalf("%s names the hidden writer: %t, and the hidden issue: %t, want %t for both: %s", what, namesWriter, namesIssue, inside, answer)
		}
		etags[login] = response.Header().Get("ETag")
		return before, core.CommentListCacheGetForTest(rig.Served.CommentLists, key)
	}

	readers := []struct {
		login  string
		inside bool
		shares string
	}{
		{insider, true, ""}, {member, true, insider}, {outsider, false, ""}, {neighbour, false, outsider}, {limited, false, ""}, {limitedToo, false, ""},
	}
	for _, reader := range readers {
		before, after := read(reader.login, reader.inside, "first")
		switch {
		case reader.shares == "" && before != nil:
			t.Fatalf("%s's first read found a list that another reader's read kept", reader.login)
		case reader.shares != "" && (before == nil || !slices.Equal(core.CommentListRowsForTest(before), core.CommentListRowsForTest(after))):
			t.Fatalf("%s's first read did not answer the rows that %s's read kept", reader.login, reader.shares)
		}
	}
	write(http.MethodPost, comments, map[string]any{"body": "One more of the hidden writer's."}, http.StatusCreated)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	for _, reader := range readers {
		if before, after := read(reader.login, reader.inside, "after one more comment"); !sharesRows(before, after) {
			t.Fatalf("%s's read after one more comment was not built from the list the server kept", reader.login)
		}
	}
	for _, reader := range readers {
		for _, given := range readers {
			response := testserver.ListRead(t, rig.Handler, comments, apitest.ListReadOptions{Login: reader.login, Trees: true, Gzip: true, Etag: etags[given.login]})
			if (response.Code == http.StatusNotModified) != (reader.login == given.login) {
				t.Errorf("%s's read with %s's entity tag: status=%d", reader.login, given.login, response.Code)
			}
		}
	}

	apitest.SeedExec(t, rig.Database, "take the private project from the member", `delete from project_access where project_key = $1 and principal = $2`, apitest.PrivateTestProject, member)
	if before, after := read(member, false, "once they lost the private project"); before == nil || !slices.Equal(core.CommentListRowsForTest(before), core.CommentListRowsForTest(after)) {
		t.Fatal("the read of the member who lost the private project did not answer the rows that the outsiders share")
	}
	delete(etags, insider)
	read(insider, true, "once the member lost the private project")
}

func hiddenWriterWrites(t *testing.T, rig *testserver.PrivateProjectRig) func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	const token = "a-token-of-the-hidden-writer"
	credential := apitest.LiveNamedToken(rig.Caller.Jkt)
	credential.Session, credential.Projects = hiddenWriterSession, []string{apitest.PrivateTestProject}
	rig.Broker.Says(token, credential)
	return func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		body["actor"] = model.Actor{Kind: "session", ID: hiddenWriterSession}
		response := rig.Send(t, token, method, path, body)
		apitest.RequireTaken(t, method+" "+path+" as the hidden writer", response, status)
		return response
	}
}

// An update of a kept list reads the block that each reply quotes again, and the block says who
// deleted the quoted comment. So an outsider who reads the list a second time must still not learn
// which session of the private project that was.
func TestAnOutsidersSecondReadHidesWhichSessionDeletedAQuotedComment(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "A public issue", nil)
	rig.MakePrivate(t)
	const outsider = "bob"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	write := hiddenWriterWrites(t, rig)
	comments := "/api/v1/issues/" + issue + "/comments"
	quoted := testserver.CreatedID(t, write(http.MethodPost, comments, map[string]any{"body": "The first words.\n\nThe second words."}, http.StatusCreated))
	answered := rig.AsPerson(t, http.MethodPost, comments, map[string]any{"body": "On the second words.", "reply_to": quoted, "reply_to_block": "b2"})
	apitest.RequireTaken(t, "quote the hidden writer", answered, http.StatusCreated)
	reply := testserver.CreatedID(t, answered)
	write(http.MethodDelete, "/api/v1/comments/"+quoted, map[string]any{}, http.StatusOK)
	testserver.AwaitBackgroundWrites(t, rig.Served)

	for _, reader := range []struct {
		login string
		names bool
	}{{apitest.BrokerTestPerson, true}, {outsider, false}} {
		key := commentListKeyFor(t, rig.Served, issue, reader.login)
		var first *core.CommentListForTest
		for _, when := range []string{"first", "second"} {
			rig.Served.ListAnswers = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
			what := reader.login + "'s " + when + " read"
			answer := testserver.CommentListBody(t, testserver.ListRead(t, rig.Handler, comments, apitest.ListReadOptions{Login: reader.login, Trees: true, Gzip: true}), what)
			if names := namesHiddenWriter(string(answer)); names != reader.names {
				t.Fatalf("%s names the session that deleted the quoted comment: %t, want %t: %s", what, names, reader.names, answer)
			}
			kept := core.CommentListCacheGetForTest(rig.Served.CommentLists, key)
			if when == "first" {
				first = kept
			} else if first == nil || keptRowOf(first, reply) == nil || keptRowOf(kept, reply) != keptRowOf(first, reply) {
				t.Fatalf("%s was not built from the list that the first one kept", what)
			}
		}
	}
}
