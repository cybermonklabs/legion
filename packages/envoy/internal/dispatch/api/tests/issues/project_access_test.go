//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

func TestALimitedMemberReadsOnlyItselfAndTheOwner(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "SHARED")
	f.MakePrivate(t, "SHARED")
	const pending, group, channel = "pending@example.com", "operators", "C0123456789"
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: apitest.AccessOwner}
	apitest.AccessWrite(t, f.Database, "set SHARED's access list and channel", func(tx pgx.Tx) error {
		if _, _, err := access.PutGroup(ctx, tx, f.Deps.Events, group, apitest.AccessOwner, []string{apitest.AccessFull}, by); err != nil {
			return err
		}
		for _, person := range []string{apitest.AccessOwner, apitest.AccessRestricted, apitest.AccessFull, pending} {
			if _, _, err := access.AddPrincipal(ctx, tx, f.Deps.Events, "SHARED", "person", person, by); err != nil {
				return err
			}
		}
		if _, _, err := access.AddPrincipal(ctx, tx, f.Deps.Events, "SHARED", "group", group, by); err != nil {
			return err
		}
		_, _, err := access.SetSlackChannels(ctx, tx, f.Deps.Events, "SHARED", []string{channel}, by, model.ServerViewer)
		return err
	})
	minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "SHARED reader", "projects": []string{"SHARED"}, "scopes": []string{model.ScopePerson},
	}, apitest.AccessRestricted)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint limited member's token: %d %s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token

	limited := model.ProjectAccess{
		Project: "SHARED", Owner: apitest.AccessOwner, Visibility: model.ProjectPrivate,
		People: []string{apitest.AccessOwner, apitest.AccessRestricted}, Groups: []string{},
		NotSignedIn: []string{}, SlackChannels: []string{},
	}
	full := model.ProjectAccess{
		Project: "SHARED", Owner: apitest.AccessOwner, Visibility: model.ProjectPrivate,
		People: []string{apitest.AccessFull, apitest.AccessOwner, pending, apitest.AccessRestricted}, Groups: []string{group},
		NotSignedIn: []string{pending}, SlackChannels: []string{channel},
	}
	check := func(t *testing.T, response *httptest.ResponseRecorder, want model.ProjectAccess, wantChannelTime bool) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("read access: %d %s", response.Code, response.Body.String())
		}
		got := apitest.DecodeBody[model.ProjectAccess](t, response)
		if (got.SlackChannelsChangedAt != nil) != wantChannelTime {
			t.Errorf("channel change timestamp = %v, want present: %t", got.SlackChannelsChangedAt, wantChannelTime)
		}
		got.SlackChannelsChangedAt = nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("access record = %+v, want %+v", got, want)
		}
	}
	checkLimited := func(t *testing.T, response *httptest.ResponseRecorder, want model.ProjectAccess) {
		t.Helper()
		if response.Code == http.StatusOK {
			object := apitest.DecodeBody[map[string]json.RawMessage](t, response)
			wantKeys := []string{"groups", "not_signed_in", "owner", "people", "project", "slack_channels", "slack_channels_changed_at", "visibility"}
			if keys := slices.Sorted(maps.Keys(object)); !slices.Equal(keys, wantKeys) {
				t.Fatalf("limited access JSON keys = %v, want %v", keys, wantKeys)
			}
		}
		check(t, response, want, false)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/SHARED/access"
		t.Run(version+"/full sign-in", func(t *testing.T) {
			check(t, f.Send(t, http.MethodGet, path, nil, apitest.AccessFull), full, true)
		})
		t.Run(version+"/limited sign-in", func(t *testing.T) {
			checkLimited(t, f.Send(t, http.MethodGet, path, nil, apitest.AccessRestricted), limited)
		})
	}
	t.Run("v2/limited token", func(t *testing.T) {
		checkLimited(t, apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/SHARED/access", nil, token), limited)
	})

	t.Run("listed owner who never signed in", func(t *testing.T) {
		const legacyOwner = "legacy-owner@example.com"
		apitest.SeedExec(t, f.Database, "insert a project with a legacy owner",
			`insert into projects (key, name, default_assignee) values ('LEGACY', 'Legacy', $1)`, legacyOwner)
		f.MakePrivate(t, "LEGACY")
		apitest.AccessWrite(t, f.Database, "list LEGACY's readers", func(tx pgx.Tx) error {
			for _, person := range []string{apitest.AccessFull, apitest.AccessRestricted} {
				if _, _, err := access.AddPrincipal(ctx, tx, f.Deps.Events, "LEGACY", "person", person, by); err != nil {
					return err
				}
			}
			return nil
		})
		const path = "/api/v2/projects/LEGACY/access"
		limited := model.ProjectAccess{
			Project: "LEGACY", Owner: legacyOwner, Visibility: model.ProjectPrivate,
			People: []string{apitest.AccessRestricted}, Groups: []string{},
			NotSignedIn: []string{}, SlackChannels: []string{},
		}
		checkLimited(t, f.Send(t, http.MethodGet, path, nil, apitest.AccessRestricted), limited)
		apitest.AccessWrite(t, f.Database, "list LEGACY's owner", func(tx pgx.Tx) error {
			_, _, err := access.AddPrincipal(ctx, tx, f.Deps.Events, "LEGACY", "person", legacyOwner, by)
			return err
		})
		full := model.ProjectAccess{
			Project: "LEGACY", Owner: legacyOwner, Visibility: model.ProjectPrivate,
			People: []string{apitest.AccessFull, legacyOwner, apitest.AccessRestricted}, Groups: []string{},
			NotSignedIn: []string{legacyOwner}, SlackChannels: []string{},
		}
		check(t, f.Send(t, http.MethodGet, path, nil, apitest.AccessFull), full, false)
		limited.People = []string{legacyOwner, apitest.AccessRestricted}
		checkLimited(t, f.Send(t, http.MethodGet, path, nil, apitest.AccessRestricted), limited)
	})

	t.Run("restricted owner", func(t *testing.T) {
		apitest.SeedExec(t, f.Database, "make SHARED's owner restricted",
			`update people set member_kind = 'restricted' where email = $1`, apitest.AccessOwner)
		owned := limited
		owned.People = []string{apitest.AccessOwner}
		checkLimited(t, f.Send(t, http.MethodGet, "/api/v2/projects/SHARED/access", nil, apitest.AccessOwner), owned)
	})
}

// Only the owner, while a full member, and an administrator change a project's access: a full
// member who sees the project and a restricted member its list names are refused, at /api/v1 too.
func TestOnlyTheOwnerOrAnAdminChangesAProjectsAccess(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "OWNED")
	apitest.WantAccess(t, "the owner lists the restricted member", f.Send(t, http.MethodPut,
		"/api/v2/projects/OWNED/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})

	for _, version := range []string{"/api/v1", "/api/v2"} {
		put := func(login string) *httptest.ResponseRecorder {
			return f.Send(t, http.MethodPut, version+"/projects/OWNED/access", map[string]any{"visibility": model.ProjectPublic}, login)
		}
		for _, refused := range []string{apitest.AccessFull, apitest.AccessRestricted} {
			apitest.WantAccess(t, version+" visibility by "+refused, put(refused), http.StatusForbidden, apicode.ProjectOwnerRequired)
			apitest.WantAccess(t, version+" a person listed by "+refused, f.Send(t, http.MethodPut,
				version+"/projects/OWNED/access/persons/other@example.com", nil, refused), http.StatusForbidden, apicode.ProjectOwnerRequired)

		}
		for _, taken := range []string{apitest.AccessOwner, apitest.AccessAdmin} {
			apitest.WantAccess(t, version+" visibility by "+taken, put(taken), http.StatusOK, apicode.Code{})
		}
	}
	apitest.WantAccess(t, "a write naming neither owner nor visibility", f.Send(t, http.MethodPut, "/api/v2/projects/OWNED/access",
		map[string]any{}, apitest.AccessOwner), http.StatusBadRequest, apicode.ProjectAccessInput)

	apitest.WantAccess(t, "a transfer to a restricted member", f.Send(t, http.MethodPut, "/api/v2/projects/OWNED/access",
		map[string]any{"owner": apitest.AccessRestricted}, apitest.AccessOwner), http.StatusBadRequest, apicode.OwnerNotAllowed)

	apitest.SeedExec(t, f.Database, "make the owner restricted", `update people set member_kind = 'restricted' where email = $1`, apitest.AccessOwner)
	apitest.WantAccess(t, "visibility by the owner made restricted", f.Send(t, http.MethodPut, "/api/v2/projects/OWNED/access",
		map[string]any{"visibility": model.ProjectPublic}, apitest.AccessOwner), http.StatusForbidden, apicode.ProjectOwnerRequired)

}

// A create makes the project's default assignee its owner (the insert trigger
// projects_owner_from_default), so a full member's create that names a restricted member as the
// default is refused at both versions and creates nothing: no project, no event, and the
// restricted member's sign-in reads no such project. A create that names a full member stands and
// makes them the owner, so the refusal is the member kind's. On a free key a restricted member and
// a login nobody has signed in with get one answer, 400 ASSIGNEE_NOT_ALLOWED with one message that
// names neither, and on a taken key a full member, a restricted one and that login get one 409
// PROJECT_EXISTS.
func TestACreateMakesNoRestrictedMemberAProjectsOwner(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	const stranger = "stranger@example.com"
	for _, create := range []struct{ version, refused, unknown, kept string }{
		{"/api/v1", "NEWONE", "UNKNOWNONE", "KEPTONE"},
		{"/api/v2", "NEWTWO", "UNKNOWNTWO", "KEPTTWO"},
	} {
		send := func(key, assignee string) *httptest.ResponseRecorder {
			return f.Send(t, http.MethodPost, create.version+"/projects",
				map[string]any{"key": key, "name": key, "default_assignee": assignee}, apitest.AccessFull)
		}
		restricted := send(create.refused, apitest.AccessRestricted)
		unknown := send(create.unknown, stranger)
		apitest.WantAccess(t, create.version+" a create naming a restricted default", restricted, http.StatusBadRequest, apicode.AssigneeNotAllowed)
		apitest.WantAccess(t, create.version+" a create naming a login nobody signed in with", unknown, http.StatusBadRequest, apicode.AssigneeNotAllowed)
		if answer, other := apitest.GateRefusalOf(restricted), apitest.GateRefusalOf(unknown); restricted.Code != unknown.Code || answer != other {
			t.Errorf("%s: a restricted default answers %d %+v and an unknown one %d %+v, want one answer", create.version,
				restricted.Code, answer, unknown.Code, other)
		}
		for _, login := range []string{apitest.AccessRestricted, stranger} {
			if body := restricted.Body.String() + unknown.Body.String(); strings.Contains(body, login) {
				t.Errorf("%s: a refused create names %s: %s", create.version, login, body)
			}
		}
		for _, key := range []string{create.refused, create.unknown} {
			var written int
			if err := f.Database.Pool.QueryRow(context.Background(), `
				select (select count(*) from projects where key = $1) + (select count(*) from events where project_key = $1)
			`, key).Scan(&written); err != nil {
				t.Fatalf("read what the refused create of %s wrote: %v", key, err)
			}
			if written != 0 {
				t.Errorf("%s: the refused create of %s left %d rows of projects and events, want none", create.version, key, written)
			}
		}
		apitest.WantAccess(t, create.version+" the restricted member reads the refused project", f.Send(t, http.MethodGet,
			"/api/v2/projects/"+create.refused+"/access", nil, apitest.AccessRestricted), http.StatusNotFound, apicode.Code{})

		apitest.WantAccess(t, create.version+" a create naming a full member", send(create.kept, apitest.AccessOwner), http.StatusCreated, apicode.Code{})
		var owner string
		if err := f.Database.Pool.QueryRow(context.Background(), `select coalesce(owner, '') from projects where key = $1`, create.kept).Scan(&owner); err != nil ||
			owner != apitest.AccessOwner {
			t.Errorf("%s: %s's owner reads %q (%v), want %s", create.version, create.kept, owner, err, apitest.AccessOwner)
		}

		taken := map[string]*httptest.ResponseRecorder{}
		for _, assignee := range []string{apitest.AccessOwner, apitest.AccessRestricted, stranger} {
			taken[assignee] = send(create.kept, assignee)
			apitest.WantAccess(t, create.version+" a create of a taken key naming "+assignee, taken[assignee], http.StatusConflict, apicode.ProjectExists)
		}
		for _, assignee := range []string{apitest.AccessRestricted, stranger} {
			if answer, full := apitest.GateRefusalOf(taken[assignee]), apitest.GateRefusalOf(taken[apitest.AccessOwner]); taken[assignee].Code != taken[apitest.AccessOwner].Code || answer != full {
				t.Errorf("%s: a taken key naming %s answers %d %+v and naming a full member %d %+v, want one answer", create.version,
					assignee, taken[assignee].Code, answer, taken[apitest.AccessOwner].Code, full)
			}
		}
	}
}

// No release before E6b makes a project private: the route refuses the switch to the owner's and
// an administrator's sign-in alike, at both versions, and leaves the project's visibility, access
// record and event log as they were. A switch to public of a project already private (seeded at
// the store) stands. E6b lifts the refusal, and its test of a successful switch comes with it.
func TestTheSwitchToPrivateIsNotYetAvailable(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "SECRET")
	record := func(key string) model.ProjectAccess {
		t.Helper()
		read, err := access.ReadProject(context.Background(), f.Database.Pool, key, access.VisibilityArgument(*model.ServerViewer))
		if err != nil {
			t.Fatalf("read %s's access record: %v", key, err)
		}
		return read
	}
	events := func() int {
		t.Helper()
		var count int
		if err := f.Database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&count); err != nil {
			t.Fatalf("count the events: %v", err)
		}
		return count
	}
	before, eventsBefore := record("SECRET"), events()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, login := range []string{apitest.AccessOwner, apitest.AccessAdmin} {
			apitest.WantAccess(t, version+" "+login+" switches SECRET private", f.Send(t, http.MethodPut, version+"/projects/SECRET/access",
				map[string]any{"visibility": model.ProjectPrivate}, login), http.StatusConflict, apicode.PrivateSwitchUnavailable)
		}
	}
	apitest.WantAccess(t, "a switch to private beside a new owner", f.Send(t, http.MethodPut, "/api/v2/projects/SECRET/access",
		map[string]any{"visibility": model.ProjectPrivate, "owner": apitest.AccessFull}, apitest.AccessOwner), http.StatusConflict, apicode.PrivateSwitchUnavailable)
	if after := record("SECRET"); !reflect.DeepEqual(after, before) || after.Visibility != model.ProjectPublic {
		t.Errorf("SECRET's access record after the refused switches = %+v, want it unchanged, public: %+v", after, before)
	}
	if after := events(); after != eventsBefore {
		t.Errorf("the refused switches moved the event log from %d events to %d", eventsBefore, after)
	}
	f.Project(t, "CLOSED")
	f.MakePrivate(t, "CLOSED")
	apitest.WantAccess(t, "the owner switches CLOSED, already private, public", f.Send(t, http.MethodPut, "/api/v2/projects/CLOSED/access",
		map[string]any{"visibility": model.ProjectPublic}, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	if after := record("CLOSED"); after.Visibility != model.ProjectPublic {
		t.Errorf("CLOSED after its switch to public reads %+v, want public", after)
	}
}

// A private project's list, which its owner writes, decides which full member reads it: one it
// does not name reads none of it and is answered as for a key no project holds, and one it names
// reads it until taken off. The project is made private at the store, as E6b's switch will.
func TestTheOwnersListDecidesWhoReadsAPrivateProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	issue := f.Project(t, "SECRET")
	f.MakePrivate(t, "SECRET")
	readIssue := func() int { return f.Send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, apitest.AccessFull).Code }
	if code := readIssue(); code != http.StatusNotFound {
		t.Errorf("a full member's read of the private project's issue: %d, want 404", code)
	}
	hidden := f.Send(t, http.MethodGet, "/api/v2/projects/SECRET/access", nil, apitest.AccessFull)
	missing := f.Send(t, http.MethodGet, "/api/v2/projects/NOPE/access", nil, apitest.AccessFull)
	if hidden.Code != http.StatusNotFound || apitest.GateRefusalOf(hidden) != (apitest.RefusalAnswer{
		Code: apitest.GateRefusalOf(missing).Code, Error: strings.ReplaceAll(apitest.GateRefusalOf(missing).Error, "NOPE", "SECRET"),
	}) {
		t.Errorf("a full member's read of SECRET's access: %d %s; of a key no project holds: %d %s; want one 404",
			hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
	apitest.WantAccess(t, "a full member's write of SECRET's access, answered as a key no project holds", f.Send(t, http.MethodPut,
		"/api/v2/projects/SECRET/access", map[string]any{"visibility": model.ProjectPublic}, apitest.AccessFull),
		http.StatusNotFound, apicode.ProjectNotFound)
	apitest.WantAccess(t, "the owner lists the full member", f.Send(t, http.MethodPut, "/api/v2/projects/SECRET/access/persons/"+apitest.AccessFull,
		nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	if code := readIssue(); code != http.StatusOK {
		t.Errorf("a listed full member's read of the private project's issue: %d, want 200", code)
	}
	apitest.WantAccess(t, "the owner takes the full member off", f.Send(t, http.MethodDelete, "/api/v2/projects/SECRET/access/persons/"+apitest.AccessFull,
		nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	if code := readIssue(); code != http.StatusNotFound {
		t.Errorf("a full member taken off the list reads the private project's issue: %d, want 404", code)
	}
	if changers := f.AccessChangers(t, "SECRET"); len(changers) < 3 || !slices.Equal(changers[len(changers)-3:], []string{apitest.AccessOwner, apitest.AccessOwner, apitest.AccessOwner}) {
		t.Errorf("SECRET's access changes name %v, want the owner's three last", changers)
	}
}

// An administrator not on a private project's list reads and writes its access record, and still
// reads none of its content; each write is recorded as theirs.
func TestAnAdminReachesEveryProjectsAccessRecordAndNoneOfItsContent(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	issue := f.Project(t, "HIDDEN")
	public := f.Send(t, http.MethodGet, "/api/v2/projects/HIDDEN/access", nil, apitest.AccessAdmin)
	apitest.WantAccess(t, "the administrator reads HIDDEN's access while it is public", public, http.StatusOK, apicode.Code{})
	f.MakePrivate(t, "HIDDEN")
	read := f.Send(t, http.MethodGet, "/api/v2/projects/HIDDEN/access", nil, apitest.AccessAdmin)
	apitest.WantAccess(t, "the administrator reads HIDDEN's access", read, http.StatusOK, apicode.Code{})
	if want := strings.Replace(public.Body.String(), `"visibility":"public"`, `"visibility":"private"`, 1); read.Body.String() != want {
		t.Errorf("the administrator read %s, want %s: what they read while HIDDEN was public, now private", read.Body, want)
	}
	if record := apitest.DecodeBody[model.ProjectAccess](t, read); record.Owner != apitest.AccessOwner || record.Visibility != model.ProjectPrivate {
		t.Errorf("the administrator read %+v, want HIDDEN private and owned by %s", record, apitest.AccessOwner)
	}
	apitest.WantAccess(t, "the administrator reads HIDDEN's issue", f.Send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, apitest.AccessAdmin),
		http.StatusNotFound, apicode.Code{})

	const person = "/access/persons/" + apitest.AccessRestricted
	for _, sent := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/access", nil}, {http.MethodPut, "/access", map[string]any{"visibility": model.ProjectPublic}},
		{http.MethodPut, person, nil}, {http.MethodDelete, person, nil},
	} {
		hidden := f.Send(t, sent.method, "/api/v2/projects/HIDDEN"+sent.path, sent.body, apitest.AccessFull)
		missing := f.Send(t, sent.method, "/api/v2/projects/NOPE"+sent.path, sent.body, apitest.AccessFull)
		apitest.WantAccess(t, "a full member sends "+sent.method+" "+sent.path+" of HIDDEN", hidden, http.StatusNotFound, apicode.ProjectNotFound)
		if want := strings.ReplaceAll(missing.Body.String(), "NOPE", "HIDDEN"); hidden.Code != missing.Code || hidden.Body.String() != want {
			t.Errorf("a full member's %s %s of HIDDEN: %d %s; of a key no project holds: %d %s", sent.method, sent.path, hidden.Code, hidden.Body, missing.Code, want)
		}
	}
	for _, write := range []struct {
		method string
		people []string
	}{
		{http.MethodPut, []string{apitest.AccessRestricted}},
		{http.MethodDelete, []string{}},
	} {
		written := f.Send(t, write.method, "/api/v2/projects/HIDDEN"+person, nil, apitest.AccessAdmin)
		apitest.WantAccess(t, "the administrator sends "+write.method+" of a person on HIDDEN's list", written, http.StatusOK, apicode.Code{})
		if record := apitest.DecodeBody[model.ProjectAccess](t, written); !slices.Equal(record.People, write.people) {
			t.Errorf("the administrator's %s left the people %v on HIDDEN's list, want %v", write.method, record.People, write.people)
		}
	}

	given := f.Send(t, http.MethodPut, "/api/v2/projects/HIDDEN/access", map[string]any{"owner": apitest.AccessFull}, apitest.AccessAdmin)
	apitest.WantAccess(t, "the administrator gives HIDDEN to the full member", given, http.StatusOK, apicode.Code{})
	if record := apitest.DecodeBody[model.ProjectAccess](t, given); record.Owner != apitest.AccessFull {
		t.Errorf("the transfer answered %+v, want HIDDEN owned by %s", record, apitest.AccessFull)
	}
	if changers := f.AccessChangers(t, "HIDDEN"); len(changers) == 0 || changers[len(changers)-1] != apitest.AccessAdmin {
		t.Errorf("HIDDEN's access changes name %v, want the administrator's last", changers)
	}
	apitest.WantAccess(t, "the administrator reads HIDDEN's issue after the transfer", f.Send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, apitest.AccessAdmin),
		http.StatusNotFound, apicode.Code{})
}

// An administrator's agent credential is held to its own list of projects, as an owner's is: a
// token that does not list the private project neither reads nor writes its access record, and no
// token of theirs reaches the member routes. Their own sign-in, which lists no project, keeps both.
func TestAnAdminsTokenIsHeldToItsProjects(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "SEEN")
	f.Project(t, "INFRA")
	apitest.WantAccess(t, "the owner lists the administrator on SEEN", f.Send(t, http.MethodPut,
		"/api/v2/projects/SEEN/access/persons/"+apitest.AccessAdmin, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	f.MakePrivate(t, "SEEN")
	mint := func(projects []string) string {
		body := map[string]any{"name": "the administrator's", "scopes": []string{model.ScopePerson, model.ScopeApprove}}
		if projects != nil {
			body["projects"] = projects
		}
		minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", body, apitest.AccessAdmin)
		apitest.WantAccess(t, "the administrator mints a token", minted, http.StatusCreated, apicode.Code{})
		return apitest.DecodeBody[struct {
			Token string `json:"token"`
		}](t, minted).Token
	}
	for name, token := range map[string]string{"a token listing nothing": mint(nil), "a token listing INFRA alone": mint([]string{"INFRA"})} {
		read := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/SEEN/access", nil, token)
		missing := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/projects/NOPE/access", nil, token)
		if read.Code != http.StatusNotFound || apitest.GateRefusalOf(read) != (apitest.RefusalAnswer{
			Code: apitest.GateRefusalOf(missing).Code, Error: strings.ReplaceAll(apitest.GateRefusalOf(missing).Error, "NOPE", "SEEN"),
		}) {
			t.Errorf("%s reads SEEN's access: %d %s; a key no project holds: %d %s; want one 404",
				name, read.Code, read.Body.String(), missing.Code, missing.Body.String())
		}
		apitest.WantAccess(t, name+" writes SEEN's access", apitest.AgentRequest(t, f.Handler, http.MethodPut, "/api/v2/projects/SEEN/access",
			map[string]any{"owner": apitest.AccessAdmin}, token), http.StatusNotFound, apicode.ProjectNotFound)
		apitest.WantAccess(t, name+" lists the members", apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/members", nil, token),
			http.StatusForbidden, apicode.AdminRequired)
		apitest.WantAccess(t, name+" marks a member", apitest.AgentRequest(t, f.Handler, http.MethodPut, "/api/v2/members/"+apitest.AccessFull,
			map[string]any{"member_kind": "full"}, token), http.StatusForbidden, apicode.AdminRequired)
	}
	listed := mint([]string{"SEEN"})
	apitest.WantAccess(t, "a token listing SEEN reads its access", apitest.AgentRequest(t, f.Handler, http.MethodGet,
		"/api/v2/projects/SEEN/access", nil, listed), http.StatusOK, apicode.Code{})
	apitest.WantAccess(t, "a token listing SEEN lists the members", apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/members", nil, listed),
		http.StatusForbidden, apicode.AdminRequired)
	apitest.WantAccess(t, "the administrator's sign-in reads SEEN's access", f.Send(t, http.MethodGet, "/api/v2/projects/SEEN/access", nil, apitest.AccessAdmin),
		http.StatusOK, apicode.Code{})
	apitest.WantAccess(t, "the administrator's sign-in lists the members", f.Send(t, http.MethodGet, "/api/v2/members", nil, apitest.AccessAdmin),
		http.StatusOK, apicode.Code{})
}

// No project-scoped token changes a project's access, and a token that acts for its person changes
// it only as that person may. The gate leaves a project-scoped token's write of a project's row to
// the project check (holdToSight), but such a token never reaches the access routes' own check:
// the access writes need both person and approve (v2SettlesScope), and the broker's token scoped
// to one project holds neither (brokerTokenActor), so each such token is refused 403
// OAUTH_SCOPE_REQUIRED whoever it acts for, the owner and an administrator included. A confirmed
// box sign-in, of the project scope person, holds both and names no one project, so the gate runs
// for it as for any caller and mayChangeAccess judges it: with a list naming VLX, a full member who
// neither owns VLX nor administers is refused 403 PROJECT_OWNER_REQUIRED where the owner's token
// writes; an administrator's token writes VLX and is refused on OTHER, a public project its list
// does not name, where the administrator's own sign-in writes OTHER.
// Controls: give a token of the project scope named the person and approve scopes in
// brokerTokenActor, and the first subtest fails; drop the owner comparison from mayChangeAccess,
// and the second fails; let adminReaches ignore the credential's list, and the third fails.
func TestAProjectScopedTokenChangesNoAccess(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	f := testserver.AccessFixture{Handler: rig.Handler, Database: rig.Database, Deps: rig.Deps}
	for email, kind := range map[string]string{apitest.AccessOwner: "full", apitest.AccessAdmin: "full", apitest.AccessFull: "full"} {
		testserver.SeedMember(t, f.Database, f.Deps, email, kind, "")
	}
	f.Project(t, "VLX")
	f.Project(t, "OTHER")
	caller := testserver.NewBrokerCaller(t)
	token := func(person string, named bool) string {
		kind, answer := "box sign-in", apitest.SignInApproveAnswer(caller.Jkt)
		if named {
			kind, answer = "token scoped to VLX", apitest.LiveNamedToken(caller.Jkt)
		}
		name := person + "'s " + kind
		answer.Person, answer.Session, answer.Projects = person, "ses_vlx_"+strings.ReplaceAll(kind, " ", "_")+"_"+strings.SplitN(person, "@", 2)[0], []string{"VLX"}
		rig.Broker.Says(name, answer)
		return name
	}
	public := map[string]any{"visibility": model.ProjectPublic}
	visibility := func(version, key, token string) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodPut, version+"/projects/"+key+"/access", token, public))
	}
	listing := func(version, key, token string) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodPut, version+"/projects/"+key+"/access/persons/"+apitest.AccessFull, token, nil))
	}
	versions := []string{"/api/v1", "/api/v2"}

	t.Run("a token scoped to VLX, whoever it acts for", func(t *testing.T) {
		for _, person := range []string{apitest.AccessFull, apitest.AccessOwner, apitest.AccessAdmin} {
			named := token(person, true)
			for _, version := range versions {
				for _, key := range []string{"VLX", "OTHER"} {
					apitest.WantAccess(t, version+" "+named+" sets "+key+"'s visibility", visibility(version, key, named),
						http.StatusForbidden, apicode.OAuthScopeRequired)
					apitest.WantAccess(t, version+" "+named+" lists a person on "+key, listing(version, key, named),
						http.StatusForbidden, apicode.OAuthScopeRequired)
				}
			}
		}
	})

	t.Run("a box sign-in of a person who neither owns VLX nor administers", func(t *testing.T) {
		full, owner := token(apitest.AccessFull, false), token(apitest.AccessOwner, false)
		for _, version := range versions {
			apitest.WantAccess(t, version+" the full member's token sets VLX's visibility", visibility(version, "VLX", full),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			apitest.WantAccess(t, version+" the full member's token lists a person on VLX", listing(version, "VLX", full),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			apitest.WantAccess(t, version+" the owner's token sets VLX's visibility", visibility(version, "VLX", owner), http.StatusOK, apicode.Code{})
		}
	})

	t.Run("an administrator's box sign-in", func(t *testing.T) {
		admin := token(apitest.AccessAdmin, false)
		for _, version := range versions {
			apitest.WantAccess(t, version+" the administrator's token sets VLX's visibility", visibility(version, "VLX", admin), http.StatusOK, apicode.Code{})
			apitest.WantAccess(t, version+" the administrator's token sets OTHER's visibility", visibility(version, "OTHER", admin),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			apitest.WantAccess(t, version+" the administrator's token lists a person on OTHER", listing(version, "OTHER", admin),
				http.StatusForbidden, apicode.ProjectOwnerRequired)
			apitest.WantAccess(t, version+" the administrator's sign-in sets OTHER's visibility", f.Send(t, http.MethodPut,
				version+"/projects/OTHER/access", public, apitest.AccessAdmin), http.StatusOK, apicode.Code{})
		}
	})
}

// A restricted member's broker token that names one project is held to it where a write judges
// other issues by that one project: a status change's cascade, and the children a 409
// FOREIGN_CHILD_OPEN lists. The member is listed on BRK and on OTHER, both public, and its token
// names BRK alone. Two things hold it there, each alone enough: the credential those checks build
// is restricted (api's listedCredential sets Restricted from the viewer's member kind, so its list
// narrows every project), and Resolve narrows a restricted member's viewer to its credential's
// list, which both places read beside the credential (the cascade's left-out rule, seenByViewer).
// So:
//   - include_children into work over a child in OTHER: the parent moves, the child stays in
//     triage under it, and the answer names it in no entry of changed;
//   - an acceptance write over an open child in OTHER: 409 FOREIGN_CHILD_OPEN listing no child, and
//     nothing written.
//
// A full member's token naming BRK moves the child and lists it, as a full member's list narrows
// the private projects alone. Control: run 50034036835 dropped the viewer from the cascade's
// left-out rule and let seenByViewer keep every item, on a base whose credential was not yet
// restricted, and both restricted subtests failed. Since listedCredential, a control has to break
// both the viewer's rule and the credential's Restricted for this test to fail.
func TestARestrictedMembersTokenIsHeldToItsProjectInACascadeAndAnOpenChildRefusal(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
	const other = apitest.PrivateTestProject
	token := func(person, session string) string {
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Person, answer.Session, answer.Projects = person, session, []string{apitest.BrokerTestProject}
		name := person + "'s token naming " + apitest.BrokerTestProject
		rig.Broker.Says(name, answer)
		return name
	}
	type family struct{ parent, child, title string }
	newFamily := func(title string) family {
		parent := rig.Issue(t, apitest.BrokerTestProject, title+", the parent", nil)
		childTitle := title + ", the child in " + other
		return family{parent: parent, child: rig.Issue(t, other, childTitle, map[string]any{"parent": parent}), title: childTitle}
	}
	pickedUp, pickedUpByFull := newFamily("Picked up by the restricted member"), newFamily("Picked up by the full member")
	accepted := newFamily("Accepted over an open child")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", other)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessFull, "full", "")
	restricted, full := token(apitest.AccessRestricted, "ses_restricted_brk"), token(apitest.AccessFull, "ses_full_brk")
	checker := testserver.RuleRig{Database: rig.Database}

	t.Run("include_children into work over a child in the other project", func(t *testing.T) {
		body := map[string]any{"status": "todo", "include_children": true}
		moved := rig.Send(t, restricted, http.MethodPost, "/api/v1/issues/"+pickedUp.parent+"/status-change", body)
		apitest.RequireTaken(t, "the restricted member's status change", moved, http.StatusOK)
		if slices.Contains(apitest.CascadeChanged(t, moved.Body.String()), pickedUp.child) {
			t.Errorf("the restricted member's status change names %s in changed: %s", pickedUp.child, moved.Body.String())
		}
		if strings.Contains(moved.Body.String(), pickedUp.title) {
			t.Errorf("the restricted member's status change holds the child's title: %s", moved.Body.String())
		}
		checker.RequireIssue(t, pickedUp.parent, "todo", "")
		checker.RequireIssue(t, pickedUp.child, model.IssueStatusTriage, pickedUp.parent)
		apitest.RequireTaken(t, "the full member's status change",
			rig.Send(t, full, http.MethodPost, "/api/v1/issues/"+pickedUpByFull.parent+"/status-change", body), http.StatusOK)
		checker.RequireIssue(t, pickedUpByFull.child, "todo", pickedUpByFull.parent)
	})

	t.Run("an acceptance write over an open child in the other project", func(t *testing.T) {
		body := map[string]any{"status": "done", "refuse_open_foreign_children": true}
		for _, write := range []struct {
			name, token string
			want        []string
		}{
			{"the restricted member's token", restricted, []string{}},
			{"the full member's token", full, []string{accepted.child + " " + other + " " + model.IssueStatusTriage}},
		} {
			before := rig.Written(t, accepted.parent, accepted.child)
			response := rig.Send(t, write.token, http.MethodPatch, "/api/v1/issues/"+accepted.parent, body)
			if after := rig.Written(t, accepted.parent, accepted.child); after != before {
				t.Errorf("%s's refused write changed %s to %s, want nothing written", write.name, before, after)
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("%s: status=%d body=%s, want 409 FOREIGN_CHILD_OPEN", write.name, response.Code, response.Body.String())
			}
			refusal := apitest.DecodeBody[apitest.ForeignChildOpenAnswer](t, response)
			got := []string{}
			for _, issue := range refusal.Issues {
				got = append(got, issue.Key+" "+issue.Project+" "+issue.Status)
			}
			if refusal.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(got, write.want) {
				t.Errorf("%s's refusal lists %v, want FOREIGN_CHILD_OPEN listing %v: %s", write.name, got, write.want, response.Body.String())
			}
			if len(write.want) == 0 && (strings.Contains(response.Body.String(), accepted.child) || strings.Contains(response.Body.String(), accepted.title)) {
				t.Errorf("%s's refusal names the child %s: %s", write.name, accepted.child, response.Body.String())
			}
		}
	})
}

// No release before E6b makes a person a restricted member: the route refuses the kind restricted
// to the administrator at both versions, before it writes, so the person's kind, the machine-login
// revocations and the event log stay as they were. That holds for a person who owns a project too,
// whose 409 MEMBER_OWNS comes back with E6b. Making a person full stands. E6b lifts the refusal,
// and its test of an administrator making a person restricted comes with it.
func TestMakingARestrictedMemberIsNotYetAvailable(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	f.Project(t, "OPEN")
	count := func(what, query string) int {
		t.Helper()
		var n int
		if err := f.Database.Pool.QueryRow(context.Background(), query).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", what, err)
		}
		return n
	}
	events := func() int { return count("the events", `select count(*) from events`) }
	revocations := func() int {
		return count("the machine-login revocations", `select count(*) from machine_login_revocations`)
	}
	kindOf := func(email string) model.MemberKind {
		t.Helper()
		kind, err := access.MemberKind(context.Background(), f.Database.Pool, email)
		if err != nil {
			t.Fatalf("read %s's member kind: %v", email, err)
		}
		return kind
	}
	eventsBefore, revocationsBefore := events(), revocations()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, email := range []string{apitest.AccessFull, apitest.AccessOwner} {
			apitest.WantAccess(t, version+" the administrator makes "+email+" restricted", f.Send(t, http.MethodPut, version+"/members/"+email,
				map[string]any{"member_kind": "restricted"}, apitest.AccessAdmin), http.StatusConflict, apicode.RestrictedMemberUnavailable)
			if kind := kindOf(email); kind != model.MemberFull {
				t.Errorf("%s after the refused %s write reads %q, want full", email, version, kind)
			}
		}
	}
	if after := events(); after != eventsBefore {
		t.Errorf("the refused writes moved the event log from %d events to %d", eventsBefore, after)
	}
	if after := revocations(); after != revocationsBefore {
		t.Errorf("the refused writes moved the machine-login revocations from %d to %d", revocationsBefore, after)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		apitest.WantAccess(t, version+" the administrator makes the restricted member full", f.Send(t, http.MethodPut, version+"/members/"+apitest.AccessRestricted,
			map[string]any{"member_kind": "full"}, apitest.AccessAdmin), http.StatusOK, apicode.Code{})
		if kind := kindOf(apitest.AccessRestricted); kind != model.MemberFull {
			t.Errorf("%s after the %s write making them full reads %q, want full", apitest.AccessRestricted, version, kind)
		}
	}
}

func TestMeAnswersWhetherTheCallerCanManageMembers(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	wantAdmin := func(caller string, response *httptest.ResponseRecorder, admin bool) {
		t.Helper()
		apitest.WantAccess(t, caller, response, http.StatusOK, apicode.Code{})
		answer := apitest.DecodeBody[struct {
			Admin *bool `json:"admin"`
		}](t, response)
		if answer.Admin == nil || *answer.Admin != admin {
			t.Errorf("/me for %s: %s, want admin=%t", caller, response.Body.String(), admin)
		}
	}
	for _, tc := range []struct {
		login string
		admin bool
	}{
		{apitest.AccessAdmin, true},
		{apitest.AccessFull, false},
		{apitest.AccessRestricted, false},
	} {
		wantAdmin(tc.login, f.Send(t, http.MethodGet, "/api/v2/me", nil, tc.login), tc.admin)
	}
	minted := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "administrator's token", "scopes": []string{model.ScopePerson}}, apitest.AccessAdmin)
	apitest.WantAccess(t, "mint the administrator's token", minted, http.StatusCreated, apicode.Code{})
	token := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	wantAdmin("administrator's token", apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/me", nil, token), false)
	apitest.WantAccess(t, "administrator's token cannot list members",
		apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/members", nil, token), http.StatusForbidden, apicode.AdminRequired)
}

// An administrator lists a restricted member, made restricted at the store as E6b's route will
// (makeRestricted), and makes them full again; nobody else may mark or list the members.
func TestAnAdminListsARestrictedMemberAndMakesThemFull(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	issue := f.Project(t, "OPEN")
	mark := func(login, email, kind string) *httptest.ResponseRecorder {
		return f.Send(t, http.MethodPut, "/api/v2/members/"+email, map[string]any{"member_kind": kind}, login)
	}
	readIssue := func() int { return f.Send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, apitest.AccessFull).Code }
	apitest.WantAccess(t, "a full member marks another", mark(apitest.AccessOwner, apitest.AccessFull, "restricted"), http.StatusForbidden, apicode.AdminRequired)
	f.MakeRestricted(t, apitest.AccessFull)
	kindOf := func(target string) string {
		return apitest.DecodeBody[struct {
			MemberKind string `json:"member_kind"`
		}](t, f.Send(t, http.MethodGet, target, nil, apitest.AccessFull)).MemberKind
	}
	for _, target := range []string{"/api/v1/whoami", "/api/v2/me"} {
		if kind := kindOf(target); kind != "restricted" {
			t.Errorf("%s answers member_kind %q for the person made restricted, want restricted", target, kind)
		}
	}
	if code := readIssue(); code != http.StatusNotFound {
		t.Errorf("the restricted member's read of a public project that does not list them: %d, want 404", code)
	}
	var owed bool
	if err := f.Database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from machine_login_revocations where email = $1 and done_at is null)`, apitest.AccessFull).Scan(&owed); err != nil || !owed {
		t.Errorf("a revocation of the restricted member's machine logins is owed=%t (%v), want owed: they lost OPEN", owed, err)
	}
	listed := f.Send(t, http.MethodGet, "/api/v2/members", nil, apitest.AccessAdmin)
	apitest.WantAccess(t, "the administrator lists the members", listed, http.StatusOK, apicode.Code{})
	if members := apitest.DecodeBody[core.PageForTest[model.Member]](t, listed); !slices.Contains(members.Items, model.Member{Email: apitest.AccessFull, MemberKind: "restricted"}) {
		t.Errorf("the members list %+v, want %s restricted among them", members.Items, apitest.AccessFull)
	}
	apitest.WantAccess(t, "a full member lists the members", f.Send(t, http.MethodGet, "/api/v2/members", nil, apitest.AccessOwner),
		http.StatusForbidden, apicode.AdminRequired)

	apitest.WantAccess(t, "the administrator makes them full again", mark(apitest.AccessAdmin, apitest.AccessFull, "full"), http.StatusOK, apicode.Code{})
	if code := readIssue(); code != http.StatusOK {
		t.Errorf("the full member's read of the public project again: %d, want 200", code)
	}
	if kind := kindOf("/api/v1/whoami"); kind != "full" {
		t.Errorf("whoami answers member_kind %q for the person made full again, want full", kind)
	}
	apitest.WantAccess(t, "a person nobody signed in as", mark(apitest.AccessAdmin, "nobody@example.com", "full"), http.StatusNotFound, apicode.MemberNotFound)
}

// A restricted member's token lists the projects it reads, each one they see, and reads one of them
// once it turns private; a full member's token that does not list it does not.
func TestALimitedMembersTokenListsItsProjects(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	issue := f.Project(t, "SEEN")
	f.Project(t, "OTHER")
	apitest.WantAccess(t, "the owner lists the restricted member on SEEN", f.Send(t, http.MethodPut,
		"/api/v2/projects/SEEN/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})

	mint := func(login string, projects []string, scopes ...string) *httptest.ResponseRecorder {
		body := map[string]any{"name": fmt.Sprintf("a token of %d projects", len(projects)), "scopes": scopes}
		if projects != nil {
			body["projects"] = projects
		}
		return f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens", body, login)
	}
	apitest.WantAccess(t, "a restricted member's token listing nothing", mint(apitest.AccessRestricted, nil, model.ScopePerson),
		http.StatusBadRequest, apicode.ProjectsRequired)

	apitest.WantAccess(t, "a restricted member's token listing a project they do not see", mint(apitest.AccessRestricted, []string{"OTHER"}, model.ScopePerson),
		http.StatusBadRequest, apicode.TokenProjectsInput)

	apitest.WantAccess(t, "a read-only token listing a project", mint(apitest.AccessRestricted, []string{"SEEN"}, model.ScopeRead),
		http.StatusBadRequest, apicode.TokenProjectsInput)

	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf("P%d", i)
		if created := f.Send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": many[i], "name": many[i]}, apitest.AccessFull); created.Code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", many[i], created.Code, created.Body.String())
		}
	}
	apitest.WantAccess(t, "a token listing 16 projects", mint(apitest.AccessFull, many[:16], model.ScopePerson), http.StatusCreated, apicode.Code{})
	apitest.WantAccess(t, "a token listing 17 projects", mint(apitest.AccessFull, many, model.ScopePerson), http.StatusBadRequest, apicode.TokenProjectsInput)
	minted := mint(apitest.AccessRestricted, []string{"SEEN", "SEEN"}, model.ScopePerson)
	apitest.WantAccess(t, "a restricted member's token listing SEEN", minted, http.StatusCreated, apicode.Code{})
	token := apitest.DecodeBody[struct {
		Token    string   `json:"token"`
		Projects []string `json:"projects"`
	}](t, minted)
	if !slices.Equal(token.Projects, []string{"SEEN"}) {
		t.Errorf("the token lists %v, want [SEEN] once", token.Projects)
	}
	unlisted := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, mint(apitest.AccessFull, nil, model.ScopePerson)).Token
	f.MakePrivate(t, "SEEN")
	if read := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/issues/"+issue, nil, token.Token); read.Code != http.StatusOK {
		t.Errorf("the restricted member's token reads SEEN's issue once SEEN is private: %d %.300s, want 200", read.Code, read.Body.String())
	}
	if read := apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v2/issues/"+issue, nil, unlisted); read.Code != http.StatusNotFound {
		t.Errorf("a full member's token that lists no project reads SEEN's issue once SEEN is private: %d, want 404", read.Code)
	}
	apitest.WantAccess(t, "a full member's token listing private SEEN they are not listed on", mint(apitest.AccessFull, []string{"SEEN"}, model.ScopePerson),
		http.StatusBadRequest, apicode.TokenProjectsInput)

	tokens := apitest.DecodeBody[core.PageForTest[model.AgentToken]](t, f.Send(t, http.MethodGet, "/api/v2/me/agent-tokens", nil, apitest.AccessRestricted))
	if len(tokens.Items) != 1 || !slices.Equal(tokens.Items[0].Projects, []string{"SEEN"}) {
		t.Errorf("the restricted member's tokens list %+v, want one listing SEEN", tokens.Items)
	}
}

// The access answers the secrets broker reads answer a verified service-account token whose
// subject and issuer an entry of DISPATCH_ACCESS_ACCOUNTS names, at both versions, of a private
// project it does not see too, and refuse every other caller: as for a key no project holds where
// it does not see PRIV, 403 ACCESS_ACCOUNT_REQUIRED where it does, and, for another workload's
// service-account token, 401 UNAUTHORIZED, a bearer Dispatch does not know while the setting names
// an entry (servesServiceToken). On a server whose settings list no entry, a token of the one bare
// issuer is a caller on every route, and the answers' caller rule (callerKindFacts.services) refuses
// it 403 ACCESS_ACCOUNT_REQUIRED, the account's own subject included.
func TestTheAccessAnswersAdmitOnlyTheAccessAccounts(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t), AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}}})
	f.Project(t, "PRIV")
	apitest.WantAccess(t, "the owner lists the restricted member on PRIV", f.Send(t, http.MethodPut,
		"/api/v2/projects/PRIV/access/persons/"+apitest.AccessRestricted, nil, apitest.AccessOwner), http.StatusOK, apicode.Code{})

	f.MakePrivate(t, "PRIV")
	undeclared := store.WithOwnerRules(t.Context(), "GET /api/v2/access/person", api.EveryRouteOwnerRulesForTest)
	if _, err := access.Answer(undeclared, f.Deps.Store.Pool, "PRIV", apitest.AccessRestricted); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("membership answer without its route's owner rule: %v, want ErrOwnerRuleNotDeclared", err)
	}
	account := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	owners := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the owner's", "scopes": []string{model.ScopePerson}, "projects": []string{"PRIV"}}, apitest.AccessOwner)
	apitest.WantAccess(t, "the owner mints a token listing PRIV", owners, http.StatusCreated, apicode.Code{})
	fulls := f.Send(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "the full member's", "scopes": []string{model.ScopePerson}}, apitest.AccessFull)
	apitest.WantAccess(t, "a full member PRIV does not list mints a token", fulls, http.StatusCreated, apicode.Code{})
	type refusal struct {
		status int
		code   apicode.Code
	}
	tokenOf := func(response *httptest.ResponseRecorder) string {
		return apitest.DecodeBody[struct {
			Token string `json:"token"`
		}](t, response).Token
	}
	refused := map[string]struct {
		token              string
		membership, person refusal
	}{
		"another workload's token": {issuer.Mint(t, issuer.Signing, issuer.Claims("system:serviceaccount:legion:another-workload", apitest.ServiceTokenAudience)),
			refusal{http.StatusUnauthorized, apicode.Unauthorized}, refusal{http.StatusUnauthorized, apicode.Unauthorized}},
		"the owner's personal token": {tokenOf(owners),
			refusal{http.StatusForbidden, apicode.AccessAccountRequired}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
		"a full member's personal token, which does not see PRIV": {tokenOf(fulls),
			refusal{http.StatusNotFound, apicode.ProjectNotFound}, refusal{http.StatusForbidden, apicode.AccessAccountRequired}},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer := func(person string) model.AccessAnswer {
			response := apitest.AgentRequest(t, f.Handler, http.MethodGet, version+"/projects/PRIV/membership?person="+person, nil, account)
			apitest.WantAccess(t, version+" PRIV's answer for "+person, response, http.StatusOK, apicode.Code{})
			return apitest.DecodeBody[model.AccessAnswer](t, response)
		}
		if got := answer(apitest.AccessRestricted); !got.Visible || got.MemberKind != "restricted" || got.Visibility != model.ProjectPrivate || got.Owner != apitest.AccessOwner {
			t.Errorf("%s: PRIV's answer for its listed restricted member = %+v, want visible, restricted, private, owned by %s", version, got, apitest.AccessOwner)
		}
		if got := answer(apitest.AccessFull); got.Visible {
			t.Errorf("%s: PRIV's answer for a full member it does not list = %+v, want not visible", version, got)
		}
		if got := answer(""); got.Visible {
			t.Errorf("%s: PRIV's answer for no person = %+v, want not visible, since PRIV is private", version, got)
		}
		person := apitest.AgentRequest(t, f.Handler, http.MethodGet, version+"/access/person?person="+apitest.AccessRestricted, nil, account)
		apitest.WantAccess(t, version+" the restricted member's answer", person, http.StatusOK, apicode.Code{})
		if got := apitest.DecodeBody[model.PersonAnswer](t, person); got.MemberKind != "restricted" || got.Held == nil || *got.Held {
			t.Errorf("%s: the restricted member's answer = %+v, want restricted and held false", version, got)
		}
		apitest.WantAccess(t, version+" a person answer naming nobody", apitest.AgentRequest(t, f.Handler, http.MethodGet, version+"/access/person", nil, account),
			http.StatusBadRequest, apicode.InvalidQuery)

		apitest.WantAccess(t, version+" a key no project holds", apitest.AgentRequest(t, f.Handler, http.MethodGet, version+"/projects/NOPE/membership", nil, account),
			http.StatusNotFound, apicode.ProjectNotFound)

		for name, caller := range refused {
			membership := apitest.AgentRequest(t, f.Handler, http.MethodGet, version+"/projects/PRIV/membership?person="+apitest.AccessRestricted, nil, caller.token)
			apitest.WantAccess(t, version+" PRIV's membership by "+name, membership, caller.membership.status, caller.membership.code)
			apitest.WantAccess(t, version+" the person answer by "+name, apitest.AgentRequest(t, f.Handler, http.MethodGet,
				version+"/access/person?person="+apitest.AccessRestricted, nil, caller.token), caller.person.status, caller.person.code)
		}
	}
	unlisted := testserver.NewAccessFixture(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	unlisted.Project(t, "OPEN")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		apitest.WantAccess(t, version+" the person answer on a server that lists no access account", apitest.AgentRequest(t, unlisted.Handler,
			http.MethodGet, version+"/access/person?person="+apitest.AccessRestricted, nil, account), http.StatusForbidden, apicode.AccessAccountRequired)
		apitest.WantAccess(t, version+" OPEN's membership on a server that lists no access account", apitest.AgentRequest(t, unlisted.Handler,
			http.MethodGet, version+"/projects/OPEN/membership?person="+apitest.AccessRestricted, nil, account), http.StatusForbidden, apicode.AccessAccountRequired)
	}
	t.Run("the_subject_must_match_its_issuer", func(t *testing.T) {
		other := apitest.NewServiceTokenIssuer(t)
		named := testserver.NewAccessFixture(t, testserver.TestServerOptions{
			Oidc: oidc.NewVerifierSet([]oidc.NamedIssuer{
				{Name: "broker", URL: issuer.URL()}, {Name: "other", URL: other.URL()},
			}, apitest.ServiceTokenAudience),
			AccessAccounts: []core.ServiceSubject{{Issuer: "broker", Subject: apitest.ServiceTokenSubject}},
		})
		named.Project(t, "PRIV")
		named.MakePrivate(t, "PRIV")
		for _, version := range []string{"/api/v1", "/api/v2"} {
			target := version + "/projects/PRIV/membership?person=" + apitest.AccessOwner
			allowed := apitest.AgentRequest(t, named.Handler, http.MethodGet, target, nil, account)
			apitest.WantAccess(t, version+" the listed subject and issuer", allowed, http.StatusOK, apicode.Code{})
			if got := apitest.DecodeBody[model.AccessAnswer](t, allowed); !got.Visible || got.Project != "PRIV" ||
				got.Person != apitest.AccessOwner || got.Owner != apitest.AccessOwner || got.Visibility != model.ProjectPrivate {
				t.Errorf("%s: the listed account's membership answer = %+v, want the private project's visible owner", version, got)
			}
			apitest.WantAccess(t, version+" the same subject from another trusted issuer", apitest.AgentRequest(t, named.Handler,
				http.MethodGet, target, nil, other.MintMethod(t, apitest.ServiceTokenAudience)), http.StatusUnauthorized, apicode.Unauthorized)
		}
	})
}

// A removal from SHARED's list reaches every session of the person, also one of a project that the owner who removes
// them does not see: each keeps SHARED as a project it reached. OPEN's session is the control that the owner sees.
func TestARemovalReachesSessionsThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	for _, key := range []string{"SHARED", "OPEN", "UNSEEN"} {
		f.Project(t, key)
	}
	apitest.AccessWrite(t, f.Database, "give UNSEEN to the full member", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, f.Deps.Events, "UNSEEN", apitest.AccessFull, model.Actor{Kind: "user", ID: apitest.AccessOwner})
		return err
	})
	f.MakePrivate(t, "SHARED")
	f.MakePrivate(t, "UNSEEN")
	apitest.WantAccess(t, "SHARED's owner reads UNSEEN's access", f.Send(t, http.MethodGet, "/api/v2/projects/UNSEEN/access", nil, apitest.AccessOwner),
		http.StatusNotFound, apicode.ProjectNotFound)
	const person = "/api/v2/projects/SHARED/access/persons/" + apitest.AccessRestricted
	apitest.RequireTaken(t, "the owner lists the limited member", f.Send(t, http.MethodPut, person, nil, apitest.AccessOwner), http.StatusOK)
	apitest.SeedExec(t, f.Database, "a session of OPEN and one of UNSEEN", `
		insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('ses-open', 'OPEN', true, $1), ('ses-unseen', 'UNSEEN', true, $1)`, apitest.AccessRestricted)
	apitest.SeedExec(t, f.Database, "the sessions' person", `
		insert into session_owners (session_id, login) values ('ses-open', $1), ('ses-unseen', $1)`, apitest.AccessRestricted)

	apitest.RequireTaken(t, "the owner takes the limited member off", f.Send(t, http.MethodDelete, person, nil, apitest.AccessOwner), http.StatusOK)
	var reached []string
	var owed bool
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select array(select session_id from session_reached_projects where project_key = 'SHARED' order by session_id),
			exists (select from machine_login_revocations where email = $1 and done_at is null)
	`, apitest.AccessRestricted).Scan(&reached, &owed); err != nil {
		t.Fatalf("read what the removal recorded: %v", err)
	}
	if want := []string{"ses-open", "ses-unseen"}; !slices.Equal(reached, want) || !owed {
		t.Errorf("after the removal SHARED is reached by the sessions %q and a revocation of machine logins is owed=%t; want %q and true", reached, owed, want)
	}
}
