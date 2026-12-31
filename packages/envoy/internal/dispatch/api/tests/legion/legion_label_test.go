//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestLegionAndALookAlikeLabelAreTwoLabels(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	t.Run("the daemon adds legion to an issue that carries LEG\u0130ON", func(t *testing.T) {
		issue := rig.Issue(t, []string{"LEG\u0130ON"}, "", "in_progress")
		added := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"labels_add": []string{"legion"},
		})
		if added.Code != http.StatusOK {
			t.Fatalf("add legion to %s with the daemon's broker token: status=%d body=%s, want 200",
				issue, added.Code, added.Body.String())
		}
		labels := apitest.IssueLabels(t, rig.Database, issue)
		if want := []string{"LEG\u0130ON", "legion"}; !slices.Equal(labels, want) {
			t.Fatalf("%s after legion was added: labels %q, want %q", issue, labels, want)
		}
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the read of %s: %v", issue, err)
		}
		defer tx.Rollback(t.Context())
		if managed, err := core.LegionManagedStatusForTest(t.Context(), tx, issue); err != nil || !managed {
			t.Errorf("%s carries legion: legionManagedStatus = %t, %v, want a Legion issue", issue, managed, err)
		}
	})
	t.Run("\u00c4 and \u00e4 are one label", func(t *testing.T) {
		issue := rig.Issue(t, []string{"\u00c4", "\u00e4"}, "", "")
		if got, want := apitest.IssueLabels(t, rig.Database, issue), []string{"\u00c4"}; !slices.Equal(got, want) {
			t.Errorf("%s made with the labels \u00c4 and \u00e4: labels %q, want %q", issue, got, want)
		}
	})
	t.Run("a person writes legion and LEG\u0130ON", func(t *testing.T) {
		issue := rig.Issue(t, nil, "", "")
		written := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
			"labels": []string{"legion", "LEG\u0130ON"},
		})
		if written.Code != http.StatusOK {
			t.Fatalf("write the labels legion and LEG\u0130ON on %s as a person: status=%d body=%s, want 200",
				issue, written.Code, written.Body.String())
		}
		if got, want := apitest.IssueLabels(t, rig.Database, issue), []string{"legion", "LEG\u0130ON"}; !slices.Equal(got, want) {
			t.Errorf("%s after the person's write: labels %q, want %q", issue, got, want)
		}
	})
}
