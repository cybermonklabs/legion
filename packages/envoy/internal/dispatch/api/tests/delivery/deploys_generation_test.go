//go:build testhooks

package delivery_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

type generationDeploy struct {
	apitest.ObservedDeploy
	Generation        *int64  `json:"generation"`
	ImageDigest       *string `json:"image_digest"`
	ConfigFingerprint *string `json:"config_fingerprint"`
}

var deployVersions = []string{"v1", "v2"}

func postGenerationDeploy(t *testing.T, handler http.Handler, version string, body map[string]any, status int) (generationDeploy, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/deploys", body, "alice")
	if response.Code != status {
		t.Fatalf("POST /api/%s/deploys %v: HTTP %d, want %d: %s", version, body, response.Code, status, response.Body)
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return generationDeploy{}, response.Body.String()
	}
	if version == "v1" {
		return apitest.DecodeBody[struct {
			Deploy generationDeploy `json:"deploy"`
		}](t, response).Deploy, ""
	}
	return apitest.DecodeBody[generationDeploy](t, response), ""
}

func currentGenerationDeploys(t *testing.T, handler http.Handler, version string) []generationDeploy {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/deploys?repo=acme%2Fwidgets", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/%s/deploys: %d %s", version, response.Code, response.Body)
	}
	if version == "v1" {
		return apitest.DecodeBody[struct {
			Deploys []generationDeploy `json:"deploys"`
		}](t, response).Deploys
	}
	return apitest.DecodeBody[struct {
		Items []generationDeploy `json:"items"`
	}](t, response).Items
}

func generationBody(program, commit string, generation int64, fingerprint string) map[string]any {
	body := apitest.DeployBody(program, commit)
	body["generation"] = generation
	if fingerprint != "" {
		body["config_fingerprint"] = fingerprint
	}
	return body
}

func deployRows(t *testing.T, rig *testserver.AfterMergeRig) int {
	t.Helper()
	var count int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestAConfigOnlyRollRecordsANewDeployAndOpensANewWindow(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A config roll", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe renderer answers.\n:::\n")
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 400, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
			rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1)
			rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)
			first, _ := postGenerationDeploy(t, rig.Handler, version, generationBody("renderer", apitest.AfterMergeC1, 1, "config-a"), http.StatusCreated)
			pass := rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
			apitest.RequireLiveDecision(t, "the pass of the first generation", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &first.ObservedDeploy)

			roll, _ := postGenerationDeploy(t, rig.Handler, version, generationBody("renderer", apitest.AfterMergeC1, 2, "config-b"), http.StatusCreated)
			if roll.ID == first.ID || roll.Commit != first.Commit || roll.Generation == nil || *roll.Generation != 2 ||
				roll.ConfigFingerprint == nil || *roll.ConfigFingerprint != "config-b" {
				t.Fatalf("the config roll is %+v, want a new deploy of the same commit at generation 2 with config-b", roll)
			}
			read := apitest.ReadLiveCheck(t, rig.Handler, issue, "")
			apitest.RequireNotCounted(t, read, pass, "it was recorded before the current deploy of the program this check reads")
			if read.PassStands.Answer == "yes" {
				t.Fatalf("a pass recorded before the config roll still stands: %+v", read.PassStands)
			}
		})
	}
}

func TestTheSameGenerationAgainRecordsNothing(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			first, _ := postGenerationDeploy(t, rig.Handler, version, generationBody("renderer", apitest.AfterMergeC1, 2, "config-a"), http.StatusCreated)
			again, _ := postGenerationDeploy(t, rig.Handler, version, generationBody("renderer", apitest.AfterMergeC2, 2, "config-b"), http.StatusOK)
			if again.ID != first.ID || again.Commit != apitest.AfterMergeC1 || *again.ConfigFingerprint != "config-a" {
				t.Fatalf("the same generation again answered %+v, want the stored deploy %+v", again, first)
			}
			if rows := deployRows(t, rig); rows != 1 {
				t.Fatalf("deploys holds %d rows, want 1", rows)
			}
		})
	}
}

func TestARollbackRecordsADistinctDeploy(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			digest := "sha256:" + strings.Repeat("ab", 32)
			forward := generationBody("renderer", apitest.AfterMergeC2, 1, "")
			forward["image_digest"] = digest
			newer, _ := postGenerationDeploy(t, rig.Handler, version, forward, http.StatusCreated)
			back := generationBody("renderer", apitest.AfterMergeC1, 2, "config-back")
			back["image_digest"] = digest
			rollback, _ := postGenerationDeploy(t, rig.Handler, version, back, http.StatusCreated)
			if rollback.ID == newer.ID || rollback.Commit != apitest.AfterMergeC1 {
				t.Fatalf("the rollback is %+v, want a deploy of its own of %s", rollback, apitest.AfterMergeC1)
			}
			for _, read := range deployVersions {
				current := currentGenerationDeploys(t, rig.Handler, read)
				if len(current) != 1 || current[0].ID != rollback.ID || current[0].Generation == nil || *current[0].Generation != 2 ||
					current[0].ImageDigest == nil || *current[0].ImageDigest != digest ||
					current[0].ConfigFingerprint == nil || *current[0].ConfigFingerprint != "config-back" {
					t.Fatalf("GET /api/%s/deploys reads %+v, want the rollback with its generation, digest and fingerprint", read, current)
				}
			}
		})
	}
}

func TestAGenerationBelowTheNewestIsRefused(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			postGenerationDeploy(t, rig.Handler, version, generationBody("renderer", apitest.AfterMergeC1, 3, ""), http.StatusCreated)
			_, refusal := postGenerationDeploy(t, rig.Handler, version, generationBody("renderer", apitest.AfterMergeC2, 2, ""), http.StatusConflict)
			if !strings.Contains(refusal, "DEPLOY_NOT_NEWEST") || !strings.Contains(refusal, "generation of the program is 3") {
				t.Fatalf("a generation below the newest answered %s, want DEPLOY_NOT_NEWEST naming generation 3", refusal)
			}
			if rows := deployRows(t, rig); rows != 1 {
				t.Fatalf("deploys holds %d rows, want 1", rows)
			}
		})
	}
}

func TestADeployWithNoGenerationKeepsTodaysRule(t *testing.T) {
	t.Parallel()
	for _, version := range deployVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			first, _ := postGenerationDeploy(t, rig.Handler, version, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
			if first.Generation != nil || first.ImageDigest != nil || first.ConfigFingerprint != nil {
				t.Fatalf("a deploy with no generation answered %+v, want no generation, digest or fingerprint", first)
			}
			same, _ := postGenerationDeploy(t, rig.Handler, version, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusOK)
			if same.ID != first.ID {
				t.Fatalf("the current commit again answered %+v, want %+v", same, first)
			}
			older := apitest.DeployBody("renderer", apitest.AfterMergeC2)
			older["deployed_at"] = first.DeployedAt.Add(-1e9)
			if _, refusal := postGenerationDeploy(t, rig.Handler, version, older, http.StatusConflict); !strings.Contains(refusal, "DEPLOY_NOT_NEWEST") {
				t.Fatalf("an older deploy answered %s, want DEPLOY_NOT_NEWEST", refusal)
			}
			if rows := deployRows(t, rig); rows != 1 {
				t.Fatalf("deploys holds %d rows, want 1", rows)
			}
		})
	}
}
