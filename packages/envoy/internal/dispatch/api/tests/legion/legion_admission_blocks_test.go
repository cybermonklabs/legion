//go:build testhooks

package legion_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveLegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func TestLegionAdmissionBlocksRouteReadsConfiguredProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedLegionProjects(t, rig.Handler, "EMPTY", "UNSET")
	apitest.NameLegionDaemon(t, rig.Handler, "EMPTY", "https://no-read.internal.example")
	const rank = `{"cap":4,"rank":{"setting":"priority_first","order":["ACME-12"],"readAt":"2026-12-01T14:00:00Z","unread":null}}`
	for _, test := range []struct{ project, block string }{
		{apitest.BrokerTestProject, rank}, {apitest.PrivateTestProject, `{"cap":6}`}, {"UNSET", rank},
	} {
		daemon := apitest.NewFakeLegionDaemon(t, rig.Handler, test.project)
		body := apitest.LegionStateOf(test.project, "")
		daemon.Read(t, rig.Database, strings.TrimSuffix(body, "}")+fmt.Sprintf(`,"admission":%s}`, test.block))
	}
	apitest.SeedExec(t, rig.Database, "remove the obsolete Legion setting", `delete from legion_settings where project = 'UNSET'`)
	rig.MakePrivate(t)

	const path = "/api/v2/legion/admission-blocks"
	response := rig.AsPerson(t, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list admission blocks: %d %s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeStrict[apiMoveLegion.LegionAdmissionBlocksResponseForTest](t, response)
	want := []string{apitest.BrokerTestProject, "EMPTY", apitest.PrivateTestProject}
	if len(answer.Projects) != len(want) {
		t.Fatalf("admission projects: %s", response.Body.String())
	}
	for index, entry := range answer.Projects {
		if entry.Project != want[index] {
			t.Fatalf("project %d = %s, want %s", index, entry.Project, want[index])
		}
		if entry.Project == "EMPTY" {
			if entry.Admission != nil || entry.ObservedAt != nil || !bytes.Contains(response.Body.Bytes(), []byte(`"admission":null,"observed_at":null`)) {
				t.Fatalf("no admission observation: %s", response.Body.String())
			}
			continue
		}
		var observedAt time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select observed_at from legion_current where project = $1 and issue_key = $2 and field = $3`, entry.Project, legion.AdmissionKey, legion.FieldAdmission).Scan(&observedAt); err != nil {
			t.Fatal(err)
		}
		if entry.Admission == nil || entry.ObservedAt == nil || !entry.ObservedAt.Equal(observedAt) {
			t.Fatalf("missing observation of %s: %s", entry.Project, response.Body.String())
		}
		if entry.Project == apitest.PrivateTestProject {
			if entry.Admission.Rank != nil || entry.Admission.Cap == nil || *entry.Admission.Cap != 6 {
				t.Fatalf("old daemon admission shape: %s", response.Body.String())
			}
			continue
		}
		got := entry.Admission.Rank
		if got == nil || got.Setting != "priority_first" || len(got.Order) != 1 || got.Order[0] != "ACME-12" || got.ReadAt == nil || got.Unread != nil {
			t.Fatalf("rank from newest block: %s", response.Body.String())
		}
	}
	apitest.AssertRankRouteRefusal(t, rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil), http.StatusForbidden, "PROJECT_SCOPE")
	apitest.AssertRankRouteRefusal(t, rig.Serve(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")), http.StatusUnauthorized, "NO_IDENTITY")
}

// TestLegionAdmissionBlocksFilterProjectsAndIssueReferences gives two projects' daemons the same admission, with a P0 issue of each
// in a slot and one that is not P0. The owner of both gets both as they are stored. A reader outside one gets the other's alone,
// without the hidden issue, with one P0 holder among two, and without the time at which it was stored.
func TestLegionAdmissionBlocksFilterProjectsAndIssueReferences(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible admission issue", map[string]any{"priority": 0})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden admission issue", map[string]any{"priority": 0})
	unhurried := rig.Issue(t, apitest.BrokerTestProject, "Visible admission issue that is not P0", nil)
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.RequireTaken(t, "name the admission daemon", rig.AsPerson(t, http.MethodPut,
			"/api/v1/projects/"+project+"/legion/daemon",
			map[string]any{"state_url": "http://legion-" + strings.ToLower(project) + ".internal:13370"}), http.StatusOK)
		apitest.SeedLegionObservation(t, rig.Database, project, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"p0Holders":2,"active":[%[1]q,%[2]q,%[3]q],"waiting":[%[1]q,%[2]q],"rank":{"order":[%[1]q,%[2]q]}}`, hidden, visible, unhurried), at)
	}
	rig.MakePrivate(t)
	const path = "/api/v2/legion/admission-blocks"
	inside := rig.AsPerson(t, http.MethodGet, path, nil)
	apitest.RequireTaken(t, "owner reads both admission blocks", inside, http.StatusOK)
	if !strings.Contains(inside.Body.String(), hidden) {
		t.Fatalf("owner admission control lacks %s: %s", hidden, inside.Body)
	}
	whole := apitest.DecodeBody[apiMoveLegion.LegionAdmissionBlocksResponseForTest](t, inside).Projects
	if len(whole) != 2 {
		t.Fatalf("the owner of both projects gets %d admission blocks, want 2: %s", len(whole), inside.Body)
	}
	for _, block := range whole {
		if block.Admission == nil || block.Admission.P0Holders == nil || *block.Admission.P0Holders != 2 || block.ObservedAt == nil || !block.ObservedAt.Equal(at) {
			t.Errorf("the owner's block of %s has not the stored P0 count and time: %s", block.Project, inside.Body)
		}
	}
	outside := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.SnapshotReader)
	apitest.RequireTaken(t, "read visible admission blocks", outside, http.StatusOK)
	if !strings.Contains(outside.Body.String(), visible) || strings.Contains(outside.Body.String(), hidden) ||
		strings.Contains(outside.Body.String(), `"project":"`+apitest.PrivateTestProject+`"`) {
		t.Errorf("admission blocks expose a hidden project or lose visible work: %s", outside.Body)
	}
	held := apitest.DecodeBody[apiMoveLegion.LegionAdmissionBlocksResponseForTest](t, outside).Projects
	if len(held) != 1 || held[0].Admission == nil || held[0].Admission.P0Holders == nil || *held[0].Admission.P0Holders != 1 || held[0].ObservedAt != nil {
		t.Errorf("want one admission block with one P0 holder and no time: %s", outside.Body)
	}
}
