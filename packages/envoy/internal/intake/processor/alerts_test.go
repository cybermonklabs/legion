//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// faultyPublisher refuses for good (bus.ErrRefused) or fails each envelope whose dedupe key it
// names, and publishes every other as the publisher under it does.
type faultyPublisher struct {
	under            processor.Publisher
	refused, failing map[string]bool
}

func (p *faultyPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	switch {
	case p.refused[item.DedupeKey]:
		return fmt.Errorf("%w: the envelope's subject is one NATS does not accept", bus.ErrRefused)
	case p.failing[item.DedupeKey]:
		return errors.New("the bus did not answer")
	}
	return p.under.PublishEachWithin(ctx, item, published)
}

// refusingFold is a fold that refuses every CI record and every CI suite record for good.
type refusingFold struct{}

func (refusingFold) Record(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return "", fmt.Errorf("%w: the record is past its bound", bus.ErrTooLarge)
}

func (refusingFold) RecordSuite(context.Context, contracts.CIObservation) (cistore.Decision, error) {
	return "", fmt.Errorf("%w: the suite record is past its bound", bus.ErrTooLarge)
}

// actionsSuite is a completed check suite of GitHub Actions, the one App whose suite the fold
// takes (contracts.GithubSuiteCanHold), on a pull request.
func actionsSuite(t testing.TB) []byte {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(intaketest.GitHubFixture(t, "check-suite-first.json"), &body))
	body["check_suite"].(map[string]any)["app"].(map[string]any)["id"] = json.Number(contracts.GithubActionsAppID)
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	return encoded
}

// Each of the six failures of R7 is logged through slog as one JSON line in the listener's words:
// its first failure for a delivery in the process at ERROR, and each later failure of the same
// delivery at WARN, so a step tried again raises no alert each time (ip-v-alerts). The test makes
// each failure once, then again for the same delivery by a copy the receiver stores again after
// the intake stream's duplicate window, while the processor's clock holds still so no step is
// tried again in between. It gives the processor a slog JSON logger on a buffer, points the log
// package's output at the same buffer for its run, decodes every line of the buffer as JSON, and
// passes only when each phrase is logged exactly twice, at ERROR and then at WARN, with the
// delivery, the route and the error. Not parallel: it points the log package's output, which the
// whole process shares, at its buffer.
func TestTheProcessorLogsEachAlertLineOnceAtErrorThenWarn(t *testing.T) {
	window := time.Second
	rig := proctest.NewRig(t, intaketest.DuplicateWindow(window))
	previous := log.Writer()
	log.SetOutput(rig.Logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	refusedGitHub := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000001101")
	failedGitHub := twoEnvelopes(t, "a1d2c3e4-0000-4000-8000-000000001102")
	refusedSlack, failedSlack := "Ev0ALERTREFUSED", "Ev0ALERTFAILED"
	ciRun := githubDelivery{event: ciEvent, id: "a1d2c3e4-0000-4000-8000-000000001103", body: intaketest.GitHubFixture(t, ciFixture)}
	ciSuite := githubDelivery{event: "check_suite", id: "a1d2c3e4-0000-4000-8000-000000001104", body: actionsSuite(t)}
	faulty := &faultyPublisher{
		refused: map[string]bool{"github." + refusedGitHub.id: true, "slack." + refusedSlack: true},
		failing: map[string]bool{"github." + failedGitHub.id: true, "slack." + failedSlack: true},
	}
	rig.StartProcessor(t, proctest.ProcessorSetup{
		Clock: clocktest.New(time.Now()),
		CI:    refusingFold{},
		Publisher: func(under processor.Publisher) processor.Publisher {
			faulty.under = under
			return faulty
		},
	})
	cases := []struct {
		phrase   string
		route    delivery.Route
		senderID string
		send     func(at *intaketest.Receiver) int
	}{
		{"github publish refused", delivery.GitHub, refusedGitHub.id, func(at *intaketest.Receiver) int { return send(t, at, refusedGitHub) }},
		{"github publish failed", delivery.GitHub, failedGitHub.id, func(at *intaketest.Receiver) int { return send(t, at, failedGitHub) }},
		{"github ci record refused", delivery.GitHub, ciRun.id, func(at *intaketest.Receiver) int { return send(t, at, ciRun) }},
		{"github ci suite record refused", delivery.GitHub, ciSuite.id, func(at *intaketest.Receiver) int { return send(t, at, ciSuite) }},
		{"slack publish refused", delivery.Slack, refusedSlack, func(at *intaketest.Receiver) int {
			return sendSlack(t, at, slackBody(t, refusedSlack), time.Now())
		}},
		{"slack publish failed", delivery.Slack, failedSlack, func(at *intaketest.Receiver) int {
			return sendSlack(t, at, slackBody(t, failedSlack), time.Now())
		}},
	}
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	for _, round := range []struct {
		name  string
		lines int
	}{
		{"the first failure", 1},
		{"the same delivery's later failure", 2},
	} {
		for _, c := range cases {
			requireStored(t, c.send(at), c.phrase+", "+round.name)
		}
		for _, c := range cases {
			testwait.Until(t, fmt.Sprintf("%d %q lines", round.lines, c.phrase), func() (int, bool) {
				n := len(intaketest.LinesOf(t, rig.Logs, c.phrase))
				return n, n >= round.lines
			})
		}
		afterTheWindow(window)
	}

	written := rig.Logs.String()
	var lines []map[string]any
	for line := range strings.Lines(written) {
		var decoded map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &decoded), "a line that is not one JSON object: %q", line)
		lines = append(lines, decoded)
	}
	for _, c := range cases {
		var got []map[string]any
		for _, line := range lines {
			if line["msg"] == c.phrase {
				got = append(got, line)
			}
		}
		require.Len(t, got, 2, "%q was logged %d times, want once at ERROR and once at WARN", c.phrase, len(got))
		for i, level := range []string{"ERROR", "WARN"} {
			require.Equal(t, level, got[i]["level"], "the %d. %q line's level", i+1, c.phrase)
			require.Equal(t, c.senderID, got[i]["delivery"], "the %q line's delivery", c.phrase)
			require.Equal(t, string(c.route), got[i]["route"], "the %q line's route", c.phrase)
			require.NotEmpty(t, got[i]["error"], "the %q line names no error", c.phrase)
		}
	}
	for _, line := range lines {
		msg, _ := line["msg"].(string)
		if (strings.HasPrefix(msg, "github ") || strings.HasPrefix(msg, "slack ")) &&
			(strings.HasSuffix(msg, " refused") || strings.HasSuffix(msg, " failed")) {
			require.Contains(t, []string{cases[0].phrase, cases[1].phrase, cases[2].phrase, cases[3].phrase, cases[4].phrase, cases[5].phrase}, msg,
				"a failure line outside the six: %v", line)
		}
	}
}
