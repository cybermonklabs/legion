package topology_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

func TestSubjectCountUsesTheFirstAvailableBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		store topology.Store
		want  string
	}{
		{"message limit before stated subjects", topology.Store{
			Stream:   &nats.StreamConfig{Name: "COUNTED", MaxMsgs: 7},
			Subjects: &topology.Number{Value: "11", Source: "stated subjects"},
		}, "7"},
		{"stated subjects before measured subjects", topology.Store{
			Stream:   &nats.StreamConfig{Name: "STATED"},
			Subjects: &topology.Number{Value: "11", Source: "stated subjects"},
			Measured: &topology.MeasuredStore{Subjects: 3},
		}, "11"},
		{"measured subjects at ten times", topology.Store{
			Stream:   &nats.StreamConfig{Name: "MEASURED"},
			Measured: &topology.MeasuredStore{Subjects: 3},
		}, "30"},
		{"rate above measured subjects", topology.Store{
			Stream:   &nats.StreamConfig{Name: "RATE"},
			Measured: &topology.MeasuredStore{Subjects: 3},
			Sizing: &topology.Sizing{Terms: []topology.Term{{
				Size: topology.Number{Value: "10", Source: "record bound"},
				Rate: &topology.Rate{Number: topology.Number{Value: "2", Source: "rate bound"}, Basis: topology.Today},
				Hold: &topology.Number{Value: "5", Source: "retention bound"},
			}}},
		}, "100"},
		{"byte limit divided by mean record size", topology.Store{
			Stream: &nats.StreamConfig{Name: "MEAN", MaxBytes: 101},
			Sizing: &topology.Sizing{Terms: []topology.Term{
				{Size: topology.Number{Value: "10", Source: "record bound"}, Count: &topology.Number{Value: "2", Source: "population bound"}},
				{Size: topology.Number{Value: "30", Source: "record bound"}, Count: &topology.Number{Value: "2", Source: "population bound"}},
			}},
		}, "6"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.store.SubjectCount(); got.Value != row.want || got.Source == "" {
				t.Fatalf("SubjectCount = %+v, want %s with its source", got, row.want)
			}
		})
	}
}

func TestSubjectCountNamesAnOwedPopulation(t *testing.T) {
	t.Parallel()
	row := topology.Store{
		Stream: &nats.StreamConfig{Name: "OWED"},
		Sizing: &topology.Sizing{Terms: []topology.Term{{
			What:  "records",
			Size:  topology.Number{Value: "10", Source: "record bound"},
			Count: &topology.Number{Owed: "INFRA-8538: retained record population"},
		}}},
	}
	if got := row.SubjectCount(); got.Value != "0" || !strings.Contains(got.Owed, "INFRA-8538: retained record population") {
		t.Fatalf("SubjectCount = %+v, want the unmeasured population owed, not a guessed bound", got)
	}
}
