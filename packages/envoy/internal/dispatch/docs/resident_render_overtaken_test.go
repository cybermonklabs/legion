//go:build testhooks

package docs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

//nolint:paralleltest // countRenders installs documentRenders.
func TestAResidentReadAfterACommitTakesNoRenderingOfTheVersionBefore(t *testing.T) {
	const agent = "The agent changed the target."
	const browser = "The browser then changed the agent's target."
	prose := residentLead + proseFixture100KiB(t)
	service, id := newResidentReadService(t, prose)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	blockID := residentTargetBlockID(t, peer)
	if err := joinedWrite(service, applyOps(service, id, reuseAgent,
		model.EditOp{Op: "replace", Find: residentTarget, With: agent})); err != nil {
		t.Fatal(err)
	}
	renders := countRenders(t)
	residentReadOracle(t, strings.Replace(prose, residentTarget, agent, 1), blockID).check(t, service, id)
	if rendered := len(renders()); rendered != 0 {
		t.Fatalf("the reads of the agent's version rendered %d times, want 0: the room kept no rendering of that version, so nothing here could take a stale one", rendered)
	}
	release := holdPeerEdit(t, service, id, &service.beforeObserveUpdate, replaceRun(agent, browser))
	defer release()
	residentReadOracle(t, strings.Replace(prose, residentTarget, browser, 1), blockID).check(t, service, id)
}
