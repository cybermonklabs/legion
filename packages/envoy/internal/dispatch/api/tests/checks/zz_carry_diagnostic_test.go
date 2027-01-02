//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZCarryDiagnostic(t *testing.T) {
	fixture := testserver.NewSightFixture(t)
	rig := checkNodeRig{t: t, handler: fixture.Rig.Handler, database: fixture.Rig.Database, project: apitest.SightSeen, issue: fixture.Seen.Issue}
	requirement := rig.requirement(rig.issue)
	node := rig.check(rig.issue, "The command runs.", requirement, map[string]string{"negative_control": "Break the fixture and watch its check fail."})
	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", apitest.TwoChecks)
	apitest.WriteHeadOf(t, rig.database, apitest.MarksOwnRepo, 70, rig.issue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	rig.recorded(fixture.HiddenChild, apitest.ResultBody(node.Address, "pass", apitest.FormerA, map[string]any{"run": "DIAG node secret"}))
	rig.recorded(fixture.HiddenChild, apitest.ResultBody("k1", "pass", apitest.FormerA, map[string]any{"run": "DIAG block secret"}))
	apitest.WriteHeadOf(t, rig.database, apitest.MarksOwnRepo, 70, rig.issue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	for _, check := range []string{node.Address, "k1"} {
		carried := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/result-carries", map[string]any{
			"check": check, "carried_from": apitest.FormerA, "commit": apitest.FormerB, "reason": "The check's inputs stayed identical.",
		}, "alice")
		t.Logf("DIAG carry %s: status=%d", check, carried.Code)
	}
	rows, err := rig.database.Pool.Query(context.Background(), `select (to_jsonb(r) - 'observed' - 'screenshots' - 'actor')::text
		from check_results r where check_issue_key = $1 order by created_at, id`, rig.issue)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		t.Logf("DIAG row %s", row)
	}
	rows.Close()
	facts := func(when string) {
		var switched, limited, role string
		if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce((select string_agg(coalesce(turned_on_at::text, 'off'), ',') from row_security_switch), 'none'),
			(select count(*)::text from people where member_kind is distinct from 'full'), public.dispatch_role_for_build(1)`).Scan(&switched, &limited, &role); err != nil {
			t.Fatal(err)
		}
		t.Logf("DIAG %s: switch=%s limited=%s role_for_build_1=%s", when, switched, limited, role)
		for _, check := range []string{node.Address, "k1"} {
			response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+rig.issue+"/checks?check="+url.QueryEscape(check), nil, apitest.SightOutsider)
			t.Logf("DIAG %s: outsider reads %s: status=%d secret=%v results=%d", when, check, response.Code,
				strings.Contains(response.Body.String(), "secret"), strings.Count(response.Body.String(), `"verdict"`))
		}
	}
	facts("row security as the fixture leaves it")
	storetest.TurnRowSecurityOn(t, rig.database)
	facts("row security on")
	t.Error("DIAG: diagnostic only")
}
