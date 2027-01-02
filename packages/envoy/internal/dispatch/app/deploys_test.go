//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/deploys"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachOperationOfTheDeploysIsCalledWithItsOwnTypes records two builds of a program and reads them on a
// composed server, each with the input and the output that its operation declares.
func TestEachOperationOfTheDeploysIsCalledWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	refusedWith := func(err error) string {
		if problem := (*routing.Problem)(nil); errors.As(err, &problem) {
			return problem.Code()
		}
		return ""
	}

	first := deploys.CreateInput{Body: deploys.DeployInput{Repo: "Acme/Widgets", Program: "worker", Commit: strings.Repeat("a", 40)}}
	recorded, err := apptest.Call(t.Context(), deploys.Create, client, address, first)
	if err != nil || recorded.Status != http.StatusCreated || recorded.Output.Body.Repo != "acme/widgets" || recorded.Output.Body.Commit != first.Body.Commit {
		t.Fatalf("the first deploy answered %d %+v, %v, want 201 and the build in acme/widgets", recorded.Status, recorded.Output, err)
	}
	again, err := apptest.Call(t.Context(), deploys.Create, client, address, first)
	if err != nil || again.Status != http.StatusOK || again.Output.Body.ID != recorded.Output.Body.ID {
		t.Errorf("the deploy sent again answered %d %+v, %v, want 200 and the stored one", again.Status, again.Output, err)
	}
	other := first
	other.Body.Program = "renderer"
	if answer, err := apptest.Call(t.Context(), deploys.Create, client, address, other); err != nil || answer.Status != http.StatusCreated {
		t.Errorf("the deploy of another program answered %d, %v, want 201", answer.Status, err)
	}
	other.Body.Program = "No Program"
	if _, err := apptest.Call(t.Context(), deploys.Create, client, address, other); refusedWith(err) != "DEPLOY_INPUT" {
		t.Errorf("a program of a wrong name answered %v, want DEPLOY_INPUT", err)
	}

	listed, err := apptest.Call(t.Context(), deploys.List, client, address, deploys.ListInput{Repo: "acme/widgets", Limit: 1, Offset: 1})
	if err != nil || listed.Status != http.StatusOK || listed.Output.Body.Total != 2 || len(listed.Output.Body.Items) != 1 || listed.Output.Body.Items[0].Program != "worker" {
		t.Errorf("the second page of one deploy answered %d %+v, %v, want the worker's of two", listed.Status, listed.Output, err)
	}
	if _, err := apptest.Call(t.Context(), deploys.List, client, address, deploys.ListInput{Repo: "acme/widgets", RunID: "7"}); refusedWith(err) != "DEPLOY_INPUT" {
		t.Errorf("a read by a part of the Apply key answered %v, want DEPLOY_INPUT", err)
	}
}
