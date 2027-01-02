//go:build testhooks

package access_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func halfSentBody(t *testing.T, r *http.Request, meanwhile func()) {
	t.Helper()
	whole, err := io.ReadAll(r.Body)
	if err != nil || len(whole) < 2 {
		t.Fatalf("read the %d bytes of the body to send: %v", len(whole), err)
	}
	half := len(whole) / 2
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(whole[:half]), readerFunc(func([]byte) (int, error) {
		meanwhile()
		return 0, io.EOF
	}), bytes.NewReader(whole[half:])))
}

type readerFunc func([]byte) (int, error)

func (read readerFunc) Read(p []byte) (int, error) { return read(p) }

const lateProject, otherLateProject, lateAdmin = apitest.BrokerTestProject, "OTHER", "late-admin@d.example"

type lateWrite struct {
	what    string
	send    func(t *testing.T) *http.Request
	change  func()
	stored  func() int64
	goes    bool
	missing func(t *testing.T) *http.Request
	named   []string
}

type lateRig struct {
	*testserver.PrivateProjectRig
	version string
	people  int
}

func (rig *lateRig) member(t *testing.T, kind string, projects ...string) string {
	t.Helper()
	rig.people++
	login := fmt.Sprintf("late-%d@d.example", rig.people)
	testserver.SeedMember(t, rig.Database, rig.Deps, login, kind, "")
	for _, project := range projects {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, kind, project)
	}
	return login
}

func (rig *lateRig) loses(t *testing.T, login, project string) {
	t.Helper()
	losesProject(t, rig.Deps, login, project)
}

func (rig *lateRig) as(login, method, path string, body any) func(t *testing.T) *http.Request {
	return func(t *testing.T) *http.Request {
		t.Helper()
		return apitest.NewDispatchRequest(t, method, "/api/"+rig.version+path, body, login)
	}
}

func (rig *lateRig) byToken(answer ciphertoken.Introspection, method, path string, body any) func(t *testing.T) *http.Request {
	token := "a-token-of-" + answer.Person
	rig.Broker.Says(token, answer)
	return func(t *testing.T) *http.Request {
		t.Helper()
		return rig.Caller.Presenting(t, method, "/api/"+rig.version+path, token, body)
	}
}

func (rig *lateRig) uploads(login, issue, file string) func(t *testing.T) *http.Request {
	return func(t *testing.T) *http.Request {
		t.Helper()
		form, contentType, err := apitest.MultipartUpload(map[string]string{"name": file}, file, "text/plain", []byte("Some notes.\n"))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/"+rig.version+"/issues/"+issue+"/artifacts", form)
		r.Header.Set("Content-Type", contentType)
		return apitest.WithPerson(r, login)
	}
}

func (rig *lateRig) answers(selected string) (method, path string, body map[string]any) {
	body = map[string]any{"selected": []string{selected}, "expected_edited_at": nil}
	if rig.version == "v1" {
		return http.MethodPost, "/answer", body
	}
	body["state"] = "answered"
	return http.MethodPut, "/state", body
}

func (rig *lateRig) asked(t *testing.T, issue string) string {
	t.Helper()
	opened := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which one?", "options": []map[string]any{{"label": "Yes"}, {"label": "No"}}, "actor": apitest.SessionActor(),
	})
	apitest.RequireTaken(t, "open the question", opened, http.StatusCreated)
	return apitest.DecodeBody[model.Ask](t, opened).ID
}

func (rig *lateRig) approvalAsked(t *testing.T) string {
	t.Helper()
	issue := rig.Issue(t, lateProject, "An issue with a document to approve", map[string]any{"spec": "A document to approve.\n"})
	var document string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id from artifacts where issue_key = $1`, issue).Scan(&document); err != nil {
		t.Fatalf("read the document of %s: %v", issue, err)
	}
	requested := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/approval-requests", map[string]any{
		"summary": "Approve this document?", "actor": apitest.SessionActor(),
	})
	apitest.RequireTaken(t, "ask for the approval", requested, http.StatusCreated)
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask.ID
}

func losesProject(t *testing.T, deps core.Deps, login, project string) {
	t.Helper()
	apitest.AccessWrite(t, deps.Store, "take "+project+" from "+login, func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, login, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func (rig *lateRig) writes(t *testing.T) []lateWrite {
	t.Helper()
	rig.CreateProject(t, otherLateProject)
	issue := rig.Issue(t, lateProject, "The issue written to", nil)
	other := rig.Issue(t, otherLateProject, "The issue of the other project", nil)
	count := func(statement string, args ...any) func() int64 {
		return func() int64 { return apitest.CountRows(t, rig.Database, statement, args...) }
	}
	unchanged := func() {}
	losing := func(login string) func() { return func() { rig.loses(t, login, lateProject) } }
	limiting := func(login string) func() {
		return func() { testserver.SeedMember(t, rig.Database, rig.Deps, login, "restricted", "") }
	}
	var writes []lateWrite
	add := func(what string, goes bool, send func(*testing.T) *http.Request, change func(), stored func() int64) {
		writes = append(writes, lateWrite{what: what, goes: goes, send: send, change: change, stored: stored})
	}

	comment := func(what string, goes bool, login string, change func()) {
		body := "Sent by " + login + "."
		add(what+" comments", goes, rig.as(login, http.MethodPost, "/issues/"+issue+"/comments", map[string]any{"body": body}), change,
			count(`select count(*) from comments where body = $1`, body))
	}
	keeps, loses, becomes := rig.member(t, "restricted", lateProject), rig.member(t, "restricted", lateProject), rig.member(t, "full")
	comment("a limited member who keeps the project", true, keeps, unchanged)
	comment("a limited member who loses the project", false, loses, losing(loses))
	comment("a full member who becomes limited", false, becomes, limiting(becomes))

	byToken := func(what string, goes bool, login string, change func()) {
		named := apitest.LiveNamedToken(rig.Caller.Jkt)
		named.Person, named.Projects = login, []string{lateProject}
		body := "Sent by a token of " + login + "."
		add(what+" comments", goes, rig.byToken(named, http.MethodPost, "/issues/"+issue+"/comments", map[string]any{"body": body}), change,
			count(`select count(*) from comments where body = $1`, body))
	}
	keeps, loses = rig.member(t, "restricted", lateProject), rig.member(t, "restricted", lateProject)
	byToken("a token for the project, whose person keeps it,", true, keeps, unchanged)
	byToken("a token for the project, whose person loses it,", false, loses, losing(loses))

	answer := func(what string, goes bool, login string, change func()) {
		ask := rig.asked(t, issue)
		method, path, body := rig.answers("Yes")
		add(what+" answers an ask", goes, rig.as(login, method, "/asks/"+ask+path, body), change,
			count(`select count(*) from asks where id = $1 and state <> 'open'`, ask))
	}
	keeps, loses = rig.member(t, "restricted", lateProject), rig.member(t, "restricted", lateProject)
	gains := rig.member(t, "restricted")
	answer("a limited member who keeps the project", true, keeps, unchanged)
	answer("a limited member who loses the project", false, loses, losing(loses))
	answer("a limited member who gains the project", true, gains, func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, gains, "restricted", lateProject)
	})

	upload := func(what string, goes bool, login string, change func()) {
		add(what+" uploads a file", goes, rig.uploads(login, issue, "notes-of-"+login+".txt"), change,
			count(`select count(*) from artifacts where issue_key = $1`, issue))
	}
	keeps, loses = rig.member(t, "restricted", lateProject), rig.member(t, "restricted", lateProject)
	upload("a limited member who keeps the project", true, keeps, unchanged)
	upload("a limited member who loses the project", false, loses, losing(loses))

	approve := func(what string, goes bool, login string, change func()) {
		ask := rig.approvalAsked(t)
		approves := apitest.ApproveOnlyAnswer(rig.Caller.Jkt)
		approves.Person = login
		method, path, body := rig.answers("Approve")
		add(what+" approves", goes, rig.byToken(approves, method, "/asks/"+ask+path, body), change,
			count(`select count(*) from asks where id = $1 and state <> 'open'`, ask))
	}
	keeps, loses = rig.member(t, "restricted", lateProject), rig.member(t, "restricted", lateProject)
	approve("an approve-only token, whose person keeps the project,", true, keeps, unchanged)
	approve("an approve-only token, whose person loses the project,", false, loses, losing(loses))

	settings := func(what string, goes bool, login, repository string, change func()) {
		method, path, body := http.MethodPut, "/default-repository", map[string]any{"repo": repository}
		if rig.version == "v2" {
			method, path, body = http.MethodPatch, "", map[string]any{"default_repository": repository}
		}
		add(what+" sets the project's repository", goes, rig.as(login, method, "/projects/"+lateProject+path, body), change,
			count(`select count(*) from projects where key = $1 and default_repo = $2`, lateProject, repository))
	}
	keeps, becomes = rig.member(t, "full"), rig.member(t, "full")
	settings("a full member", true, keeps, "example-org/kept", unchanged)
	settings("a full member who becomes limited", false, becomes, "example-org/late", limiting(becomes))

	if rig.version == "v2" {
		testserver.SeedMember(t, rig.Database, rig.Deps, lateAdmin, "full", "")
		owner := rig.member(t, "full")
		testserver.PersonalTokenOwnedBy(t, rig.Database, owner)
		var token string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select id from agent_tokens where owner = $1`, owner).Scan(&token); err != nil {
			t.Fatalf("read the token of %s: %v", owner, err)
		}
		add("an administrator who becomes limited revokes another's token", false, rig.as(lateAdmin, http.MethodDelete, "/tokens/"+token, map[string]any{}), limiting(lateAdmin),
			count(`select count(*) from agent_tokens where id = $1 and revoked_at is not null`, token))

		mint := func(what string, goes bool, login string, change func()) {
			add(what+" mints a token for it", goes, rig.as(login, http.MethodPost, "/me/agent-tokens", map[string]any{"name": "Minted late", "projects": []string{lateProject}}), change,
				count(`select count(*) from agent_tokens where owner = $1`, login))
		}
		keeps, loses = rig.member(t, "restricted", lateProject), rig.member(t, "restricted", lateProject)
		mint("a limited member who keeps the project", true, keeps, unchanged)
		mint("a limited member who loses the project", false, loses, losing(loses))
	}

	const shared, free = "c7000001", "c7000009"
	moves := rig.member(t, "restricted", lateProject)
	for nth, key := range []string{issue, other} {
		apitest.SeedExec(t, rig.Database, "a comment of "+key, `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, jsonb_build_object('kind', 'user', 'id', $3::text), $4)`,
			apitest.ChosenID(shared, nth+1), key, moves, "One of two with the same short id.")
	}
	const edited = "Edited by its short id."
	edit := map[string]any{"body": edited}
	writes = append(writes, lateWrite{
		what: "a limited member, whose short id names another comment once their project changed, edits",
		send: rig.as(moves, http.MethodPatch, "/comments/"+shared, edit), missing: rig.as(moves, http.MethodPatch, "/comments/"+free, edit), named: []string{free, shared},
		change: func() {
			rig.loses(t, moves, lateProject)
			testserver.SeedMember(t, rig.Database, rig.Deps, moves, "restricted", otherLateProject)
		},
		stored: count(`select count(*) from comments where body = $1`, edited),
	})
	return writes
}

func holdLateWrite(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, keyed bool, write lateWrite) {
	t.Helper()
	sent := func(request func(*testing.T) *http.Request) *http.Request {
		r := request(t)
		if keyed {
			r.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		}
		return r
	}
	before, changed := write.stored(), false
	r := sent(write.send)
	halfSentBody(t, r, func() { changed = true; write.change() })
	late := serve(r)
	stored := write.stored() - before
	switch {
	case !changed:
		t.Errorf("%s: %d %s before the body came", write.what, late.Code, late.Body)
	case write.goes:
		if late.Code >= http.StatusBadRequest || stored != 1 {
			t.Errorf("%s: %d %s with %d rows more, want it to go through with one", write.what, late.Code, late.Body, stored)
		}
	default:
		ask := write.send
		if write.missing != nil {
			ask = write.missing
		}
		now := serve(sent(ask))
		want := strings.NewReplacer(write.named...).Replace(now.Body.String())
		if late.Code < http.StatusBadRequest || late.Code != now.Code || late.Body.String() != want {
			t.Errorf("%s: the late write answers %d %s, and the same one sent now %d %s", write.what, late.Code, late.Body, now.Code, want)
		}
		if stored != 0 {
			t.Errorf("%s: the refused write stored %d rows", write.what, stored)
		}
	}
}

// TestAWriteWhoseBodyTakesLongReadsItsCallerAgain changes what the caller of a write may do while its body arrives. The write is
// then refused as the same one is when it is sent after the change, and it stores nothing. It goes through for a caller who may
// write once the body has come.
func TestAWriteWhoseBodyTakesLongReadsItsCallerAgain(t *testing.T) {
	t.Parallel()
	for _, secured := range []bool{false, true} {
		for _, version := range []string{"v1", "v2"} {
			for _, keyed := range []bool{false, true} {
				name := version
				if keyed {
					name += " with an Idempotency-Key"
				}
				if secured {
					name += " under row security"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := &lateRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Admins: []string{lateAdmin}}), version: version}
					writes := rig.writes(t)
					if secured {
						storetest.TurnRowSecurityOn(t, rig.Database)
					}
					*api.ServerAgeOfCallerReadForTest(rig.Served) = func(time.Duration) time.Duration { return time.Minute }
					for _, write := range writes {
						holdLateWrite(t, rig.Serve, keyed, write)
					}
				})
			}
		}
	}
}

// TestALateResultOfAPrivateProjectIsStored: the one project of a results-only token counts as seen in the second read of its
// caller too.
func TestALateResultOfAPrivateProjectIsStored(t *testing.T) {
	t.Parallel()
	for version, path := range map[string]string{"v1": "/results", "v2": "/spec-check-results"} {
		rig := testserver.NewSpecResultsRig(t)
		testserver.MakeProjectPrivateFor(t, rig.Database, rig.Deps, apitest.SpecResultsProject, apitest.BrokerTestPerson)
		*api.ServerAgeOfCallerReadForTest(rig.Served) = func(time.Duration) time.Duration { return time.Minute }
		token := rig.Token(nil)
		for _, keyed := range []bool{false, true} {
			holdLateWrite(t, rig.Serve, keyed, lateWrite{
				what: fmt.Sprintf("a results-only token on %s, keyed: %t,", version, keyed), goes: true, change: func() {},
				send: func(t *testing.T) *http.Request {
					return rig.Caller.Presenting(t, http.MethodPost, "/api/"+version+"/projects/"+apitest.SpecResultsProject+path, token, apitest.PassOf(apitest.ProbeCheck))
				},
				stored: func() int64 {
					return apitest.CountRows(t, rig.Database, `select count(*) from spec_check_results`)
				},
			})
		}
	}
}

// TestALateDelegatedWriteReadsItsCallerAgain is TestAWriteWhoseBodyTakesLongReadsItsCallerAgain for a session that the Legion
// daemon acts for, whose body a layer of its own reads.
func TestALateDelegatedWriteReadsItsCallerAgain(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		for _, keyed := range []bool{false, true} {
			rig := testserver.NewDelegationAPIRig(t)
			apitest.RequireTaken(t, "create the project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": testserver.DelegationProject, "name": "Delegation"}), http.StatusCreated)
			issue := apitest.CreateIssue(t, rig.Handler, map[string]any{"project": testserver.DelegationProject, "title": "The issue written to"}, "alice").Key
			testserver.SeedMember(t, rig.Database, rig.Deps, rig.Person, "restricted", testserver.DelegationProject)
			*api.ServerAgeOfCallerReadForTest(rig.Served) = func(time.Duration) time.Duration { return time.Minute }
			write := func(what string, goes bool, change func()) {
				body := "Delegated by one who " + what + "."
				holdLateWrite(t, rig.Serve, keyed, lateWrite{
					what: fmt.Sprintf("a delegated write on %s, keyed: %t, whose person %s,", version, keyed, what), goes: goes, change: change,
					send: func(t *testing.T) *http.Request {
						return rig.Caller.Presenting(t, http.MethodPost, "/api/"+version+"/issues/"+issue+"/comments", rig.Token, map[string]any{"body": body})
					},
					stored: func() int64 {
						return apitest.CountRows(t, rig.Database, `select count(*) from comments where body = $1`, body)
					},
				})
			}
			write("keeps the project", true, func() {})
			write("loses the project", false, func() {
				losesProject(t, rig.Deps, rig.Person, testserver.DelegationProject)
			})
		}
	}
}
