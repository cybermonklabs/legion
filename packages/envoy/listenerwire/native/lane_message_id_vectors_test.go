//go:build natslive

// The lane message id vectors, packages/contracts/fixtures/envoy-native/lane-message-id.json,
// which src/lane-message-id.test.ts runs too.

package native_test

import (
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each Nats-Msg-Id is allowed on its lane subject exactly when its vector says.
func TestLaneMessageIDAllowedVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Vectors []struct {
			LaneSubject string `json:"lane_subject"`
			MsgID       string `json:"msg_id"`
			Allowed     bool   `json:"allowed"`
		} `json:"vectors"`
	}
	readVectors(t, "lane-message-id", &vectors)
	atLeast(t, "lane message id vectors", len(vectors.Vectors), 27)
	for _, vector := range vectors.Vectors {
		if got := native.LaneMessageIDAllowed(vector.LaneSubject, vector.MsgID); got != vector.Allowed {
			t.Errorf("LaneMessageIDAllowed(%q, %q) = %t, want %t", vector.LaneSubject, vector.MsgID, got, vector.Allowed)
		}
	}
}

// A subject of no lane takes no id form.
func TestASubjectOfNoLaneTakesNoLaneMessageID(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"notifications.agent._.ses_a", "notifications.envoy.kept.session.INFRA.ses_a"} {
		for _, form := range []string{"brokerwake", "notice.kept", "notice.catchup"} {
			if id := form + ".0123456789abcdef0123456789abcdef"; native.LaneMessageIDAllowed(subject, id) {
				t.Errorf("LaneMessageIDAllowed(%q, %q) = true, want false", subject, id)
			}
		}
	}
}
