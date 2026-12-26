//go:build natslive

package listenerwire_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

const wakeKeyValueMaxBytes = 4099

// TestTheLargestFanoutWakeEncodesWithinItsStatedBytes holds that a wake key's value with every
// field at its longest, a session id of NativeSessionIDMaxBytes, a stream identity of
// StreamIDMaxBytes and FanoutWakeProjectsMax owed wakes, each a project key of ProjectKeyMaxBytes,
// the kind followed_topic and a sequence of JSONSequenceMax, encodes to exactly FanoutWakeMaxBytes,
// within the value bytes of envoy_fanout's wake-key capacity row, rB(90, 597, 4,099); and that one
// wake more, a session id one byte longer, a project named twice and projects out of order are
// refused.
func TestTheLargestFanoutWakeEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	wakes := func(n int) []listenerwire.FanoutOwedWake {
		out := make([]listenerwire.FanoutOwedWake, n)
		for i := range out {
			out[i] = listenerwire.FanoutOwedWake{Project: fmt.Sprintf("P%09d", i), Kind: listenerwire.FanoutWakeKindFollowedTopic, SourceSeq: maximalSeq}
		}
		return out
	}
	wake := listenerwire.FanoutWake{Session: maximalSessionID, SourceStreamID: maximalStreamID, Wakes: wakes(listenerwire.FanoutWakeProjectsMax)}
	size := fanoutEncodedSize(t, wake)
	t.Logf("the largest wake key value encodes to %d bytes", size)
	if size != listenerwire.FanoutWakeMaxBytes {
		t.Errorf("the largest wake key value encodes to %d bytes, want FanoutWakeMaxBytes = %d", size, listenerwire.FanoutWakeMaxBytes)
	}
	if listenerwire.FanoutWakeMaxBytes > wakeKeyValueMaxBytes {
		t.Errorf("FanoutWakeMaxBytes = %d, past the wake-key row's %d value bytes", listenerwire.FanoutWakeMaxBytes, wakeKeyValueMaxBytes)
	}
	more := wake
	more.Wakes = wakes(listenerwire.FanoutWakeProjectsMax + 1)
	requireFanoutRefused(t, "a wake key value with one wake past FanoutWakeProjectsMax", more)
	longer := wake
	longer.Session += "s"
	requireFanoutRefused(t, "a wake key value whose session id is one byte past its bound", longer)
	twice := wake
	twice.Wakes = slices.Clone(wake.Wakes[:2])
	twice.Wakes[1].Project = twice.Wakes[0].Project
	requireFanoutRefused(t, "a wake key value that names a project twice", twice)
	reversed := wake
	reversed.Wakes = []listenerwire.FanoutOwedWake{wake.Wakes[1], wake.Wakes[0]}
	requireFanoutRefused(t, "a wake key value whose projects are out of order", reversed)
}

// TestAFanoutWakeRefusesASessionIDThatIsNotOne holds that a wake key's session is a session id of
// the native path (native.ValidNativeSessionID), not any text: a session id of every character
// that path allows round-trips, and each text that is no such id, with a dot, a space, a wildcard,
// a non-ASCII letter, a control character or nothing at all, is refused by the encoder and the
// decoder, which names the session field.
func TestAFanoutWakeRefusesASessionIDThatIsNotOne(t *testing.T) {
	t.Parallel()
	wake := func(session string) listenerwire.FanoutWake {
		return listenerwire.FanoutWake{Session: session, SourceStreamID: "src-1", Wakes: []listenerwire.FanoutOwedWake{{Project: "INFRA", Kind: listenerwire.FanoutWakeKindAgentMessage, SourceSeq: 7}}}
	}
	good := wake("ses_A-z/0=9")
	raw, err := listenerwire.EncodeFanout(good)
	if err != nil {
		t.Fatalf("a wake key of the session id %q is refused: %v", good.Session, err)
	}
	back, err := listenerwire.DecodeFanout[listenerwire.FanoutWake](raw)
	if err != nil || back.Session != good.Session {
		t.Fatalf("a wake key of the session id %q decodes to %+v, %v", good.Session, back, err)
	}
	for _, session := range []string{"ses.a1", "ses a1", "ses*", "ses>", "séance", "ses\u0007", ""} {
		requireFanoutRefused(t, fmt.Sprintf("a wake key of the session %q", session), wake(session))
		text, err := json.Marshal(session)
		if err != nil {
			t.Fatal(err)
		}
		value := strings.Replace(string(raw), `"`+good.Session+`"`, string(text), 1)
		if _, err := listenerwire.DecodeFanout[listenerwire.FanoutWake]([]byte(value)); err == nil {
			t.Errorf("the wake key %s decodes", value)
		} else if !strings.Contains(err.Error(), "session") {
			t.Errorf("the wake key %s is refused with %q, which does not name the session field", value, err)
		}
	}
}
