//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGetDeliverySettingsWithoutAnyIsNull(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/delivery", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if strings.TrimSpace(response.Body.String()) != "null" {
		t.Fatalf("body = %s, want null", response.Body.String())
	}
}

func TestPutDeliverySettingsRejectsIncompleteInput(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": "acme/widgets",
	}, "alice")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s, want 400 DELIVERY_SETTINGS_INPUT", response.Code, response.Body.String())
	}
}

func TestPutDeliverySettingsStoresGitHubWorkflowPaths(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())

	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo":             "acme/widgets",
		"deploy_workflow_path":    "deploy.yml",
		"production_job_names":    []string{"widgets-release / widgets-release"},
		"pr_checks_workflow_path": ".github/workflows/PR-CHECKS.yml",
		"population_authors":      []string{"octocat"},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var settings delivery.DeliverySettings
	if err := json.Unmarshal(response.Body.Bytes(), &settings); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if settings.DeployRepo != "acme/widgets" {
		t.Errorf("settings.DeployRepo = %q, want acme/widgets", settings.DeployRepo)
	}

	stored, err := delivery.GetSettings(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if stored.DeployRepo != "acme/widgets" {
		t.Errorf("stored settings.DeployRepo = %q, want acme/widgets", stored.DeployRepo)
	}
	if stored.DeployWorkflowPath != ".github/workflows/deploy.yml" || stored.PRChecksWorkflowPath != ".github/workflows/pr-checks.yml" {
		t.Errorf("stored workflow paths = %q, %q, want .github/workflows/deploy.yml and .github/workflows/pr-checks.yml", stored.DeployWorkflowPath, stored.PRChecksWorkflowPath)
	}
	if settings.DeployWorkflowPath != stored.DeployWorkflowPath || settings.PRChecksWorkflowPath != stored.PRChecksWorkflowPath {
		t.Errorf("PUT returned workflow paths %q, %q, want the stored paths %q, %q", settings.DeployWorkflowPath, settings.PRChecksWorkflowPath, stored.DeployWorkflowPath, stored.PRChecksWorkflowPath)
	}
}

func TestPutDeliverySettingsRefusesMissingWorkflowWithoutChangingSettings(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())
	const route = "/api/v2/settings/delivery"
	body := map[string]any{
		"deploy_repo":             "acme/widgets",
		"deploy_workflow_path":    ".github/workflows/deploy.yml",
		"production_job_names":    []string{"release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors":      []string{"octocat"},
	}
	apitest.WantStatus(t, "initial PUT", apitest.DispatchRequest(t, handler, http.MethodPut, route, body, "alice"), http.StatusOK)
	read := func(t *testing.T) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
		apitest.WantStatus(t, "read settings", response, http.StatusOK)
		return response.Body.String()
	}
	before := read(t)
	for _, field := range []string{"deploy_workflow_path", "pr_checks_workflow_path"} {
		t.Run(field, func(t *testing.T) {
			original := body[field]
			const missing = "missing.yml"
			body[field] = missing
			response := apitest.DispatchRequest(t, handler, http.MethodPut, route, body, "alice")
			body[field] = original
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode refusal: %v (%s)", err, response.Body.String())
			}
			if response.Code != http.StatusBadRequest || refusal.Code != "DELIVERY_SETTINGS_INPUT" ||
				!strings.Contains(refusal.Error, field) || !strings.Contains(refusal.Error, missing) {
				t.Errorf("PUT = %d %s, want 400 DELIVERY_SETTINGS_INPUT naming %s and %q", response.Code, response.Body.String(), field, missing)
			}
			if after := read(t); after != before {
				t.Errorf("settings changed on a refused PUT: before %s, after %s", before, after)
			}
		})
	}
}

// TestPutDeliverySettingsTrimsTheProductionJobNamesAndApplyStep checks that each production-job
// name and the optional apply step are trimmed, and that the GET preserves the names' order.
func TestPutDeliverySettingsTrimsTheProductionJobNamesAndApplyStep(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo":                "acme/widgets",
		"deploy_workflow_path":       ".github/workflows/deploy.yml",
		"production_job_names":       []string{" release / release ", "widgets-release / widgets-release"},
		"production_apply_step_name": " Run ./.github/actions/apply ",
		"pr_checks_workflow_path":    ".github/workflows/pr-checks.yml",
		"population_authors":         []string{"octocat"},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/delivery", nil, "alice")
	var got delivery.DeliverySettings
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v (%s)", err, read.Body.String())
	}
	if !slices.Equal(got.ProductionJobNames, []string{"release / release", "widgets-release / widgets-release"}) {
		t.Errorf("production_job_names = %v, want both trimmed, in order", got.ProductionJobNames)
	}
	if got.ProductionApplyStepName == nil || *got.ProductionApplyStepName != "Run ./.github/actions/apply" {
		t.Errorf("production_apply_step_name = %v, want it trimmed", got.ProductionApplyStepName)
	}
}

// TestPutDeliverySettingsRefusesABadProductionJobList proves malformed production name lists do
// not write settings.
// If this test fails because it is brittle, delete it.
func TestPutDeliverySettingsRefusesABadProductionJobList(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		names any
		want  string
	}{
		"absent":    {nil, "production_job_names must name at least one job"},
		"empty":     {[]string{}, "production_job_names must name at least one job"},
		"blank":     {[]string{"release / release", " \t"}, "production_job_names[1] is blank"},
		"duplicate": {[]string{"release / release", " release / release"}, `production_job_names names "release / release" twice`},
	} {
		t.Run(name, func(t *testing.T) {
			handler, database := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())
			body := map[string]any{
				"deploy_repo":             "acme/widgets",
				"deploy_workflow_path":    ".github/workflows/deploy.yml",
				"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
				"population_authors":      []string{"octocat"},
			}
			if tc.names != nil {
				body["production_job_names"] = tc.names
			}
			response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", body, "alice")
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode refusal: %v (%s)", err, response.Body.String())
			}
			if response.Code != http.StatusBadRequest || refusal.Code != "DELIVERY_SETTINGS_INPUT" || refusal.Error != tc.want {
				t.Fatalf("status = %d, refusal = %+v; want 400 DELIVERY_SETTINGS_INPUT saying %q", response.Code, refusal, tc.want)
			}
			if _, err := delivery.GetSettings(t.Context(), database.Pool); !errors.Is(err, delivery.ErrNoSettings) {
				t.Fatalf("GetSettings after a refused PUT = %v, want ErrNoSettings", err)
			}
		})
	}
}

func TestPutDeliverySettingsRefusesWithoutGitHubAccess(t *testing.T) {
	t.Parallel()
	withoutActions := apitest.DeliverySettingsGitHub()
	withoutActions.WorkflowStatus = http.StatusForbidden
	unavailable := apitest.DeliverySettingsGitHub()
	unavailable.WorkflowStatus = http.StatusServiceUnavailable
	limited := apitest.DeliverySettingsGitHub()
	limited.WorkflowStatus = http.StatusTooManyRequests
	for name, tc := range map[string]struct {
		fake       *apitest.FakeGitHubApp
		status     int
		code       string
		retryAfter string
	}{
		"no installation":    {&apitest.FakeGitHubApp{Installations: map[string]string{}}, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", ""},
		"no Actions read":    {withoutActions, http.StatusConflict, "DELIVERY_SETTINGS_ACCESS", ""},
		"GitHub unavailable": {unavailable, http.StatusBadGateway, "GITHUB_UNREADABLE", ""},
		"GitHub rate limit":  {limited, http.StatusBadGateway, "GITHUB_UNREADABLE", "30"},
	} {
		t.Run(name, func(t *testing.T) {
			handler, _ := testserver.NewArchitectureSourceServer(t, tc.fake)
			response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
				"deploy_repo":             "acme/widgets",
				"deploy_workflow_path":    ".github/workflows/deploy.yml",
				"production_job_names":    []string{"widgets-release / widgets-release"},
				"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
				"population_authors":      []string{"octocat"},
			}, "alice")
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) || response.Header().Get("Retry-After") != tc.retryAfter {
				t.Fatalf("status = %d, Retry-After = %q, body = %s, want %d %s with Retry-After %q", response.Code, response.Header().Get("Retry-After"), response.Body.String(), tc.status, tc.code, tc.retryAfter)
			}
		})
	}
}

// TestPutDeliverySettingsRoundTripsThePipelineJobNames proves the three optional job names the
// Pipeline page follows are stored as sent and read back through the GET.
func TestPutDeliverySettingsRoundTripsThePipelineJobNames(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())

	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo":               "acme/widgets",
		"deploy_workflow_path":      ".github/workflows/deploy.yml",
		"production_job_names":      []string{"widgets-release / widgets-release"},
		"pr_checks_workflow_path":   ".github/workflows/pr-checks.yml",
		"population_authors":        []string{"octocat"},
		"staging_e2e_job_name":      " staging-e2e / run ",
		"staging_apply_job_name":    "staging-release / apply",
		"pr_checks_rollup_job_name": "checks-complete",
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/delivery", nil, "alice")
	var got map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v (%s)", err, read.Body.String())
	}
	want := map[string]string{
		"staging_e2e_job_name":      "staging-e2e / run",
		"staging_apply_job_name":    "staging-release / apply",
		"pr_checks_rollup_job_name": "checks-complete",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("GET %s = %#v, want %q", key, got[key], value)
		}
	}
}

// TestPutDeliverySettingsWithoutThePipelineJobNamesStoresNull proves the three job names are
// optional: a PUT that leaves them out, or sends one empty, stores null, and the GET answers null.
func TestPutDeliverySettingsWithoutThePipelineJobNamesStoresNull(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())

	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo":             "acme/widgets",
		"deploy_workflow_path":    ".github/workflows/deploy.yml",
		"production_job_names":    []string{"widgets-release / widgets-release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors":      []string{"octocat"},
		"staging_apply_job_name":  "  ",
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/delivery", nil, "alice")
	var got map[string]any
	if err := json.Unmarshal(read.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode GET: %v (%s)", err, read.Body.String())
	}
	for _, key := range []string{"staging_e2e_job_name", "staging_apply_job_name", "pr_checks_rollup_job_name"} {
		value, present := got[key]
		if !present || value != nil {
			t.Errorf("GET %s = %#v (present %v), want null", key, value, present)
		}
	}
	var stored *string
	if err := database.Pool.QueryRow(t.Context(), `
		select staging_apply_job_name from delivery_settings where singleton
	`).Scan(&stored); err != nil {
		t.Fatalf("read staging_apply_job_name: %v", err)
	}
	if stored != nil {
		t.Fatalf("stored staging_apply_job_name = %q, want null", *stored)
	}
}

// An agent's token holding the settings scope saves the delivery settings, attributed to the
// session its body names.
func TestAgentPutsDeliverySettingsWithItsActor(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewArchitectureSourceServer(t, apitest.DeliverySettingsGitHub())
	writer := testserver.PersonalTokenHolding(t, database, model.ScopeSettings)

	response := apitest.AgentRequest(t, handler, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo":             "acme/widgets",
		"deploy_workflow_path":    ".github/workflows/deploy.yml",
		"production_job_names":    []string{"widgets-release / widgets-release"},
		"pr_checks_workflow_path": ".github/workflows/pr-checks.yml",
		"population_authors":      []string{"octocat"},
		"actor":                   map[string]string{"kind": "session", "id": "agent-delivery-put"},
	}, writer)
	if response.Code != http.StatusOK {
		t.Fatalf("agent put delivery settings: status=%d body=%s", response.Code, response.Body.String())
	}
	var actorID string
	if err := database.Pool.QueryRow(t.Context(), `
		select updated_by->>'id' from delivery_settings where singleton
	`).Scan(&actorID); err != nil {
		t.Fatalf("read delivery settings actor: %v", err)
	}
	if actorID != "agent-delivery-put" {
		t.Fatalf("delivery settings actor = %q, want agent-delivery-put", actorID)
	}
}

func TestDeliverySettingsOwnerAccessRestoresRequestRole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	requests := storetest.Request(t, database)
	settings := delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, err := delivery.PutSettings(t.Context(), database.Pool, settings, actor); err != nil {
		t.Fatal(err)
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{
		Person: "alice", Session: "settings-reader", Sees: []string{"ALLOWED"}, HeldTo: "ALLOWED", Open: true,
	})
	undeclared := store.WithOwnerRules(ctx, "GET /undeclared", nil)
	if _, err := delivery.GetSettings(undeclared, requests.Pool); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared settings read = %v, want ErrOwnerRuleNotDeclared", err)
	}
	if _, err := delivery.PutSettings(undeclared, requests.Pool, settings, actor); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared settings write = %v, want ErrOwnerRuleNotDeclared", err)
	}
	ctx = store.WithOwnerRules(ctx, "settings behavior", []store.OwnerRule{
		delivery.OwnerReadsDeliverySettings, delivery.OwnerWritesDeliverySettings,
	})
	assertRawRefused := func(t *testing.T, ctx context.Context, q store.Queryer) {
		t.Helper()
		if tx, ok := q.(pgx.Tx); ok {
			probe, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Rollback(context.WithoutCancel(ctx))
			q = probe
		}
		var count int
		err := q.QueryRow(ctx, `select count(*) from delivery_settings`).Scan(&count)
		if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != "42501" || refused.Message != "permission denied for table delivery_settings" {
			t.Fatalf("raw settings read = %d (%v), want permission denied for table delivery_settings (SQLSTATE 42501)", count, err)
		}
	}
	assertRawRefused(t, ctx, requests.Pool)
	if _, err := requests.Pool.Exec(ctx, `
		insert into delivery_settings (singleton, deploy_repo, deploy_workflow_path, production_job_names,
			pr_checks_workflow_path, population_authors, updated_by)
		values (true, 'acme/forbidden', 'deploy.yml', '{release}', 'checks.yml', '{octocat}', '{"kind":"user","id":"alice"}')
		on conflict (singleton) do update set deploy_repo = excluded.deploy_repo
	`); err == nil {
		t.Fatal("raw settings write succeeded")
	} else if refused, ok := errors.AsType[*pgconn.PgError](err); !ok || refused.Code != "42501" {
		t.Fatalf("raw settings write = %v, want row-security refusal", err)
	}
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	first, err := delivery.GetSettings(ctx, tx)
	if err != nil || first.DeployRepo != "acme/widgets" {
		t.Fatalf("snapshot settings = %+v (%v), want acme/widgets", first, err)
	}
	apitest.AssertSnapshotSettings(t, ctx, tx, "ALLOWED", "alice", "settings-reader", "ALLOWED", true)
	assertRawRefused(t, ctx, tx)
	settings.DeployRepo = "acme/gadgets"
	if _, err := delivery.PutSettings(t.Context(), database.Pool, settings, actor); err != nil {
		t.Fatal(err)
	}
	second, err := delivery.GetSettings(ctx, tx)
	if err != nil || second.DeployRepo != "acme/widgets" {
		t.Fatalf("settings left their snapshot = %+v (%v), want acme/widgets", second, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.SeedExec(t, database, "delivery settings reconcile state", `
		update delivery_settings
		set last_event_at = now(), last_reconcile_at = now(), last_error = 'prior pass error'
		where singleton;
		insert into delivery_reconcile_progress (step, scope, through)
		values ('settings-owner-test', 'acme/gadgets', now())`)
	checked := false
	writeCtx := store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		checked = true
		apitest.AssertSnapshotSettings(t, ctx, tx, "ALLOWED", "alice", "settings-reader", "ALLOWED", true)
		assertRawRefused(t, ctx, tx)
		return nil
	})
	settings.ProductionJobNames = []string{"updated-release"}
	written, err := delivery.PutSettings(writeCtx, requests.Pool, settings, actor)
	if err != nil || !checked || written.DeployRepo != "acme/gadgets" ||
		!slices.Equal(written.ProductionJobNames, []string{"updated-release"}) {
		t.Fatalf("request settings write = %+v (%v), role checked=%t", written, err, checked)
	}
	if written.LastEventAt != nil || written.LastReconcileAt != nil || written.LastError != nil || written.UpdatedBy.ID != "alice" {
		t.Fatalf("settings write did not reset freshness and retain its author: %+v", written)
	}
	var progress int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_reconcile_progress`).Scan(&progress); err != nil || progress != 0 {
		t.Fatalf("settings write left reconcile progress = %d (%v), want none", progress, err)
	}
	read, err := delivery.GetSettings(ctx, requests.Pool)
	if err != nil || read.DeployRepo != "acme/gadgets" ||
		!slices.Equal(read.ProductionJobNames, []string{"updated-release"}) {
		t.Fatalf("request settings read = %+v (%v), want the committed update", read, err)
	}
	assertRawRefused(t, ctx, requests.Pool)
	var role string
	if err := requests.Pool.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("role after settings access = %q (%v), want %s", role, err, store.RequestRole)
	}
}

func TestDeliverySettingsRoutesKeepVisibilityAndWriteAuthorization(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.ArchitectureAppOptions(t, apitest.DeliverySettingsGitHub()))
	hidden := f.Project(t, "HIDDEN")
	f.MakePrivate(t, "HIDDEN")
	body := map[string]any{
		"deploy_repo": "acme/widgets", "deploy_workflow_path": "deploy.yml",
		"production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/PR-CHECKS.yml",
		"population_authors": []string{"octocat"},
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "/settings/delivery"
			written := f.Send(t, http.MethodPut, path, body, apitest.AccessFull)
			apitest.WantStatus(t, "full member writes operational settings", written, http.StatusOK)
			for _, login := range []string{apitest.AccessFull, apitest.AccessRestricted} {
				read := f.Send(t, http.MethodGet, path, nil, login)
				if login == apitest.AccessRestricted {
					if read.Code != http.StatusForbidden || apitest.GateRefusalOf(read).Code != "RESTRICTED_MEMBER" {
						t.Fatalf("settings as a limited member = %d %s, want 403 RESTRICTED_MEMBER", read.Code, read.Body)
					}
				} else {
					apitest.WantStatus(t, "authenticated settings reader "+login, read, http.StatusOK)
					got := apitest.DecodeBody[delivery.DeliverySettings](t, read)
					if got.DeployRepo != "acme/widgets" || got.DeployWorkflowPath != ".github/workflows/deploy.yml" ||
						got.PRChecksWorkflowPath != ".github/workflows/pr-checks.yml" {
						t.Fatalf("settings as %s = %+v, want the saved operational configuration", login, got)
					}
				}
				private := f.Send(t, http.MethodGet, prefix+"/issues/"+hidden, nil, login)
				apitest.WantStatus(t, "settings grant does not reveal a private issue", private, http.StatusNotFound)
			}
			body["production_job_names"] = []string{"forbidden-release"}
			refused := f.Send(t, http.MethodPut, path, body, apitest.AccessRestricted)
			apitest.WantStatus(t, "limited member cannot write deployment settings", refused, http.StatusForbidden)
			body["production_job_names"] = []string{"release"}
			after := f.Send(t, http.MethodGet, path, nil, apitest.AccessFull)
			apitest.WantStatus(t, "settings after limited write refusal", after, http.StatusOK)
			if got := apitest.DecodeBody[delivery.DeliverySettings](t, after); !slices.Equal(got.ProductionJobNames, []string{"release"}) {
				t.Fatalf("refused write changed settings: %+v", got)
			}
			anonymous := apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "")
			apitest.WantStatus(t, "anonymous settings reader", anonymous, http.StatusUnauthorized)
		})
	}
}
