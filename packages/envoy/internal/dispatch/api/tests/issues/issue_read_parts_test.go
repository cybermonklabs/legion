//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const everyIssuePart = "verification,coverage,collaborators,pull_requests,close"

type jsonObject = map[string]any

type issueReader func(path string) *httptest.ResponseRecorder

func issuePartsPath(issue, include string) string {
	return "/api/v2/issues/" + issue + "?exclude=artifacts&include=" + include
}

func partChecks(served string) string {
	return apitest.CheckServing("k1", "dispatch://"+served+"/spec#b-r1") + "\n" + apitest.CheckServing("k2", "dispatch://"+served+"/spec#b-r2")
}

func seedIssueParts(t *testing.T, rig *testserver.PrivateProjectRig, project, parent string) string {
	t.Helper()
	fields := jsonObject{"spec": apitest.TwoRequirements, "assignee": apitest.BrokerTestPerson}
	if parent != "" {
		fields["parent"] = parent
	}
	issue := rig.Issue(t, project, "List each open ask of "+project, fields)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", partChecks(cmp.Or(parent, issue)))
	recordPartResult(t, rig, issue, "dispatch://"+issue+"/artifact/verification-md#b-k1", "pass")
	return issue
}

func recordPartResult(t *testing.T, rig *testserver.PrivateProjectRig, issue, check, verdict string) string {
	t.Helper()
	fields := jsonObject{"surface": "cli", "run": "go test ./...", "run_branch": "main", "observed": "What " + check + " showed."}
	if verdict == "fail" {
		fields["failed"] = 1
	}
	return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody(check, verdict, apitest.HeadCommit, fields)).ID
}

func commentAsAgent(t *testing.T, rig *testserver.PrivateProjectRig, token, issue, body string) {
	t.Helper()
	apitest.RequireTaken(t, "comment as an agent",
		rig.Send(t, token, http.MethodPost, "/api/v2/issues/"+issue+"/comments", jsonObject{"body": body}), http.StatusCreated)
}

func decodePart(t *testing.T, response *httptest.ResponseRecorder) jsonObject {
	t.Helper()
	return apitest.DecodeBody[jsonObject](t, response)
}

func withoutMembers(value any, names ...string) any {
	switch value := value.(type) {
	case []any:
		for index := range value {
			value[index] = withoutMembers(value[index], names...)
		}
	case jsonObject:
		for _, name := range names {
			delete(value, name)
		}
		for name := range value {
			value[name] = withoutMembers(value[name], names...)
		}
	}
	return value
}

const learnedThroughAFork = "upstream/widgets"

type widgetsCIStamps map[string]error

func (failures widgetsCIStamps) Stamp(_ context.Context, owner, repo, number, _ string) (core.CIStamp, bool, error) {
	if owner+"/"+repo != "acme/widgets" {
		return core.CIStamp{}, false, fmt.Errorf("the CI record of %s/%s#%s was asked for, want acme/widgets alone", owner, repo, number)
	}
	if err := failures[number]; err != nil {
		return core.CIStamp{}, false, err
	}
	return core.CIStamp{VerifiedRev: 7, VerifiedStream: 11}, true, nil
}

type replacedRead struct {
	include, member string
	read            func(t *testing.T, get issueReader, issue string) (int, any)
}

func replacedReads(fullMember issueReader) []replacedRead {
	member := func(path, member string) func(*testing.T, issueReader, string) (int, any) {
		return func(t *testing.T, get issueReader, issue string) (int, any) {
			t.Helper()
			response := get(strings.ReplaceAll(path, "$issue", issue))
			if response.Code != http.StatusOK {
				return response.Code, nil
			}
			body := decodePart(t, response)
			if member == "" {
				return response.Code, body
			}
			if total, paged := body["total"].(float64); paged && int(total) != len(body[member].([]any)) {
				t.Fatalf("GET %s gives %d of %v rows, and the comparison needs each of them", path, len(body[member].([]any)), total)
			}
			return response.Code, body[member]
		}
	}
	listed := member("/api/v2/issues/$issue/pull-requests?limit=200", "items")
	pulls := func(t *testing.T, get issueReader, issue string) (int, any) {
		t.Helper()
		status, rows := listed(t, get, issue)
		if status == http.StatusForbidden {
			return get(issueRowReadPath(issue)).Code, nil
		}
		return status, rows
	}
	return []replacedRead{
		{"coverage", "coverage", member("/api/v2/issues/$issue/coverage", "")},
		{"close", "close", member("/api/v2/issues/$issue/close", "")},
		{"close&close_verification=all", "close", member("/api/v2/issues/$issue/close?verification=all", "")},
		{"pull_requests", "pull_requests", pulls},
		{"collaborators", "collaborators", func(t *testing.T, get issueReader, issue string) (int, any) {
			t.Helper()
			status, body := member("/api/v2/issues/$issue/collaborators?limit=200", "")(t, get, issue)
			if status != http.StatusOK {
				return status, nil
			}
			listed := body.(jsonObject)
			rows := listed["items"].([]any)
			if total := listed["total"].(float64); int(total) != len(rows) {
				t.Fatalf("the list of collaborators gives %d of %v rows, and the comparison needs each of them", len(rows), total)
			}
			people, agents := []any{}, []any{}
			for _, row := range rows {
				row := row.(jsonObject)
				same := jsonObject{"kind": row["kind"], "reasons": row["reasons"], "last_at": row["last_at"]}
				if row["kind"] == "user" {
					same["login"] = row["login"]
					people = append(people, same)
					continue
				}
				same["session_id"], same["title"], same["legion"] = row["session_id"], row["title"], row["legion"]
				agents = append(agents, same)
			}
			return status, jsonObject{"people": people, "agents": agents, "legion_registry": listed["legion_registry"]}
		}},
		{"verification", "verification", func(t *testing.T, get issueReader, issue string) (int, any) {
			t.Helper()
			status, _ := pulls(t, get, issue)
			if status != http.StatusOK {
				return status, nil
			}
			_, credited := listed(t, fullMember, issue)
			rows := []any{}
			for _, item := range credited.([]any) {
				pull := item.(jsonObject)
				sha := fmt.Sprintf("%040d", int(pull["number"].(float64)))
				row := jsonObject{"repo": pull["repo"], "number": pull["number"], "sha": sha}
				record := pull["repo"].(string)
				if record == learnedThroughAFork {
					record = "acme/widgets"
				}
				owner, repo, _ := strings.Cut(record, "/")
				stamped := get("/api/v2/ci-verification?" + url.Values{
					"issue": {issue}, "owner": {owner}, "repo": {repo}, "number": {fmt.Sprint(pull["number"])}, "sha": {sha},
				}.Encode())
				switch stamped.Code {
				case http.StatusOK:
					maps.Copy(row, decodePart(t, stamped))
				case http.StatusNotFound:
				case http.StatusForbidden:
					return http.StatusOK, nil
				default:
					t.Fatalf("read the CI verification of %v: status=%d body=%s", pull, stamped.Code, stamped.Body.String())
				}
				rows = append(rows, row)
			}
			return status, rows
		}},
	}
}

func TestEachPartOfTheIssueReadAnswersWhatTheReadItReplacesAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{CiStamps: widgetsCIStamps{}})
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		testserver.SetDefaultRepository(t, rig.Handler, project, "acme/widgets")
	}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", apitest.BrokerTestProject)
	issue := seedIssueParts(t, rig, apitest.BrokerTestProject, "")
	hidden := seedIssueParts(t, rig, apitest.PrivateTestProject, issue)
	without := rig.Issue(t, apitest.BrokerTestProject, "No pull request yet", nil)
	recordPartResult(t, rig, issue, "k2", "fail")
	recordPartResult(t, rig, hidden, "dispatch://"+issue+"/artifact/verification-md#b-k2", "pass")
	commentAsAgent(t, rig, apitest.ScopedToken, issue, "The list reads each ask once.")
	commentAsAgent(t, rig, apitest.NamingToken, hidden, "The hidden half waits.")
	at := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	apitest.SeedExec(t, rig.Database, "the default branch of acme/widgets", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`)
	for index, key := range []string{issue, hidden} {
		apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 7+index, fmt.Sprintf("%040d", 7+index), key, "main", fmt.Sprintf("%040x", 0xd0+index))
		apitest.VerifyFixturePullRepository(t, rig.Database, "acme/widgets", 7+index)
		apitest.WritePullRequestHeads(t, rig.Database,
			apitest.PullRequestHead{Repo: "acme/widgets", Number: 41 + index, State: "open", Issue: key, EventAt: &at},
			apitest.PullRequestHead{Repo: "acme/tools", Number: 3 + index, State: "closed", Issue: key, EventAt: &at},
			apitest.PullRequestHead{Repo: learnedThroughAFork, Number: 61 + index, State: "closed", Issue: key, EventAt: &at})
	}
	apitest.SeedExec(t, rig.Database, "the fork that two pull requests were learned through", `
		update pull_request_heads set read_via = 'acme/widgets' where repo = $1`, learnedThroughAFork)
	apitest.SeedExec(t, rig.Database, "a refused close of the issue", `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision)
		values ($1, gen_random_uuid(), 1, '{"kind":"user","id":"alice"}', 'refused', $2, $3, 1)`,
		issue, "CLOSE_PULL_REQUEST_OPEN", issue+" stays open: its pull requests acme/widgets#41 are still open.")
	rig.MakePrivate(t)

	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person = apitest.SightOutsider
	rig.Broker.Says("the-daemon-of-the-hidden-project", daemon)
	limitedDaemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject)
	limitedDaemon.Person = apitest.SightRestricted
	rig.Broker.Says("the-daemon-of-a-restricted-member", limitedDaemon)
	limitedAgent := apitest.LiveNamedToken(rig.Caller.Jkt)
	limitedAgent.Person, limitedAgent.Session = apitest.SightRestricted, "session-of-a-restricted-member"
	rig.Broker.Says("the-agent-of-a-restricted-member", limitedAgent)
	rig.Broker.Says("a-delegated-token", apitest.PersonScopedTokenAnswer(rig.Caller.Jkt))
	rig.Broker.Says("a-read-only-token", apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says("a-token-that-only-files-issues", apitest.LiveIssueCreateToken(rig.Caller.Jkt, apitest.BrokerTestProject, apitest.BrokerTestSession))
	byToken := func(token string) issueReader {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	byPerson := func(login string) issueReader {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	const sees, seesNot, unknown = "sees", "sees not", "as today"
	for _, reader := range []struct {
		name    string
		get     issueReader
		hidden  string
		limited bool
	}{
		{"a person on the project", byPerson(apitest.BrokerTestPerson), sees, false},
		{"a person who is not on the project", byPerson(apitest.SightOutsider), seesNot, false},
		{"a restricted member", byPerson(apitest.SightRestricted), seesNot, true},
		{"an agent whose token acts for a restricted member", byToken("the-agent-of-a-restricted-member"), seesNot, true},
		{"a daemon whose token acts for a restricted member", byToken("the-daemon-of-a-restricted-member"), seesNot, true},
		{"a session", func(path string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, rig.Handler, http.MethodGet, path, nil)
		}, unknown, false},
		{"a session whose token names another project", byToken(apitest.ScopedToken), seesNot, false},
		{"a delegated token", byToken("a-delegated-token"), unknown, false},
		{"a read-only token", byToken("a-read-only-token"), unknown, false},
		{"a token with one narrow scope", byToken("a-token-that-only-files-issues"), unknown, false},
		{"the hidden project's own daemon for an outsider", byToken("the-daemon-of-the-hidden-project"), sees, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, key := range []string{issue, hidden} {
				for _, part := range replacedReads(byPerson(apitest.BrokerTestPerson)) {
					status, want := part.read(t, reader.get, key)
					path := issuePartsPath(key, part.include)
					response := reader.get(path)
					if response.Code != status {
						t.Errorf("GET %s answers %d %s, and the read it replaces answers %d", path, response.Code, response.Body.String(), status)
					}
					if reader.hidden == seesNot && key == hidden && response.Code != http.StatusNotFound {
						t.Errorf("GET %s answers %d for a reader who does not see the issue, want 404", path, response.Code)
					}
					if (reader.hidden == sees || reader.hidden == seesNot && key == issue) && response.Code != http.StatusOK {
						t.Errorf("GET %s answers %d %s for a reader who sees the issue, want 200", path, response.Code, response.Body.String())
					}
					if response.Code != http.StatusOK || status != http.StatusOK {
						continue
					}
					if reader.hidden == seesNot && strings.Contains(response.Body.String(), hidden) {
						t.Errorf("GET %s names the hidden issue: %s", path, response.Body.String())
					}
					got, given := decodePart(t, response)[part.member]
					if given != (want != nil) {
						t.Errorf("GET %s gives the member %s: %t, and the read it replaces gives it: %t", path, part.member, given, want != nil)
					}
					if got, want = withoutMembers(got, "learned_at"), withoutMembers(want, "learned_at"); !reflect.DeepEqual(got, want) {
						t.Errorf("GET %s answers %s %v, and the read it replaces answers %v", path, part.member, got, want)
					}
				}
			}
			if reader.hidden == unknown {
				return
			}
			body := decodePart(t, apitest.WantStatus(t, "read each part",
				reader.get(issuePartsPath(issue, everyIssuePart)+"&close_verification=all"), http.StatusOK))
			serving, stamped := 1.0, 0
			if reader.hidden == sees {
				serving = 2
			}
			if got := body["coverage"].(jsonObject)["requirements"].([]any)[0].(jsonObject)["checks"]; got != serving {
				t.Errorf("the coverage counts %v checks that serve r1, want %v", got, serving)
			}
			closing := body["close"].(jsonObject)
			if blockers := fmt.Sprint(closing["blockers"]); strings.Contains(blockers, hidden) != (reader.hidden == sees) {
				t.Errorf("the close is blocked by %s, and the reader %s the open child %s", blockers, reader.hidden, hidden)
			}
			for _, member := range []string{"blockers", "request"} {
				if told := fmt.Sprint(closing[member]); !strings.Contains(told, "acme/widgets#41") {
					t.Errorf("the %s of the close: %s, want the open pull request acme/widgets#41 in it", member, told)
				}
			}
			verification, _ := closing["verification"].(jsonObject)
			if deliveries, _ := verification["deliveries"].([]any); len(deliveries) != 1 {
				t.Errorf("the close names the deliveries %v, want the one merge of the issue", deliveries)
			}
			if len(body["collaborators"].(jsonObject)["agents"].([]any)) != 1 {
				t.Errorf("the collaborators are %v, want one agent", body["collaborators"])
			}
			none := decodePart(t, apitest.WantStatus(t, "read an issue with no pull request",
				reader.get(issuePartsPath(without, "pull_requests,verification")), http.StatusOK))
			if reader.limited {
				for _, answer := range []jsonObject{body, none} {
					for _, member := range []string{"pull_requests", "verification"} {
						if rows, given := answer[member]; given {
							t.Errorf("%s is %v, want it left out", member, rows)
						}
					}
				}
				return
			}
			if !reflect.DeepEqual(none["pull_requests"], []any{}) || !reflect.DeepEqual(none["verification"], []any{}) {
				t.Errorf("an issue with no pull request answers pull_requests %v and verification %v, want [] for each",
					none["pull_requests"], none["verification"])
			}
			stamps := body["verification"].([]any)
			for _, row := range stamps {
				if row := row.(jsonObject); row["verified_rev"] == "7" && row["verified_stream"] == "11" {
					stamped++
				}
			}
			if stamped != 3 || len(stamps) != 4 || len(body["pull_requests"].([]any)) != 4 {
				t.Errorf("the verification is %v of the pull requests %v, want four of each and the stamps of the three whose record is of the issue's repository",
					stamps, body["pull_requests"])
			}
		})
	}
}

func breakDocument(t *testing.T, database *store.Store, documents docs.API, document string, fault func(context.Context, *store.Store, string) error) {
	t.Helper()
	if err := documents.Evict(t.Context(), document); err != nil {
		t.Fatalf("close the room of %s: %v", document, err)
	}
	if err := fault(t.Context(), database, document); err != nil {
		t.Fatalf("break the document %s: %v", document, err)
	}
}

func uploadPartDocument(t *testing.T, handler http.Handler, part, issue string) string {
	t.Helper()
	name, content := "spec.md", apitest.TwoRequirements+"\nThe list is short.\n"
	if part == "close" {
		name, content = "verification.md", partChecks(issue)
	}
	return apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, name, content).Artifact.ID
}

func issueWithSpec(t *testing.T, handler http.Handler, project string) string {
	t.Helper()
	const title = "List each open ask with its requirements"
	testserver.CreateTestIssue(t, handler, project, "The first issue of "+project)
	return apitest.CreatedIssue(t, title, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		jsonObject{"project": project, "title": title, "spec": apitest.TwoRequirements, "force": true}, "alice")).Key
}

func TestTheIssueReadDoesNotMixOldAccessWithItsNewParts(t *testing.T) {
	t.Parallel()
	const project, other = "LIST", "AUDIT"
	type turning struct {
		reader, writer http.Handler
		database       *store.Store
		documents      docs.API
		commits        *storetest.CommitBetweenReads
		issue          string
		hide           func(project string)
	}
	setUp := func(t *testing.T) turning {
		t.Helper()
		database := storetest.Open(t)
		commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
		reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits), CiStamps: testserver.StampedCIStamps{}})
		writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
		return turning{
			reader: reader, writer: writer, database: database, documents: deps.Docs, commits: commits, issue: issueWithSpec(t, writer, project),
			hide: func(project string) { testserver.MakeProjectPrivate(t, database, deps, project) },
		}
	}
	readAs := func(t *testing.T, with turning, part, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, with.reader, http.MethodGet, issuePartsPath(with.issue, part), nil, login)
	}
	readWhileHiding := func(t *testing.T, with turning, part, project string) *httptest.ResponseRecorder {
		t.Helper()
		with.commits.Arm(func() { with.hide(project) })
		response := readAs(t, with, part, "bob")
		if !with.commits.Fired() {
			t.Fatal("the project did not turn private while the request read project access")
		}
		return response
	}
	for _, part := range strings.Split(everyIssuePart, ",") {
		t.Run(part+" of an issue that turns private", func(t *testing.T) {
			with := setUp(t)
			apitest.WantStatus(t, "read the issue before", readAs(t, with, part, "bob"), http.StatusOK)
			apitest.RequireRefused(t, readWhileHiding(t, with, part, project), http.StatusNotFound, "ISSUE_NOT_FOUND")
			apitest.WantStatus(t, "read the issue as its project's owner", readAs(t, with, part, "alice"), http.StatusOK)
		})
	}
	for _, part := range []string{"coverage", "close"} {
		t.Run(part+" of a document that is no valid document, of an issue that turns private", func(t *testing.T) {
			with := setUp(t)
			document := uploadPartDocument(t, with.writer, part, with.issue)
			breakDocument(t, with.database, with.documents, document, docs.AppendTaskWithNoRoleForTest)
			apitest.RequireRefused(t, readAs(t, with, part, "bob"), http.StatusConflict, "DOC_SCHEMA")
			apitest.RequireRefused(t, readWhileHiding(t, with, part, project), http.StatusNotFound, "ISSUE_NOT_FOUND")
		})
	}
	for _, row := range []struct {
		part          string
		of            func(part any, child string) any
		before, after any
	}{
		{"close", func(part any, child string) any { return strings.Contains(fmt.Sprint(part), child) }, true, false},
		{"coverage", func(part any, _ string) any {
			return part.(jsonObject)["requirements"].([]any)[0].(jsonObject)["checks"]
		}, 1.0, 0.0},
	} {
		t.Run(row.part+" with an open child of a project that turns private", func(t *testing.T) {
			with := setUp(t)
			testserver.CreateTestIssue(t, with.writer, other, "An audit of its own")
			child := apitest.CreateChildIssue(t, with.writer, other, with.issue, "Audit the list.").Key
			apitest.UploadDocument(t, with.writer, "/api/v1/issues/"+child, "verification.md", partChecks(with.issue))
			of := func(what string, response *httptest.ResponseRecorder) any {
				t.Helper()
				return row.of(decodePart(t, apitest.WantStatus(t, what, response, http.StatusOK))[row.part], child)
			}
			if got := of("read before", readAs(t, with, row.part, "bob")); got != row.before {
				t.Fatalf("bob reads %v before the child's project turns private, want %v", got, row.before)
			}
			if got := of("read while the child's project turns private", readWhileHiding(t, with, row.part, other)); got != row.after {
				t.Errorf("bob reads %v once the child's project turned private, want %v", got, row.after)
			}
			if got := of("read as the owner", readAs(t, with, row.part, "alice")); got != row.before {
				t.Errorf("the owner reads %v, want %v", got, row.before)
			}
		})
	}
}

func coverageOf(t *testing.T, handler http.Handler, issue string) any {
	t.Helper()
	return decodePart(t, apitest.WantStatus(t, "read the coverage",
		apitest.DispatchRequest(t, handler, http.MethodGet, issuePartsPath(issue, "coverage"), nil, "alice"), http.StatusOK))["coverage"]
}

func specOf(t *testing.T, handler http.Handler, issue string) string {
	t.Helper()
	return coverageOf(t, handler, issue).(jsonObject)["spec_artifact_id"].(string)
}

func TestTheIssueReadTakesTheSpecAndThePlanOfItsCoverageFromOneMoment(t *testing.T) {
	t.Parallel()
	anotherSpec := func(t *testing.T, _ http.Handler, database *store.Store, issue, notes string) {
		apitest.SeedExec(t, database, "an issue with no spec", `update artifacts set is_primary = false where issue_key = $1`, issue)
		apitest.SeedExec(t, database, "the notes as the spec of the issue", `update artifacts set is_primary = true where id = $1::uuid`, notes)
	}
	for _, row := range []struct {
		arrives string
		broken  bool
		write   func(t *testing.T, writer http.Handler, database *store.Store, issue, notes string)
	}{
		{"a plan", false, func(t *testing.T, writer http.Handler, _ *store.Store, issue, _ string) {
			apitest.UploadDocument(t, writer, "/api/v1/issues/"+issue, "plan.md", apitest.PlanTaskServing("t1", "dispatch://"+issue+"/spec#b-r1"))
		}},
		{"another spec", false, anotherSpec},
		{"a valid spec in the place of one that is no valid document", true, anotherSpec},
	} {
		t.Run(row.arrives+" that arrives during the read", func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads("select a.ref_key from artifacts a where a.issue_key = $1 and a.is_primary")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			issue := issueWithSpec(t, writer, "LIST")
			if row.broken {
				breakDocument(t, database, deps.Docs, specOf(t, writer, issue), docs.AppendTaskWithNoRoleForTest)
			}
			notes := apitest.UploadDocument(t, writer, "/api/v1/issues/"+issue, "notes.md", ":::requirement{#r3}\nThe list names its reader.\n:::\n").Artifact.ID
			read := func() any {
				t.Helper()
				return coverageOf(t, reader, issue)
			}
			var before any
			if row.broken {
				apitest.RequireRefused(t, apitest.DispatchRequest(t, reader, http.MethodGet, issuePartsPath(issue, "coverage"), nil, "alice"),
					http.StatusConflict, "DOC_SCHEMA")
			} else {
				before = read()
			}
			commits.Arm(func() { row.write(t, writer, database, issue, notes) })
			during := read()
			if !commits.Fired() {
				t.Fatalf("%s did not arrive while the request read the coverage", row.arrives)
			}
			after := read()
			if reflect.DeepEqual(before, after) {
				t.Fatalf("%s did not change the coverage %v, so this test cannot see it arrive", row.arrives, after)
			}
			if !reflect.DeepEqual(during, after) {
				t.Errorf("the coverage is %v while %s arrives, want the %v of after it", during, row.arrives, after)
			}
		})
	}
}

func TestTheIssueReadOfTheCoverageAloneSpeaksOfNoCloseWhereTheSpecKeepsChanging(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writer, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
	issue := issueWithSpec(t, writer, "LIST")
	notes := apitest.UploadDocument(t, writer, "/api/v1/issues/"+issue, "notes.md", ":::requirement{#r3}\nThe list names its reader.\n:::\n").Artifact.ID
	documents, changes := []string{specOf(t, writer, issue), notes}, 0
	everyRead := &apitest.StatementHook{SQL: "select a.ref_key from artifacts a where a.issue_key = $1 and a.is_primary", After: func() {
		changes++
		apitest.SeedExec(t, database, "an issue with no spec", `update artifacts set is_primary = false where issue_key = $1`, issue)
		apitest.SeedExec(t, database, "the other document as its spec", `update artifacts set is_primary = true where id = $1::uuid`, documents[changes%2])
	}}
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, everyRead)})
	refused := apitest.RequireRefused(t, apitest.DispatchRequest(t, reader, http.MethodGet, issuePartsPath(issue, "coverage"), nil, "alice"),
		http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", issue)
	if strings.Contains(strings.ToLower(refused.Error), "close") {
		t.Errorf("the refusal of the coverage speaks of a close: %s", refused.Error)
	}
}

func TestTheIssueReadMarksTheOnePullRequestWhoseCIRecordOverflowed(t *testing.T) {
	t.Parallel()
	failures := widgetsCIStamps{"41": fmt.Errorf("read a head: %w", cistore.ErrRecordOverflowed)}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{CiStamps: failures})
	issue := testserver.CreateTestIssue(t, handler, "LIST", "List each open ask")
	testserver.SetDefaultRepository(t, handler, "LIST", "acme/widgets")
	at := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	for _, number := range []int{41, 42} {
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/widgets", Number: number, State: "open", Issue: issue, EventAt: &at})
	}
	get := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, issuePartsPath(issue, "verification"), nil, "alice")
	}
	want := []any{
		jsonObject{"repo": "acme/widgets", "number": 41.0, "sha": fmt.Sprintf("%040d", 41), "overflowed": true},
		jsonObject{"repo": "acme/widgets", "number": 42.0, "sha": fmt.Sprintf("%040d", 42), "verified_rev": "7", "verified_stream": "11"},
	}
	if got := decodePart(t, apitest.WantStatus(t, "read beside an overflowed record", get(), http.StatusOK))["verification"]; !reflect.DeepEqual(got, any(want)) {
		t.Errorf("the verification is %v, want %v", got, want)
	}
	failures["42"] = errors.New("the bus is closed")
	apitest.RequireRefused(t, get(), http.StatusInternalServerError, "INTERNAL")
}

func TestThePartsOfAnIssueReadAtAPastTimeLeaveLaterChangesOut(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{CiStamps: testserver.StampedCIStamps{}})
	issue := seedIssueParts(t, rig, apitest.BrokerTestProject, "")
	commentAsAgent(t, rig, apitest.ScopedToken, issue, "The list reads each ask once.")
	closed := rig.Issue(t, apitest.BrokerTestProject, "Name the list", nil)
	setStatus := func(status string) {
		t.Helper()
		apitest.RequireTaken(t, "set the status "+status,
			rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+closed, jsonObject{"status": status}), http.StatusOK)
	}
	setStatus("done")
	get := func(path, tag string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, apitest.BrokerTestPerson)
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		return rig.Serve(request)
	}
	path, closedPath := issuePartsPath(issue, everyIssuePart), issuePartsPath(closed, "close,coverage")
	then := decodePart(t, apitest.WantStatus(t, "read the parts before the cut", get(path, ""), http.StatusOK))
	closedRead := decodePart(t, apitest.WantStatus(t, "read the closed issue before the cut", get(closedPath, ""), http.StatusOK))
	closedThen, uncovered := closedRead["close"].(jsonObject), closedRead["coverage"].(jsonObject)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())

	recordPartResult(t, rig, issue, "k1", "fail")
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md",
		partChecks(issue)+"\n"+apitest.CheckServing("k3", "dispatch://"+issue+"/spec#b-r1"))
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "spec.md", apitest.TwoRequirements+"\n:::requirement{#r3}\nThe list names its reader.\n:::\n")
	apitest.RequireTaken(t, "comment after the cut", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments",
		jsonObject{"body": "A later word."}, "carol"), http.StatusCreated)
	setStatus("in_progress")

	live := apitest.WantStatus(t, "read the parts after the cut", get(path, ""), http.StatusOK)
	now := decodePart(t, live)
	for _, member := range []string{"coverage", "collaborators", "close"} {
		if reflect.DeepEqual(now[member], then[member]) {
			t.Errorf("no change after the cut moved %s, so this test cannot see one", member)
		}
	}
	pastPath := testserver.WithAsOf(t, path, cut)
	past := apitest.WantStatus(t, "read the parts at the cut", get(pastPath, ""), http.StatusOK)
	if got := past.Header().Get(contracts.DispatchAsOfHeader); got != cut.String() {
		t.Errorf("the answer at the cut names the time %q, want %s", got, cut)
	}
	read := decodePart(t, past)
	for _, member := range []string{"verification", "pull_requests"} {
		if value, given := read[member]; given {
			t.Errorf("the answer at the cut gives %s %v, and no record gives it", member, value)
		}
		if _, given := then[member]; !given {
			t.Errorf("the present answer gives no %s", member)
		}
	}
	coverage := then["coverage"].(jsonObject)
	delete(coverage, "gaps")
	delete(coverage, "index_owed")
	withoutMembers(coverage["requirements"], "state", "checks", "plan_tasks", "gaps")
	if !reflect.DeepEqual(read["coverage"], any(coverage)) {
		t.Errorf("the coverage at the cut is %v, want the %v of then", read["coverage"], coverage)
	}
	collaborators := then["collaborators"].(jsonObject)
	if len(collaborators["agents"].([]any)) == 0 {
		t.Error("the present answer names no agent, so this test cannot see one left out")
	}
	delete(collaborators, "agents")
	if !reflect.DeepEqual(read["collaborators"], any(collaborators)) {
		t.Errorf("the collaborators at the cut are %v, want the %v of then", read["collaborators"], collaborators)
	}
	state := then["close"].(jsonObject)
	delete(state, "blockers")
	delete(state, "request")
	if !reflect.DeepEqual(read["close"], any(state)) {
		t.Errorf("the close at the cut is %v, want the %v of then", read["close"], state)
	}
	closedRead = decodePart(t, apitest.WantStatus(t, "read the closed issue at the cut", get(testserver.WithAsOf(t, closedPath, cut), ""), http.StatusOK))
	closedPast := closedRead["close"]
	if gaps := uncovered["gaps"]; !reflect.DeepEqual(gaps, []any{"the spec marks no requirements"}) {
		t.Errorf("the issue with no spec has the gaps %v, so this test cannot see them left out", gaps)
	}
	delete(uncovered, "gaps")
	if !reflect.DeepEqual(closedRead["coverage"], any(uncovered)) {
		t.Errorf("the coverage of the issue with no spec is %v at the cut, want the %v of then", closedRead["coverage"], uncovered)
	}
	delete(closedThen, "request")
	if closedThen["state"] != "closed" || !reflect.DeepEqual(closedPast, any(closedThen)) {
		t.Errorf("the close of the issue that opened again is %v at the cut, want the closed %v of then", closedPast, closedThen)
	}

	const token = "a-token-that-reads-at-the-cut-only"
	testserver.SayCutToken(t, rig.BrokerTokenRig, rig.Caller, token, cut)
	cutRead := apitest.WantStatus(t, "read the parts with a token of the cut", rig.Send(t, token, http.MethodGet, path, nil), http.StatusOK)
	if got := decodePart(t, cutRead); !reflect.DeepEqual(got, decodePart(t, past)) {
		t.Errorf("a token of the cut reads %v, and as_of reads %s", got, past.Body.String())
	}
	apitest.RequireRefused(t, rig.Send(t, token, http.MethodGet, issuePartsPath(issue, "close")+"&close_verification=all", nil),
		http.StatusBadRequest, "AS_OF_NOT_SERVED", "close_verification")

	liveTag, pastTag := live.Header().Get("ETag"), past.Header().Get("ETag")
	if liveTag == "" || pastTag == liveTag {
		t.Errorf("the present answer has the tag %q and the one at the cut %q, want two tags", liveTag, pastTag)
	}
	apitest.WantStatus(t, "read the cut with the present answer's tag", get(pastPath, liveTag), http.StatusOK)
	if pastTag != "" {
		apitest.WantStatus(t, "read the present with the tag of the cut", get(path, pastTag), http.StatusOK)
	}
}

func TestTheIssueReadRefusesACloseVerificationThatItCannotAnswer(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	before := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, before.Time())
	issue := testserver.CreateTestIssue(t, handler, "LIST", "An issue made after the first cut")
	after := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, after.Time())
	get := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	}
	for _, row := range []struct {
		name, path string
		status     int
		code       string
		words      []string
	}{
		{"without the close", issuePartsPath(issue, "coverage") + "&close_verification=all", http.StatusBadRequest, "INVALID_INPUT",
			[]string{"close_verification requires include=close"}},
		{"with no part", "/api/v2/issues/" + issue + "?close_verification=all", http.StatusBadRequest, "INVALID_INPUT",
			[]string{"close_verification requires include=close"}},
		{"with a past time", testserver.WithAsOf(t, issuePartsPath(issue, "close")+"&close_verification=all", after), http.StatusBadRequest,
			"AS_OF_NOT_SERVED", []string{"close_verification"}},
		{"an issue made after the past time", testserver.WithAsOf(t, issuePartsPath(issue, "coverage,collaborators,close"), before), http.StatusNotFound, "ISSUE_NOT_FOUND", nil},
	} {
		t.Run(row.name, func(t *testing.T) { apitest.RequireRefused(t, get(row.path), row.status, row.code, row.words...) })
	}
	for _, selection := range []string{"", "all", "no-result-id"} {
		part := decodePart(t, apitest.WantStatus(t, "read the close of an issue with no delivery",
			get(issuePartsPath(issue, "close")+"&close_verification="+selection), http.StatusOK))["close"].(jsonObject)
		if verification, given := part["verification"]; given {
			t.Errorf("close_verification=%s of an issue with no delivery gives %v, want no verification", selection, verification)
		}
	}
}

func TestEachPartOfTheIssueReadRunsItsOwnStatementsAlone(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	options.CiStamps = testserver.StampedCIStamps{}
	handler, _, deps := testserver.NewTestServer(t, options)
	issue := testserver.CreateTestIssue(t, handler, "COST", "List each open ask")
	statements := func(login, path string) []string {
		t.Helper()
		counter.Take()
		request := httptest.NewRequestWithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true), http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", login)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		apitest.WantStatus(t, "read "+path, response, http.StatusOK)
		trips, batched := counter.TakeBatched()
		return slices.Concat(slices.DeleteFunc(trips, func(trip string) bool { return strings.HasPrefix(trip, "batch of ") }), batched)
	}
	requireCount := func(path string, want int) {
		t.Helper()
		if sent := statements("alice", path); len(sent) != want {
			t.Errorf("GET %s sends %d statements, want %d: %q", path, len(sent), want, issueReadStatementNames(sent))
		}
	}
	const plain = 3
	requireCount(issueRowReadPath(issue), plain)
	for _, row := range []struct {
		include string
		more    int
	}{
		{"verification", 5}, {"coverage", 11}, {"collaborators", 7}, {"pull_requests", 5}, {"close", 33},
	} {
		requireCount(issuePartsPath(issue, row.include), plain+row.more)
	}
	at := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: "acme/widgets", Number: 41, State: "open", Issue: issue, EventAt: &at})
	requireCount(issuePartsPath(issue, "pull_requests"), plain+5)
	requireCount(issuePartsPath(issue, "verification"), plain+6)
	requireCount(issueRowReadPath(issue), plain)
	testserver.SeedMember(t, database, deps, apitest.SightRestricted, "restricted", "COST")
	for login, want := range map[string]bool{"alice": true, apitest.SightRestricted: false} {
		plainly := statements(login, issueRowReadPath(issue))
		sent := statements(login, issuePartsPath(issue, "pull_requests,verification"))
		readsPulls := func(statement string) bool {
			return strings.Contains(statement, "pull_request_heads") && !slices.Contains(plainly, statement)
		}
		if got := slices.ContainsFunc(sent, readsPulls); got != want {
			t.Errorf("the read of %s sends a statement on the pull requests: %t, want %t: %q", login, got, want, sent)
		}
	}
}

func TestTheIssueReadGivesTheDeleteCountOfTheIssuesOwnDocumentThatIsNoValidDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, row := range []struct {
		part    string
		fault   func(context.Context, *store.Store, string) error
		code    string
		deletes any
		old     int
	}{
		{"coverage", docs.AppendTaskWithNoRoleForTest, "DOC_SCHEMA", 2.0, http.StatusBadRequest},
		{"close", docs.AppendTaskWithNoRoleForTest, "DOC_SCHEMA", 2.0, http.StatusBadRequest},
		{"coverage", docs.AppendUnknownElementForTest, "DOC_NEWER_CONTENT", nil, http.StatusConflict},
		{"close", docs.AppendUnknownElementForTest, "DOC_NEWER_CONTENT", nil, http.StatusConflict},
	} {
		t.Run(row.part+" "+row.code, func(t *testing.T) {
			issue := issueWithSpec(t, handler, strings.ToUpper(row.part[:3]+row.code[4:7]))
			document := uploadPartDocument(t, handler, row.part, issue)
			apitest.SeedExec(t, database, "a document that was deleted twice and restored", `
				insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 2)`, document)
			get := func(path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			}
			apitest.WantStatus(t, "read "+row.part+" of a valid document", get(issuePartsPath(issue, row.part)), http.StatusOK)
			breakDocument(t, database, deps.Docs, document, row.fault)
			response := get(issuePartsPath(issue, row.part))
			apitest.RequireRefused(t, response, http.StatusConflict, row.code)
			if deletes := decodePart(t, response)["delete_count"]; deletes != row.deletes {
				t.Errorf("include=%s names the delete count %v, want %v", row.part, deletes, row.deletes)
			}
			if old := get("/api/v2/issues/" + issue + "/" + row.part); old.Code != row.old {
				t.Errorf("GET .../%s answers %d %s, want %d", row.part, old.Code, old.Body.String(), row.old)
			}
			apitest.WantStatus(t, "read the parts that read no document", get(issuePartsPath(issue, "verification,collaborators,pull_requests")), http.StatusOK)
		})
	}
}

func TestTheIssueReadTellsAStoredPlansIssueOnlyToAReaderWhoSeesIt(t *testing.T) {
	t.Parallel()
	stored := newStoredPlanRig(t, apitest.SightHidden, "pass")
	apitest.WriteKnownMergeOnBase(t, stored.database, "acme/widgets", 31, apitest.HeadCommit, stored.issue, "main", apitest.MergeCommit)
	apitest.SeedExec(t, stored.database, "a plan that was deleted twice and restored", `
		insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 2)`, stored.id)
	get := func(path, login string) *httptest.ResponseRecorder {
		return stored.send(t, http.MethodGet, path, login, nil)
	}
	path := issuePartsPath(stored.issue, "close")
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		apitest.WantStatus(t, "read the close with a valid plan as "+login, get(path, login), http.StatusOK)
	}
	const noDocument = "A document that the checks of this issue rest on is no valid document. "
	for _, row := range []struct {
		name, code, words string
		set               func(*testing.T)
		status, version   int
	}{
		{"a block pointer that breaks a rule", "DOC_SCHEMA", noDocument, func(t *testing.T) { stored.setText(t, storedPlanPointerFault) }, http.StatusConflict, 1},
		{"more nested blocks than a document holds", "DOC_SCHEMA", noDocument,
			func(t *testing.T) { stored.setText(t, strings.Repeat("> ", 1000)+"deep\n") }, http.StatusConflict, 1},
		{"a newer schema", "DOC_NEWER_CONTENT", "A document that the checks of this issue rest on cannot be read yet. ", stored.setNewerSchema, http.StatusConflict, 1},
		{"a version that is not there", "VERSION_NOT_FOUND", "A plan that the checks of this issue rest on has no text at its selected version. ",
			stored.selectAbsentVersion, http.StatusNotFound, 9},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.set(t)
			for _, reader := range []struct {
				login, words string
				also         []string
			}{
				{apitest.SightOutsider, storedPlanWithoutWords, []string{stored.recorder, "planted77title", "version 1", "version 9"}},
				{apitest.SightControl, storedPlanWords(stored.recorder, row.version), []string{"planted77title"}},
			} {
				response := get(path, reader.login)
				if refusal := apitest.RequireRefused(t, response, row.status, row.code); refusal.Error != row.words+reader.words {
					t.Errorf("%s: the refusal is %q, want %q", reader.login, refusal.Error, row.words+reader.words)
				}
				stored.requireCauseUntold(t, response, reader.also...)
			}
			apitest.WantStatus(t, "read the parts that read no plan",
				get(issuePartsPath(stored.issue, "verification,coverage,collaborators,pull_requests"), apitest.SightOutsider), http.StatusOK)
		})
	}
}
