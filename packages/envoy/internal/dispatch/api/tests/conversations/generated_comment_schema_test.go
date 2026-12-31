//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnOutageGeneratedCommentRollsBackWithItsEffectAcrossTwoInstalls(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewOutageRig(t)
	first := rig.Send(t, uuid.NewString(), apitest.OutageJoin(1, 1, "first obligation", "first failure"))
	if first.Code != http.StatusOK {
		t.Fatalf("first outage=%d %s", first.Code, first.Body.String())
	}
	created := apitest.DecodeBody[core.LegionOutageRecordForTest](t, first)
	var before int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from events where issue_key = $1`, created.Issue).Scan(&before); err != nil {
		t.Fatal(err)
	}
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := rig.Send(t, uuid.NewString(), apitest.OutageJoin(1, 2, "second obligation", "second failure"))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("overtaken outage=%d %s, want 503", response.Code, response.Body.String())
	}
	var comments, effects, after int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments where issue_key = $1),
		       (select count(*) from core_outage_effects where item = 1),
		       (select count(*) from events where issue_key = $1)`, created.Issue).Scan(&comments, &effects, &after); err != nil {
		t.Fatal(err)
	}
	if comments != 1 || effects != 1 || after != before {
		t.Fatalf("comments=%d effects=%d events=%d, want 1, 1, %d", comments, effects, after, before)
	}
}
