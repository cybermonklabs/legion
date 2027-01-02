//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheAdmissionBlockOfAProjectIsItsEntryInTheListOfToday(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedLegionProjects(t, rig.Handler, "EMPTY", "PLAIN")
	apitest.NameLegionDaemon(t, rig.Handler, "EMPTY", "https://no-read.internal.example")
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible admission issue", map[string]any{"priority": 0})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden admission issue", map[string]any{"priority": 0})
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "https://legion.internal.example")
		apitest.SeedLegionObservation(t, rig.Database, project, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"p0Holders":2,"active":[%[1]q,%[2]q],"trees":[%[1]q,%[2]q],"waiting":[%[1]q,%[2]q],
				"blocked":[{"issue":%[1]q,"blockedBy":[%[2]q]},{"issue":%[2]q,"blockedBy":[%[1]q,%[2]q]}],
				"rank":{"order":[%[1]q,%[2]q],"readAt":"2026-12-20T09:00:00Z","setting":"board_rank_alone","unread":{"reason":"a refused read","since":"2026-12-20T09:01:00Z"}}}`,
				hidden, visible), time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	}
	rig.MakePrivate(t)
	const listed, unlisted = "listed@other.example", "unlisted@other.example"
	testserver.SeedMember(t, rig.Database, rig.Deps, listed, string(model.MemberRestricted), apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, string(model.MemberRestricted), "")
	const readOnly, daemon, daemonOfListed = "a-read-only-token", "the-daemon-of-the-project", "the-daemon-with-a-listed-person"
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	ofListed := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject)
	ofListed.Person = listed
	rig.Broker.Says(daemonOfListed, ofListed)

	by := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
			if login != "" {
				request = apitest.WithPerson(request, login)
			}
			return rig.Serve(request)
		}
	}
	answered := 0
	for name, ask := range map[string]func(string) *httptest.ResponseRecorder{
		"the owner": as(apitest.BrokerTestPerson), "a full member": as("mallory@example.com"), "nobody": as(""),
		"a restricted member on the list of a project": as(listed), "a restricted member on no list": as(unlisted),
		"a read-only token": by(readOnly), "the project's daemon": by(daemon), "that daemon with a listed person": by(daemonOfListed),
		"a token of one project": by(apitest.ScopedToken),
	} {
		list := ask("/api/v2/legion/admission-blocks")
		if strings.HasPrefix(name, "a restricted member") {
			apitest.RequireRefused(t, list, http.StatusForbidden, apicode.RestrictedMember.Name())
		}
		blocks := map[string]json.RawMessage{}
		if list.Code == http.StatusOK {
			for _, entry := range apitest.DecodeBody[struct{ Projects []json.RawMessage }](t, list).Projects {
				var block struct{ Project string }
				if err := json.Unmarshal(entry, &block); err != nil {
					t.Fatal(err)
				}
				blocks[block.Project] = entry
			}
		}
		for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject, "EMPTY", "PLAIN"} {
			now := ask("/api/internal/projects/" + project + "/admission-block")
			block, held := blocks[project]
			switch {
			case list.Code != http.StatusOK:
				if now.Code != list.Code || apitest.GateRefusalOf(now).Code != apitest.GateRefusalOf(list).Code {
					t.Errorf("%s reads the block of %s: %d %s, want the refusal of the list: %d %s", name, project, now.Code, now.Body.String(), list.Code, list.Body.String())
				}
			case !held && project != "PLAIN":
				apitest.RequireRefused(t, now, http.StatusNotFound, apicode.ProjectNotFound.Name())
			case !held || project == "EMPTY":
				apitest.RequireRefused(t, now, http.StatusNotFound, apicode.AdmissionBlockNotFound.Name())
			default:
				answered++
				if now.Code != http.StatusOK || string(apitest.SameShape(t, now.Body.Bytes())) != string(apitest.SameShape(t, block)) {
					t.Errorf("%s reads the block of %s: %d %s, want its entry in the list: %s", name, project, now.Code, now.Body.String(), block)
				}
			}
		}
	}
	if answered < 4 {
		t.Errorf("%d blocks were compared, want the two of the owner and those of a full member", answered)
	}
	apitest.RequireRefused(t, as(apitest.BrokerTestPerson)("/api/internal/projects/NONE/admission-block"), http.StatusNotFound, apicode.ProjectNotFound.Name())
}

func blockAt(project string) string { return "/api/internal/projects/" + project + "/admission-block" }

func TestTheOrderOfAnAdmissionBlockIsAListWhenItNamesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const project = apitest.BrokerTestProject
	shown := rig.Issue(t, project, "Waits for a slot", nil)
	elsewhere := rig.Issue(t, apitest.PrivateTestProject, "Of another project", nil)
	apitest.NameLegionDaemon(t, rig.Handler, project, "https://legion.internal.example")
	rig.MakePrivate(t)
	for at, test := range []struct{ stored, answered string }{
		{fmt.Sprintf(`[%q,%q]`, elsewhere, shown), fmt.Sprintf(`[%q]`, shown)},
		{`[]`, `[]`},
		{fmt.Sprintf(`[%q]`, elsewhere), `[]`},
	} {
		apitest.SeedLegionObservation(t, rig.Database, project, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"rank":{"order":%s,"readAt":"2026-12-20T09:00:00Z","setting":"board_rank_alone","unread":null}}`, test.stored),
			time.Date(2026, 12, 20, 9, at, 0, 0, time.UTC))
		answer := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, blockAt(project), nil, "", ""), "mallory@example.com"))
		if answer.Code != http.StatusOK {
			t.Fatalf("the block with the order %s: %d %s", test.stored, answer.Code, answer.Body)
		}
		block := apitest.DecodeBody[struct {
			Admission struct {
				Rank struct{ Order json.RawMessage }
			}
		}](t, answer)
		if got := string(block.Admission.Rank.Order); got != test.answered {
			t.Errorf("the stored order %s is answered as %s, want %s", test.stored, got, test.answered)
		}
	}
}

func TestTheAdmissionBlockIsItsEntryInTheListWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const project = apitest.BrokerTestProject
	apitest.NameLegionDaemon(t, rig.Handler, project, "https://legion.internal.example")
	apitest.SeedLegionObservation(t, rig.Database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap":2}`, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, "neversigned@example.com", model.ScopePerson)
	ask := func(path string) *httptest.ResponseRecorder {
		answer := apitest.TokenRequest(t, rig.Handler, http.MethodGet, path, nil, token, "")
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, answer.Code, answer.Body)
		}
		return answer
	}
	listed := apitest.DecodeBody[struct{ Projects []json.RawMessage }](t, ask("/api/v2/legion/admission-blocks")).Projects
	if len(listed) != 1 {
		t.Fatalf("the list holds %d blocks, want that of %s alone", len(listed), project)
	}
	if block := ask(blockAt(project)); string(apitest.SameShape(t, block.Body.Bytes())) != string(apitest.SameShape(t, listed[0])) {
		t.Errorf("the block is %s, want its entry in the list: %s", block.Body, listed[0])
	}
}

// TestTheAdmissionBlockIsReadFromOneSnapshot changes the project and its block after each read of who the
// caller is: a change before the snapshot decides the answer whole, and one after it is not in the answer.
func TestTheAdmissionBlockIsReadFromOneSnapshot(t *testing.T) {
	t.Parallel()
	const project = apitest.PrivateTestProject
	readWithChange := func(t *testing.T, after int64) (*httptest.ResponseRecorder, int64) {
		t.Helper()
		hook := &apitest.AfterTheViewerRead{}
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook})
		apitest.SeedSnapshotReader(t, rig.Database)
		apitest.NameLegionDaemon(t, rig.Handler, project, "https://legion.internal.example")
		store := func(slots, minute int) {
			apitest.SeedLegionObservation(t, rig.Database, project, legion.AdmissionKey, legion.FieldAdmission,
				fmt.Sprintf(`{"cap":%d}`, slots), time.Date(2026, 12, 20, 9, minute, 0, 0, time.UTC))
		}
		store(2, 0)
		before := hook.Reads.Load()
		hook.Act = func() {
			if hook.Reads.Load()-before < after {
				hook.Armed.Store(true)
				return
			}
			apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, project)
			store(777, 1)
		}
		hook.Armed.Store(after > 0)
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, blockAt(project), nil, apitest.SnapshotReader)
		if after > 0 && hook.Armed.Load() {
			t.Fatalf("nothing changed after read %d of the caller", after)
		}
		return answer, hook.Reads.Load() - before
	}
	undisturbed, reads := readWithChange(t, 0)
	requireBlock := func(t *testing.T, answer *httptest.ResponseRecorder) {
		t.Helper()
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), `"cap":2`) {
			t.Errorf("the block: %d %s, want the one of before the change", answer.Code, answer.Body)
		}
	}
	requireBlock(t, undisturbed)
	if reads < 2 {
		t.Fatalf("the request read its caller %d times, want once before the snapshot and once in it", reads)
	}
	for after := int64(1); after <= reads; after++ {
		t.Run(fmt.Sprintf("a change after read %d of %d", after, reads), func(t *testing.T) {
			t.Parallel()
			answer, _ := readWithChange(t, after)
			if after == reads {
				requireBlock(t, answer)
				return
			}
			apitest.RequireRefused(t, answer, http.StatusNotFound, apicode.ProjectNotFound.Name())
		})
	}
}
