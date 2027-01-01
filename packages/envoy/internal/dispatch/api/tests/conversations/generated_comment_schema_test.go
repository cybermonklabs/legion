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
func TestAnOutageGeneratedCommentTwoInstallsOvertakeIsStoredOnceWithItsEffect(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	rig := testserver.NewOutageRig(t)
	first := rig.Send(t, uuid.NewString(), apitest.OutageJoin(1, 1, "first obligation", "first failure"))
	if first.Code != http.StatusOK {
		t.Fatalf("first outage=%d %s", first.Code, first.Body.String())
	}
	created := apitest.DecodeBody[core.LegionOutageRecordForTest](t, first)
	stored := func() (comments, effects, events int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select (select count(*) from comments where issue_key = $1),
			       (select count(*) from core_outage_effects where item = 1),
			       (select count(*) from events where issue_key = $1 and type = 'comment.created')`, created.Issue).Scan(&comments, &effects, &events); err != nil {
			t.Fatal(err)
		}
		return comments, effects, events
	}
	comments, effects, events := stored()
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	response := rig.Send(t, uuid.NewString(), apitest.OutageJoin(1, 2, "second obligation", "second failure"))
	if response.Code != http.StatusOK {
		t.Fatalf("overtaken outage=%d %s, want 200", response.Code, response.Body.String())
	}
	if got := checks.Load(); got < 3 {
		t.Fatalf("the outage reached %d commit checks, want a third attempt after its second install", got)
	}
	if gotComments, gotEffects, gotEvents := stored(); gotComments != comments+1 || gotEffects != effects+1 || gotEvents != events+1 {
		t.Fatalf("comments=%d effects=%d comment events=%d, want one more of each than %d, %d and %d", gotComments, gotEffects, gotEvents, comments, effects, events)
	}
}
