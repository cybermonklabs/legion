//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// postTargets is what a comment can be written to in one project, and the agent that works there.
type postTargets struct{ issue, document, comment, question, agent string }

// commentPosters is one copy of the same data, with the callers that write on it.
type commentPosters struct {
	rig             *testserver.PrivateProjectRig
	public, private postTargets
	callers         map[string]func(path string, body map[string]any) *httptest.ResponseRecorder
}

const noSignIn = "nobody"

func newCommentPosters(t *testing.T) commentPosters {
	t.Helper()
	const outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	targets := func(project, agent string) postTargets {
		made := postTargets{issue: rig.Issue(t, project, "Paint the quay", nil), agent: agent}
		at := "/api/v2/issues/" + made.issue
		made.comment = testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, at+"/comments", map[string]any{"body": "Which colour?"}))
		made.question = testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, at+"/asks", map[string]any{"question": "Green or blue?"}))
		made.document = testserver.CreateProjectDocument(t, rig.Handler, project, "quay.md", "# The quay\n\nIt is grey.\n").ID
		apitest.SeedExec(t, rig.Database, "place the agent in its project", `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, project)
		return made
	}
	f := commentPosters{rig: rig, public: targets(apitest.BrokerTestProject, "public-painter"), private: targets(apitest.PrivateTestProject, "private-painter")}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	person := func(login string) func(string, map[string]any) *httptest.ResponseRecorder {
		return func(path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, body, login)
		}
	}
	session := func(token string) func(string, map[string]any) *httptest.ResponseRecorder {
		return func(path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodPost, path, body)
		}
	}
	f.callers = map[string]func(string, map[string]any) *httptest.ResponseRecorder{
		"a person of both projects":                       person(apitest.BrokerTestPerson),
		"a full member who is not in the private project": person(outsider),
		"a limited member of the private project":         person(listed),
		"a limited member of the public project":          person(unlisted),
		"an agent of the public project":                  session(apitest.ScopedToken),
		"an agent of the private project":                 session(apitest.NamingToken),
		noSignIn: func(path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, http.MethodPost, path, body, "", ""))
		},
	}
	return f
}

func (f commentPosters) comments(t *testing.T) (count int) {
	t.Helper()
	if err := f.rig.Database.Pool.QueryRow(context.Background(), `select count(*) from comments`).Scan(&count); err != nil {
		t.Fatalf("count the comments: %v", err)
	}
	return count
}

// olderPost is the post of text at the address that the target had before it had this one.
func olderPost(targets postTargets, target string, text string) (path string, body map[string]any) {
	body = map[string]any{"body": text}
	switch target {
	case "artifact":
		return "/api/v2/artifacts/" + targets.document + "/comments", body
	case "agent":
		return "/api/v2/agents/" + targets.agent + "/comments", body
	case "reply_to":
		body["reply_to"] = targets.comment
	case "ask":
		body["ask_id"] = targets.question
	}
	return "/api/v2/issues/" + targets.issue + "/comments", body
}

// TestEachCallerPostsACommentAsAtTheOlderAddresses sends each kind of caller to each of the five targets in a public project, in a
// private one and where there is none. The older address and the new one each have a copy of the data of their own, and answer
// with the same status; a refusal of rights has the same code; and both write one comment or none.
func TestEachCallerPostsACommentAsAtTheOlderAddresses(t *testing.T) {
	t.Parallel()
	older, newer := newCommentPosters(t), newCommentPosters(t)
	absent := postTargets{
		issue: apitest.PrivateTestProject + "-9999", document: uuid.NewString(), comment: uuid.NewString(), question: uuid.NewString(), agent: "unheard-of-painter",
	}
	written, refused := 0, map[int]int{}
	for who := range newer.callers {
		for where, targets := range map[string][2]postTargets{
			"the public project": {older.public, newer.public}, "the private project": {older.private, newer.private}, "nowhere": {absent, absent},
		} {
			for _, target := range []string{"issue", "artifact", "agent", "reply_to", "ask"} {
				what := who + ", at " + target + " in " + where
				path, body := olderPost(targets[0], target, "Green.")
				if where == "nowhere" && (target == "reply_to" || target == "ask") {
					path, body = olderPost(postTargets{issue: absent.issue}, "issue", "Green.")
				}
				own := map[string]string{
					"issue": targets[1].issue, "artifact": targets[1].document, "agent": targets[1].agent, "reply_to": targets[1].comment, "ask": targets[1].question,
				}[target]
				olderBefore, newerBefore := older.comments(t), newer.comments(t)
				was := older.callers[who](path, body)
				is := newer.callers[who]("/api/v2/comments", map[string]any{target: own, "body": "Green."})
				if is.Code != was.Code {
					t.Errorf("%s: %d %s, want %d as at the older address: %s", what, is.Code, is.Body, was.Code, was.Body)
				}
				if is.Code == http.StatusForbidden && apitest.RefusalCode(is.Body.Bytes()) != apitest.RefusalCode(was.Body.Bytes()) {
					t.Errorf("%s: %s, want %s as at the older address", what, apitest.RefusalCode(is.Body.Bytes()), apitest.RefusalCode(was.Body.Bytes()))
				}
				olderMade, newerMade := older.comments(t)-olderBefore, newer.comments(t)-newerBefore
				if olderMade != newerMade || newerMade == 1 != (is.Code == http.StatusCreated) {
					t.Errorf("%s: %d comments written with %d, and %d at the older address", what, newerMade, is.Code, olderMade)
				}
				if newerMade == 1 {
					written++
					continue
				}
				refused[is.Code]++
			}
		}
	}
	if written < 30 || refused[http.StatusNotFound] < 15 || refused[http.StatusForbidden] < 10 || refused[http.StatusUnauthorized] != 15 {
		t.Errorf("the walk wrote %d comments and was refused %v, which is too few of a kind to hold the rights", written, refused)
	}
}

// TestAHiddenTargetAnswersAsAMissingOne compares the whole refusal: a caller who may not see a thing reads what they would read of one
// that does not exist.
func TestAHiddenTargetAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := newCommentPosters(t)
	for _, who := range []string{"a full member who is not in the private project", "a limited member of the public project", "an agent of the public project"} {
		for target, ids := range map[string][2]string{
			"issue": {f.private.issue, apitest.PrivateTestProject + "-9999"}, "artifact": {f.private.document, uuid.NewString()},
			"reply_to": {f.private.comment, uuid.NewString()}, "ask": {f.private.question, uuid.NewString()},
		} {
			hidden := f.callers[who]("/api/v2/comments", map[string]any{target: ids[0], "body": "Green."})
			missing := f.callers[who]("/api/v2/comments", map[string]any{target: ids[1], "body": "Green."})
			if want := strings.ReplaceAll(missing.Body.String(), ids[1], ids[0]); hidden.Code != missing.Code || hidden.Body.String() != want || hidden.Code < http.StatusBadRequest {
				t.Errorf("%s, at a hidden %s: %d %s, want %d %s", who, target, hidden.Code, hidden.Body, missing.Code, want)
			}
		}
	}
}

// TestARepeatIsRefusedOnceItsWriterLostThePlace repeats a post under its key after the project turned private: the writer reads what a
// new post to the same place reads, and no word of the comment.
func TestARepeatIsRefusedOnceItsWriterLostThePlace(t *testing.T) {
	t.Parallel()
	const writer = "erin@example.com"
	f := newCommentPosters(t)
	posts := map[string]map[string]any{}
	for target, id := range map[string]string{
		"issue": f.public.issue, "artifact": f.public.document, "reply_to": f.public.comment, "ask": f.public.question,
	} {
		posts[target] = map[string]any{target: id, "body": "Green."}
	}
	send := func(target, key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, f.rig.Handler, http.MethodPost, "/api/v2/comments", posts[target], writer, key)
	}
	keys := map[string]string{}
	for target := range posts {
		keys[target] = uuid.NewString()
		apitest.WantStatus(t, "the post to "+target, send(target, keys[target]), http.StatusCreated)
		apitest.WantStatus(t, "the repeat while its writer sees "+target, send(target, keys[target]), http.StatusCreated)
	}
	f.rig.MakeProjectPrivate(t, apitest.BrokerTestProject)
	before := f.comments(t)
	for target := range posts {
		repeat, fresh := send(target, keys[target]), send(target, uuid.NewString())
		if repeat.Code != http.StatusNotFound || repeat.Code != fresh.Code || repeat.Body.String() != fresh.Body.String() {
			t.Errorf("the repeat to %s: %d %s, want what a new post reads: %d %s", target, repeat.Code, repeat.Body, fresh.Code, fresh.Body)
		}
	}
	if after := f.comments(t); after != before {
		t.Errorf("the refused posts left %d comments, want %d", after, before)
	}
}
