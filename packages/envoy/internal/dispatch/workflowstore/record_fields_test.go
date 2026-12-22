package workflowstore

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A step.recorded or plan.recorded payload embeds its record and names in changed the fields the
// write set (RecordFields of what PutStep or PutPlan set), so a reader matches changed against the
// record's fields: every name a write can state but project must be the JSON name of a field of
// model.StepRecord or model.PlanRecord. The writes below state every field their write type has,
// which the test checks too, so a field added to a write type is checked once a write states it.
func TestEveryNameARecordWriteChangesIsAFieldOfItsRecord(t *testing.T) {
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	commit := strings.Repeat("a", 40)
	fix := StepWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Project: new("LEG"), Task: new("default"), Kind: new(StepKindStep),
		Place: new(1), Role: new("implementer"), Type: new("fix"), Agent: new("omp"), Session: new("session-1"),
		Model: new("model-a"), SetModel: new("model-a"), Profile: new("rebuilt"), Generation: new(int64(1)),
		Answers: &[]StepAnswer{{Model: "model-a", Calls: 2}}, StartedAt: new(at), EndedAt: new(at.Add(time.Minute)),
		Result: new(ResultFailed), ReturnedTo: new(1), Report: new(uuid.NewString()),
		StartCommit: new(commit), EndCommit: new(commit), FixCheck: new("check-1"), FixChecks: []string{"check-1", "check-2"},
		Experiment:  &StepExperiment{Experiment: "exp", Variant: "a"},
		PullRequest: &StepPullRequest{Repo: "cybermonklabs/legion", Number: 9599},
	}
	retro := StepWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Task: new("default"), Kind: new(StepKindRetro), Place: new(0),
		Role: new("retro"), Generation: new(int64(1)), Rating: &StepRating{Rating: 4, Reason: "it held"},
	}
	requireEveryFieldStated(t, []any{fix, retro})
	for _, write := range []StepWrite{fix, retro} {
		_, stated, err := write.attributes()
		if err != nil {
			t.Fatalf("state the step write %+v: %v", write, err)
		}
		requireRecordFields(t, "model.StepRecord", reflect.TypeFor[model.StepRecord](), stated)
	}

	owner := PlanWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Project: new("LEG"), Source: new(PlanSourceOwner), Generation: new(int64(1)),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks:    []PlanTask{{ID: "default", Steps: []string{"implementer"}, Needs: &[]string{}}},
	}
	requireEveryFieldStated(t, []any{owner})
	defaulted := owner
	defaulted.Source, defaulted.Document = new(PlanSourceDefault), PlanDocument{}
	for _, write := range []PlanWrite{owner, defaulted} {
		_, stated, err := write.attributes()
		if err != nil {
			t.Fatalf("state the plan write %+v: %v", write, err)
		}
		requireRecordFields(t, "model.PlanRecord", reflect.TypeFor[model.PlanRecord](), stated)
	}
}

// requireEveryFieldStated fails t unless each field of the writes' type is set in one of them.
func requireEveryFieldStated(t *testing.T, writes []any) {
	t.Helper()
	of := reflect.TypeOf(writes[0])
	for index := range of.NumField() {
		if !slices.ContainsFunc(writes, func(write any) bool { return !reflect.ValueOf(write).Field(index).IsZero() }) {
			t.Errorf("no %s here states %s, so its name goes unchecked", of.Name(), of.Field(index).Name)
		}
	}
}

// requireRecordFields fails t unless RecordFields of stated is exactly the stated names, in their
// order, but project, which only the node holds, and each of them is the JSON name of a field of
// record. So a RecordFields that drops a field a write set, or keeps none, fails as surely as one
// that keeps a name no field of the record has.
func requireRecordFields(t *testing.T, name string, record reflect.Type, stated []attribute) {
	t.Helper()
	fields := []string{}
	for index := range record.NumField() {
		fields = append(fields, strings.Split(record.Field(index).Tag.Get("json"), ",")[0])
	}
	names, want := []string{}, []string{}
	for _, field := range stated {
		names = append(names, field.name)
		if field.name != AttributeProject {
			want = append(want, field.name)
		}
	}
	changed := RecordFields(names)
	if !slices.Equal(changed, want) {
		t.Errorf("RecordFields of %v = %v, want %v: every name the write set but project", names, changed, want)
	}
	for _, field := range changed {
		if !slices.Contains(fields, field) {
			t.Errorf("a write can name %q in changed, which is no field of %s: its fields are %v", field, name, fields)
		}
	}
}
