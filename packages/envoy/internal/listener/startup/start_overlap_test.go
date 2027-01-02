package startup

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
)

const overlapText = "subjects overlap with an existing stream"

func TestAStartStepWhoseSubjectsAnotherStreamHoldsWaitsAndNamesWhatItOpens(t *testing.T) {
	t.Parallel()
	const connectLine = "notification stream refused because another stream holds its subjects; retrying"
	overlap := &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10065, Description: overlapText}
	for _, row := range []struct {
		opens      string
		step       func(*Start) Step
		answer     error
		class      startClass
		line       string
		key, named string
	}{
		{opens: "ENVOY_NOTIFICATIONS", step: (*Start).ConnectStep, answer: overlap, class: classSubjectsOverlap, line: connectLine, key: "stream", named: "ENVOY_NOTIFICATIONS"},
		{opens: "KV_envoy_ci_state", step: func(start *Start) Step {
			return start.storeStep("CI store", []string{bus.CIStateBucket}, &storeTry{})
		}, answer: overlap, class: classSubjectsOverlap, line: "CI store open failed; retrying", key: "buckets", named: "envoy_ci_state"},
		{opens: "KV_envoy_dpop_proofs", step: func(start *Start) Step {
			return start.spentProofStep(&stepConn{})
		}, answer: overlap, class: classSubjectsOverlap, line: "spent-proof bucket open failed; retrying", key: "bucket", named: "envoy_dpop_proofs"},
	} {
		t.Run(row.opens, func(t *testing.T) {
			t.Parallel()
			logs := &cmdtest.LockedBuffer{}
			step := row.step(New(Config{Logger: logging.NewWithWriter("test", logs), Replicas: 1}))
			refusal := fmt.Errorf("%s create: %w", row.opens, row.answer)
			if got := step.classify(refusal).class; got != row.class {
				t.Fatalf("classify(%v) = %d, want %d", refusal, got, row.class)
			}
			fake := clocktest.New(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
			fake.MoveAtEachArm(t)
			step.Clock = fake
			waits := []string{"1s", "2s", "4s", "8s", "16s", "30s", "30s"}
			tries := 0
			opened := Run(step, func() (string, error) {
				tries++
				if tries <= len(waits) {
					return "", refusal
				}
				return "opened", nil
			})
			if opened != "opened" || tries != len(waits)+1 {
				t.Fatalf("the start returned %q after %d tries, want what try %d opened", opened, tries, len(waits)+1)
			}
			refusals := parttest.Lines(logs.String(), row.line, map[string]any{"level": "ERROR", row.key: row.named})
			if len(refusals) != len(waits) {
				t.Fatalf("the start logged %d %q lines at ERROR naming %s for %d refusals, want one each:\n%s", len(refusals), row.line, row.named, len(waits), logs.String())
			}
			for i, wait := range waits {
				text := fmt.Sprint(refusals[i]["error"])
				if refusals[i]["retry_in"] != wait || !strings.Contains(text, row.opens) || !strings.Contains(text, overlapText) {
					t.Fatalf("refusal %d = %v, want retry_in %s and an error that names %s and the server's text", i+1, refusals[i], wait, row.opens)
				}
			}
		})
	}
}

func TestAConnectAnsweredThatAnotherStreamHoldsItsSubjectsReportsNoRefusedCredential(t *testing.T) {
	t.Parallel()
	start := New(Config{Logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{}), Replicas: 1})
	start.refused(errors.New("nats: Authorization Violation"))
	fake := clocktest.New(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	step := start.ConnectStep()
	step.Clock = fake
	tries := 0
	Run(step, func() (struct{}, error) {
		tries++
		if tries == 1 {
			return struct{}{}, &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10065, Description: overlapText}
		}
		if refusal, refused := start.CredentialRefusal(); refused {
			t.Errorf("after an answer from the stream the start still reports the refused credential %q", refusal)
		}
		return struct{}{}, nil
	})
}
