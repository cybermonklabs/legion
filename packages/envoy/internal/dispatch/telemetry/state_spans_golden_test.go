package telemetry_test

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

func TestTheStateSpansAreWhatTheDaemonsFrozenMessagesMean(t *testing.T) {
	const (
		admitted    = "a root is admitted"
		launching   = "the root's architect claim is launching"
		working     = "the root's architect claim is working"
		waits       = "the root waits on a person"
		answered    = "the person answers the root"
		regranted   = "the root's slot is released for a wait and granted again in one transaction"
		unrecorded  = "a claim is launching on an issue the daemon does not record"
		planStep    = "the root starts a step of a role its plan defines"
		stillStands = "no later step"
	)
	store := migratedStore(t)
	stepAt := sendStateEventsGolden(t, store)
	stepAt[""] = stillStands
	named := func(at string) string {
		if step, ok := stepAt[at]; ok {
			return step
		}
		return at
	}
	for _, field := range []struct {
		name, spans, says string
		want              []string
	}{
		{"phase", "field = 'phase'", "if(role = '' OR value = 'step', value, concat(value, ' of the ', role))", []string{
			frozenSpan("LEGION-1", "admitted of the architect", admitted, waits),
			frozenSpan("LEGION-1", "awaiting_person", waits, planStep),
			frozenSpan("LEGION-1", "step", planStep, stillStands),
			frozenSpan("LEGION-7", "unrecorded", unrecorded, stillStands),
		}},
		{"slot", "field = 'slot'", "value", []string{
			frozenSpan("LEGION-1", "held", admitted, regranted),
			frozenSpan("LEGION-1", "held", regranted, stillStands),
		}},
		{"claim", "field = 'claim'", "concat(value, ' of the ', role)", []string{
			frozenSpan("LEGION-1", "starting of the architect", launching, working),
			frozenSpan("LEGION-1", "running of the architect", working, stillStands),
			frozenSpan("LEGION-7", "starting of the architect", unrecorded, stillStands),
		}},
		{"stepRole", "field = 'phase' AND value = 'step'", "role", []string{
			frozenSpan("LEGION-1", "checker", planStep, stillStands),
		}},
		{"waitingOn", "field = 'waitingOn'", "'a wait'", []string{
			frozenSpan("LEGION-1", "a wait", waits, answered),
			frozenSpan("LEGION-1", "a wait", answered, planStep),
		}},
		{"waitingOn.kind", "field = 'waitingOn'", "value", []string{
			frozenSpan("LEGION-1", "ask", waits, answered),
			frozenSpan("LEGION-1", "ask", answered, planStep),
		}},
	} {
		t.Run(field.name, func(t *testing.T) {
			answer := timelineRows(t, store, "SELECT issue_key, "+field.says+", toString(started_at), ifNull(toString(ended_at), '') "+
				"FROM events.issue_state_spans WHERE project = 'LEGION' AND "+field.spans+" ORDER BY issue_key, started_at, role")
			var got []string
			for line := range strings.Lines(answer) {
				columns := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
				if len(columns) != 4 {
					t.Fatalf("the spans of %s: read %q, want four columns", field.name, line)
				}
				got = append(got, frozenSpan(columns[0], columns[1], named(columns[2]), named(columns[3])))
			}
			if len(got) == 0 {
				got = []string{"no span"}
			}
			if !slices.Equal(got, field.want) {
				t.Errorf("events.issue_state_spans does not read %s as the daemon's frozen messages carry it; its spans are\n%s\nwant\n%s",
					field.name, strings.Join(got, "\n"), strings.Join(field.want, "\n"))
			}
		})
	}
}

func frozenSpan(issue, says, from, to string) string {
	return fmt.Sprintf("%s %q from %q to %q", issue, says, from, to)
}

func sendStateEventsGolden(t *testing.T, store *telemetrytest.Store) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(stateEventsGolden)
	if err != nil {
		t.Fatalf("read the daemon's state lane golden: %v", err)
	}
	var golden struct {
		Steps []struct {
			Name     string            `json:"name"`
			Messages []json.RawMessage `json:"messages"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the daemon's state lane golden: %v", err)
	}
	stepAt := map[string]string{}
	for _, step := range golden.Steps {
		for _, message := range step.Messages {
			var envelope contracts.Envelope
			if err := json.Unmarshal(message, &envelope); err != nil {
				t.Fatalf("decode an envelope of the golden step %q: %v", step.Name, err)
			}
			var payload struct {
				At time.Time `json:"at"`
			}
			if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
				t.Fatalf("decode the state message of the golden step %q: %v", step.Name, err)
			}
			stepAt[payload.At.Format("2006-01-02 15:04:05.000")] = step.Name
			telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "stored", Subject: envelope.Topic, Body: message, Path: step.Name})
		}
	}
	store.Settle(t)
	return stepAt
}
