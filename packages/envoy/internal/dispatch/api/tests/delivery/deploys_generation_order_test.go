//go:build testhooks

package delivery_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestANewGenerationTheRouteRecordsIsTheProgramsCurrentDeploy(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	first := postGenerationDeploy(t, rig.Handler, generationBody("renderer", apitest.AfterMergeC1, 1, "config-a"), http.StatusCreated)
	roll := generationBody("renderer", apitest.AfterMergeC1, 2, "config-b")
	roll["deployed_at"] = first.DeployedAt.Add(-10 * time.Minute)
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/deploys", roll, "alice")
	switch response.Code {
	case http.StatusConflict:
		if !strings.Contains(response.Body.String(), "DEPLOY_NOT_NEWEST") || deployRows(t, rig) != 1 {
			t.Fatalf("the roll answered %s with %d rows, want DEPLOY_NOT_NEWEST and the one deploy", response.Body, deployRows(t, rig))
		}
	case http.StatusCreated:
		for _, read := range deployVersions {
			current := apitest.CurrentGenerationDeploys(t, rig.Handler, read)
			if len(current) != 1 || current[0].Generation == nil || *current[0].Generation != 2 {
				listed := make([]string, len(current))
				for index, deploy := range current {
					generation := "none"
					if deploy.Generation != nil {
						generation = strconv.FormatInt(*deploy.Generation, 10)
					}
					listed[index] = "deploy " + strconv.FormatInt(deploy.ID, 10) + " at generation " + generation
				}
				t.Fatalf("POST /api/v2/deploys answered 201 for generation 2, and GET /api/%s/deploys reads %v as the current deploy, want generation 2",
					read, listed)
			}
		}
	default:
		t.Fatalf("the roll answered HTTP %d %s, want 201 or 409", response.Code, response.Body)
	}
}
