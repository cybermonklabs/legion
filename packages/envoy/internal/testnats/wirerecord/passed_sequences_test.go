//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// The B0 capture at f16a64086a0b (run 20261213T114625Z-f16a64086a0b-35ef): x0's listener durable
// stands at 15, sequence 16 is the step-19 sweep's take-over cursor write, which the durable's
// filters do not take, and each restart delivers the listener's wake at 17.
const passedSequencesFixture = "capture-20261213-f16a-b0"

const capturedListenerDurable = "consumer ENVOY_NOTIFICATIONS/listener-wire-capture"

func listenerDurableDifferences(differences []wirerecord.Difference) []wirerecord.Difference {
	var listener []wirerecord.Difference
	for _, difference := range differences {
		if difference.Where == capturedListenerDurable {
			listener = append(listener, difference)
		}
	}
	return listener
}

func TestAKeptDurableMayPassASequenceItsFilterDoesNotTake(t *testing.T) {
	t.Parallel()
	r := loadCapturedRestartFrom(t, passedSequencesFixture)
	if differences := listenerDurableDifferences(r.compare()); len(differences) != 0 {
		t.Fatalf("the listener durable passing the sweep's take-over write compared as %v", differences)
	}
}

func TestAPassedSequenceNeedsADeliveryOrAnUntakenSubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, want string
		change     func(*testing.T, *wirerecord.LeaderReads)
	}{
		{"a skipped sequence with no leader read", "passes message 16, which the head's transcript shows no delivery and +ACK of and no leader read shows",
			func(t *testing.T, stored *wirerecord.LeaderReads) {
				stored.Reads = stored.Reads[:len(stored.Reads)-1]
			}},
		{"a passed sequence its filter takes with no delivery", "passes message 16 on notifications.agent.ses_wire_holder, which its filter takes",
			func(t *testing.T, stored *wirerecord.LeaderReads) {
				last := &stored.Reads[len(stored.Reads)-1]
				var answer struct {
					Message struct {
						Subject string `json:"subject"`
						Seq     uint64 `json:"seq"`
					} `json:"message"`
				}
				if err := json.Unmarshal(last.Response, &answer); err != nil || answer.Message.Seq != 16 {
					t.Fatalf("the last stored read is not of sequence 16: %s", last.Response)
				}
				last.Response = json.RawMessage(strings.Replace(string(last.Response),
					fmt.Sprintf("%q", answer.Message.Subject), `"notifications.agent.ses_wire_holder"`, 1))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := loadCapturedRestartFrom(t, passedSequencesFixture)
			row.change(t, &r.starts.Stored)
			differences := listenerDurableDifferences(r.compare())
			if !strings.Contains(fmt.Sprint(differences), row.want) {
				t.Fatalf("%s compared as %v, want %q", row.name, differences, row.want)
			}
		})
	}
}

func TestStoredTimePathsListEveryTimeOfTheStoredMessages(t *testing.T) {
	t.Parallel()
	r := loadCapturedRestartFrom(t, passedSequencesFixture)
	var listed []string
	for _, path := range wirerecord.StoredTimePaths(r.starts.Stored) {
		listed = append(listed, path.Subject+" "+path.Path)
	}
	for _, want := range []string{
		"notifications.dispatch.project.WIRE.project.created $.payload.created_at",
		"notifications.dispatch.project.WIRE.project.created $.payload.payload.created_at",
		"notifications.dispatch.issue.WIRE-1.issue.created $.payload.payload.updated_at",
		"notifications.dispatch.server.started $.payload.started_at",
	} {
		if !slices.Contains(listed, want) {
			t.Errorf("the stored time paths %q do not list %s", listed, want)
		}
	}
}
