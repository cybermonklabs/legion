//go:build onemachine

package singlenodetest

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func (s *scenario) adoptionDeliveryIncomplete(t *testing.T) {
	require.True(t, s.host)
	state := s.installationState(t)
	require.Equal(t, true, state["committed"])
	before := s.dispatchContainer(t)
	client := s.startSession(t)
	session := "adoption-incomplete-" + word(t)
	gate := s.roleExecutionProxy(t)
	mustDocker(t, "stop", "--time", "30", s.ids["role-service"])
	publication := "adoption-failed-send-" + word(t)
	answer := s.sendRole(t, client, session, "adoption-verification", publication, 0)
	require.NotEmpty(t, answer.Error)
	_, admitted := s.admission(t, session, publication)
	require.False(t, admitted)
	require.Empty(t, s.publicationCopies(t, publication))
	require.Zero(t, gate.executionsFor(publication))
	s.waitDispatch(t)
	require.Equal(t, before.State.StartedAt, s.dispatchContainer(t).State.StartedAt, "failed independent SEND interrupted healthy adopted Dispatch")
	require.Equal(t, state["updater"], s.installationState(t)["updater"])
	s.assertUpdater(t)
	s.evidence(t, "adoption-delivery-incomplete.json", map[string]any{
		"adoption_committed": true, "running_dispatch_image": before.Image, "public_delivery_verified": false,
		"send_error": answer.Error, "admission": false, "executor_requests": 0, "stored_copies": []string{}, "holder_receipts": 0,
		"healthy_dispatch_preserved": true, "updater": state["updater"],
	})
	mustDocker(t, "start", s.ids["role-service"])
	s.roleReady(t, readyBound)
	result := s.delivery(t, client, session, proofProject, "adoption-verified-"+word(t), "adoption-verified")
	s.evidence(t, "adoption-delivery-complete.json", map[string]any{"adoption_committed": true, "running_dispatch_image": before.Image, "actual_send": result})
}
