//go:build testhooks

package issuestate_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestABacklogNotifiesARunningRowBeneathAnUnlabelledIntermediateOfItsOwnProject is review finding
// B1 at f16ced5b. The shape is one project: root R (legion, in progress), its child I (in
// progress, no legion label), and I's child G (legion, in progress). I's daemon never records I, so
// admission records G as a tree of its own with a missing parent, and the daemon's walk from R,
// which joins only through recorded rows, never reaches G. Dispatch counts G as covered by R's
// own-project path and sends it no notice, so a backlog of R leaves G running.
//
// The test asserts G gets exactly one notice, by R, with cause backlog. It is red while the walk
// counts G as covered, and turns green once every open descendant gets a notice. What I gets is
// logged, not asserted.
func TestABacklogNotifiesARunningRowBeneathAnUnlabelledIntermediateOfItsOwnProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	root := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
	middle := rig.IssueIn(t, apitest.BrokerTestProject, root, "in_progress")
	beneath := rig.IssueIn(t, apitest.BrokerTestProject, middle, "in_progress", "legion")

	for _, premise := range []struct {
		name, key string
		legion    bool
	}{
		{"root", root, true},
		{"unlabelled intermediate", middle, false},
		{"running grandchild", beneath, true},
	} {
		if got := rig.IssueStatus(t, premise.key); got != "in_progress" {
			t.Fatalf("premise: %s (%s) stands %s, want in_progress", premise.key, premise.name, got)
		}
		read := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+premise.key, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("premise: read %s (%s): status=%d body=%s", premise.key, premise.name, read.Code, read.Body.String())
		}
		if labels := apitest.DecodeBody[model.Issue](t, read).Labels; core.CarriesLegionForTest(labels) != premise.legion {
			t.Fatalf("premise: %s (%s) carries the labels %v, want the legion label %t",
				premise.key, premise.name, labels, premise.legion)
		}
	}
	if notices := stopNotices(t, rig); len(notices) != 0 {
		t.Fatalf("premise: the shape already holds stop notifications %+v, want none before the stop", notices)
	}

	rig.MoveAsPerson(t, root, "backlog")

	var onMiddle, others []stoppedEvent
	for _, notice := range stopNotices(t, rig) {
		if notice.issue == middle {
			onMiddle = append(onMiddle, notice)
			continue
		}
		others = append(others, notice)
	}
	t.Logf("MEASURED: the backlog of %s wrote %d notices on the unlabelled intermediate %s: %+v",
		root, len(onMiddle), middle, onMiddle)
	t.Logf("MEASURED: the backlog of %s notified %v besides %s", root, reachedBy(others), middle)
	checkBacklogNotices(t, root, others,
		stopNoticeCase{name: "running_row_beneath_unlabelled_intermediate", want: map[string]int{beneath: 1}},
	)
}
