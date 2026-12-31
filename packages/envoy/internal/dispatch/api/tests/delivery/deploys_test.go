//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheDeployRoutesRecordAndReadEachProgram(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	first := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
	if first.ID == 0 || first.Repo != "acme/widgets" || first.Program != "renderer" || first.Commit != apitest.AfterMergeC1 ||
		first.DeployedAt.IsZero() || first.Source != "route" || first.RecordedBy.Kind != "user" || first.RecordedBy.ID != "alice" {
		t.Fatalf("the recorded deploy is %+v, want the program, commit, server time and resolved caller", first)
	}
	later := apitest.DeployBody("renderer", apitest.AfterMergeC1)
	later["deployed_at"] = first.DeployedAt.Add(time.Minute)
	same := apitest.PostDeploy(t, rig.Handler, later, http.StatusOK)
	if same.ID != first.ID || !same.DeployedAt.Equal(first.DeployedAt) {
		t.Fatalf("recording the current commit moved its deploy: first %+v, repeated %+v", first, same)
	}
	older := apitest.DeployBody("renderer", apitest.AfterMergeC2)
	older["deployed_at"] = first.DeployedAt.Add(-time.Minute)
	refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/deploys", older, "alice")
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "DEPLOY_NOT_NEWEST") ||
		!strings.Contains(refused.Body.String(), first.Commit) {
		t.Fatalf("an older deploy answered %d: %s, want DEPLOY_NOT_NEWEST and the current commit", refused.Code, refused.Body)
	}
	worker := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.AfterMergeC2), http.StatusCreated)
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/deploys?repo=acme%2Fwidgets", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read current deploys: %d %s", response.Code, response.Body)
	}
	read := apitest.DecodeBody[struct {
		Repo    string                   `json:"repo"`
		Deploys []apitest.ObservedDeploy `json:"deploys"`
	}](t, response)
	if read.Repo != "acme/widgets" || len(read.Deploys) != 2 || read.Deploys[0].ID != first.ID || read.Deploys[1].ID != worker.ID {
		t.Fatalf("current deploys are %+v, want renderer and worker in program order", read)
	}
	var count int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("the deploy table holds %d rows, want 2; read error %v", count, err)
	}
}

func TestANewDeployAnswersAnUnknownAudience(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			path := "/api/" + version + "/deploys"
			const key = "a-new-deploy"
			first := apitest.KeyedRequest(t, handler, http.MethodPost, path, apitest.DeployBody("renderer", apitest.AfterMergeC1), "alice", key)
			if first.Code != http.StatusCreated {
				t.Fatalf("POST %s: %d %s, want 201", path, first.Code, first.Body)
			}
			var owed int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from deploys where fanned_out_at is null`).Scan(&owed); err != nil || owed != 1 {
				t.Fatalf("%d deploys owe their deploy.recorded events (read error %v), want the one recorded", owed, err)
			}
			if recipients := apitest.DecodeBody[struct {
				core.WriteRecipientFieldsForTest
			}](t, first).Recipients; recipients == nil || recipients.Known {
				t.Errorf("POST %s of a new deploy answered the recipients %+v, want an unknown audience", path, recipients)
			}
			again := apitest.KeyedRequest(t, handler, http.MethodPost, path, apitest.DeployBody("renderer", apitest.AfterMergeC1), "alice", key)
			if again.Code != http.StatusCreated || !apitest.Replayed(again) {
				t.Fatalf("POST %s repeated under its key: %d replayed=%t %s, want the stored 201 replayed", path, again.Code, apitest.Replayed(again), again.Body)
			}
			if recipients := apitest.DecodeBody[struct {
				core.WriteRecipientFieldsForTest
			}](t, again).Recipients; recipients == nil || recipients.Known {
				t.Errorf("POST %s repeated under its key answered the recipients %+v, want the unknown audience its first answer named", path, recipients)
			}
			same := apitest.KeyedRequest(t, handler, http.MethodPost, path, apitest.DeployBody("renderer", apitest.AfterMergeC1), "alice", "the-current-build-again")
			if same.Code != http.StatusOK {
				t.Fatalf("POST %s of the current build again: %d %s, want 200", path, same.Code, same.Body)
			}
			if recipients := apitest.DecodeBody[struct {
				core.WriteRecipientFieldsForTest
			}](t, same).Recipients; recipients == nil || !recipients.Known || len(recipients.Items) != 0 {
				t.Errorf("POST %s of the current build again answered the recipients %+v, want a known empty audience", path, recipients)
			}
		})
	}
}

func TestADeployRouteRefusesBadFieldsBeforeWriting(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.November, 29, 12, 0, 0, 0, time.UTC))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	for _, test := range []struct {
		name  string
		field string
		value any
	}{
		{field: "repo", value: "not-a-repository"}, {field: "program", value: "legion-ACME"}, {field: "program", value: ""},
		{field: "program", value: strings.Repeat("a", 65)}, {field: "commit", value: "not-a-commit"},
		{field: "commit", value: strings.Repeat("A", 40)},
		{field: "generation", value: 0}, {field: "generation", value: -1},
		{name: "image_digest of upper-case hexadecimal", field: "image_digest", value: "sha256:" + strings.Repeat("AB", 32)},
		{field: "image_digest", value: "sha512:abc"}, {field: "config_fingerprint", value: ""},
		{name: "config_fingerprint of 129 characters", field: "config_fingerprint", value: strings.Repeat("f", 129)},
		{name: "deployed_at more than five minutes in the future", field: "deployed_at", value: fake.Now().Add(5*time.Minute + time.Microsecond)},
	} {
		name := test.name
		if name == "" {
			name = test.field + fmt.Sprint(test.value)
		}
		t.Run(name, func(t *testing.T) {
			body := apitest.DeployBody("renderer", apitest.AfterMergeC1)
			body[test.field] = test.value
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/deploys", body, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "DEPLOY_INPUT") {
				t.Fatalf("bad %s answered %d: %s, want DEPLOY_INPUT", test.field, response.Code, response.Body)
			}
		})
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("bad requests left %d deploys, want none; read error %v", count, err)
	}
}
