package delivery

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

func receiptStatusBody(sha, name, state string, at time.Time) string {
	id := 77001
	if state == "failure" {
		id = 77002
	}
	return fmt.Sprintf(`{"id":%d,"sha":%q,"context":%q,"state":%q,"created_at":%q,"repository":{"id":%d,"full_name":%q}}`,
		id, sha, name, state, githubTime(at), repairRepoID, repairRepo)
}

func hasReceiptGap(h cievents.Head, name string) bool {
	return slices.ContainsFunc(h.Missing, func(g cievents.Gap) bool { return g.Reason == cievents.GapCICopyNotApplied && g.Name == name })
}

func TestCIReceiptBeyondReceiptRetentionDoesNotInventAnObject(t *testing.T) {
	t.Parallel()
	rig := newDedicatedRepairRig(t)
	rig.startDedicated()()
	sha := repairSHA(98)
	rig.openHead(98, sha)
	run := runSeed{id: 981, suite: 1981, sha: sha, status: "completed", conclusion: "failure", at: time.Now().UTC()}
	raw, item := rig.copyWithReceipt(contracts.GithubCheckRun, "whole-window-lost", run.delivery("completed"))
	receipt := rig.publishReceipt(item)
	rig.expireCopies(raw)
	if _, err := rig.js.GetMsg(cievidence.ReceiptsStream, receipt); err != nil {
		t.Fatalf("the receipt must outlive the raw copy: %v", err)
	}
	rig.expireStream(cievidence.ReceiptsStream, receipt)
	defer rig.startDedicated()()
	run.id, run.sha = 982, repairSHA(96)
	rig.deliver(contracts.GithubCheckRun, "resumption-wake", run.delivery("completed"))
	rig.pass(time.Now().Add(25 * time.Hour))
	if head := rig.head(sha); head.Known || len(rig.paths()) != 0 {
		t.Fatalf("out-of-window object became known or was fetched: %+v, %v", head, rig.paths())
	}
}
