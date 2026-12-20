package workflowstore

import (
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// A refusal of a step, plan or attestation write that prints a value the request names shows a
// value that holds a lone carriage return as lonecr.LoneCRWords, where %q would print its escaped
// spelling, and prints every other value as it did: an LF, a CRLF and a literal backslash-r among
// them.

// loneCRForms are the values each refusal below takes in its slot. The first four hold a lone
// carriage return. Each of the others is outside the form of every slot, so the slot's refusal
// prints it.
var loneCRForms = []struct {
	name, value string
	lone        bool
}{
	{"leading", "\rSLOTAA", true},
	{"interior", "SLOTAA\rSLOTBB", true},
	{"trailing", "SLOTAA\r", true},
	{"alone", "\r", true},
	{"lf", "SLOTAA\nSLOTBB", false},
	{"crlf", "SLOTAA\r\nSLOTBB", false},
	// The space keeps the value outside an agent's text, which a backslash-r alone is inside.
	{"backslash-r", `SLOTAA\r SLOTBB`, false},
	{"ordinary", "SLOTAA SLOTBB", false},
}

// loneCRSlot is one refusal's slot: refuse sends a write that holds value in the slot and answers
// its error, and want is the refusal's text with shown in the slot.
type loneCRSlot struct {
	name   string
	refuse func(value string) error
	want   func(shown string) string
}

// checkLoneCRSlots holds each slot's refusal of each form to sentinel and to the slot's text, with
// lonecr.LoneCRWords in the slot for a form that holds a lone carriage return and the form's own
// value for every other.
func checkLoneCRSlots(t *testing.T, sentinel error, slots []loneCRSlot) {
	t.Helper()
	for _, slot := range slots {
		for _, form := range loneCRForms {
			t.Run(slot.name+"/"+form.name, func(t *testing.T) {
				shown := form.value
				if form.lone {
					shown = lonecr.LoneCRWords
				}
				err := slot.refuse(form.value)
				if !errors.Is(err, sentinel) {
					t.Fatalf("the write answered %v, want %v", err, sentinel)
				}
				if want := sentinel.Error() + ": " + slot.want(shown); err.Error() != want {
					t.Errorf("the refusal reads %q, want %q", err, want)
				}
			})
		}
	}
}

func TestAStepWriteRefusalShowsALoneCRValueAsWords(t *testing.T) {
	pool := storetest.Open(t).Pool
	daemonWrite := func(change func(write *StepWrite, value string)) func(string) error {
		return func(value string) error {
			write := startOf(implementer(uuid.NewString()), minute(0))
			change(&write, value)
			_, _, err := write.attributes()
			return err
		}
	}
	commit := func(name string) func(string) string {
		return func(shown string) string { return fmt.Sprintf("%s %q is not a commit: %s", name, shown, commitRule) }
	}
	checkLoneCRSlots(t, ErrStepInput, []loneCRSlot{
		{"id", daemonWrite(func(write *StepWrite, value string) { write.ID = value }), func(shown string) string {
			return fmt.Sprintf("id %q is not a uuid: a step record's id is the uuid the daemon derives for the run", shown)
		}},
		{"task", daemonWrite(func(write *StepWrite, value string) { write.Task = new(value) }), func(shown string) string {
			return fmt.Sprintf("task %q is not a task id: %s", shown, contracts.StepTaskRule)
		}},
		{"role", daemonWrite(func(write *StepWrite, value string) { write.Role = new(value) }), func(shown string) string {
			return fmt.Sprintf("role %q is not a role: %s", shown, roleRule)
		}},
		{"type", daemonWrite(func(write *StepWrite, value string) { write.Type = new(value) }), func(shown string) string {
			return fmt.Sprintf("type %q is not a type of work: %s, or empty", shown, roleRule)
		}},
		{"answers", daemonWrite(func(write *StepWrite, value string) {
			write.Answers = &[]StepAnswer{{Model: value, Calls: 1}}
		}), func(shown string) string {
			return fmt.Sprintf("answers entry 1 names %q, which is not an agent's text: %s", shown, contracts.StepAgentTextRule)
		}},
		{"report", daemonWrite(func(write *StepWrite, value string) { write.Report = new(value) }), func(shown string) string {
			return fmt.Sprintf("report %q is not a uuid: it is the id of the handoff the ending role's completion named", shown)
		}},
		{"start_commit", daemonWrite(func(write *StepWrite, value string) { write.StartCommit = new(value) }), commit(AttributeStartCommit)},
		{"end_commit", daemonWrite(func(write *StepWrite, value string) { write.EndCommit = new(value) }), commit(AttributeEndCommit)},
		{"experiment", daemonWrite(func(write *StepWrite, value string) {
			write.Experiment = &StepExperiment{Experiment: value, Variant: "control"}
		}), func(shown string) string { return fmt.Sprintf("experiment %q must match %s", shown, nameForm) }},
		{"variant", daemonWrite(func(write *StepWrite, value string) {
			write.Experiment = &StepExperiment{Experiment: "trial", Variant: value}
		}), func(shown string) string { return fmt.Sprintf("variant %q must match %s", shown, nameForm) }},
		// The repository's own refusal prints the value a second time.
		{"repo", daemonWrite(func(write *StepWrite, value string) {
			write.PullRequest = &StepPullRequest{Repo: value, Number: 7}
		}), func(shown string) string {
			_, _, err := refs.SplitGitHubRepo(shown)
			return fmt.Sprintf("repo %q is no repository of the pull request: %v", shown, err)
		}},
	})
	checkLoneCRSlots(t, ErrStepOtherWriter, []loneCRSlot{
		{"acceptance role", func(value string) error {
			write := acceptanceOf(uuid.NewString())
			write.Role = new(value)
			_, err := tryPutOwn(pool, write, alice, minute(0))
			return err
		}, func(shown string) string {
			return fmt.Sprintf("role %q is not %s: this writer records an acceptance alone, and a run of any other role is the daemon's record", shown, RoleAcceptance)
		}},
	})
}

func TestAPlanWriteRefusalShowsALoneCRValueAsWords(t *testing.T) {
	plan := func(change func(write *PlanWrite, value string)) func(string) error {
		return func(value string) error {
			write := defaultPlan(uuid.NewString(), "LEG-1", 1)
			change(&write, value)
			_, _, err := write.attributes()
			return err
		}
	}
	checkLoneCRSlots(t, ErrPlanInput, []loneCRSlot{
		{"id", plan(func(write *PlanWrite, value string) { write.ID = value }), func(shown string) string {
			return fmt.Sprintf("id %q is not a uuid: a plan's id is the uuid the daemon derives for the issue's run", shown)
		}},
		{"artifact_id", plan(func(write *PlanWrite, value string) {
			write.Source, write.Document = new(PlanSourceOwner), PlanDocument{ArtifactID: value, Version: 1}
		}), func(shown string) string {
			return fmt.Sprintf("artifact_id %q is not a uuid: it is the id of the document the owner gave", shown)
		}},
		{"task", plan(func(write *PlanWrite, value string) { write.Tasks[0].ID = value }), func(shown string) string {
			return fmt.Sprintf("task %q is not a task id: %s", shown, contracts.StepTaskRule)
		}},
		{"step role", plan(func(write *PlanWrite, value string) { write.Tasks[0].Steps = []string{value} }), func(shown string) string {
			return fmt.Sprintf("steps of task default hold %q, whose role %q is not a role: %s, as a step record's role", shown, shown, roleRule)
		}},
		{"step key", plan(func(write *PlanWrite, value string) { write.Tasks[0].Steps = []string{"tester:" + value} }), func(shown string) string {
			word := "tester:" + shown
			if shown == lonecr.LoneCRWords {
				word = shown
			}
			return fmt.Sprintf("steps of task default hold %q, whose key %q is not a key: a lowercase letter, then lowercase letters, digits and hyphens", word, shown)
		}},
		{"needs", plan(func(write *PlanWrite, value string) { write.Tasks[0].Needs = &[]string{value} }), func(shown string) string {
			return fmt.Sprintf("needs of task default hold %q, which names no task of this plan: each need is the id of a task the plan holds", shown)
		}},
		{"attesters", plan(func(write *PlanWrite, value string) {
			write.Tasks[0].Attesters = &[]PlanAttester{{Task: value, Place: 1}}
		}), func(shown string) string {
			return fmt.Sprintf("attesters of task default hold task %q, which names no task of this plan: each attester is a step of a task the plan holds", shown)
		}},
	})
}

func TestAnAttestationWriteRefusalShowsALoneCRValueAsWords(t *testing.T) {
	attestation := func(change func(write *AttestationWrite, value string)) func(string) error {
		return func(value string) error {
			write := testerOfA(uuid.NewString())
			change(&write, value)
			_, _, err := write.attributes()
			return err
		}
	}
	named := func(name, rule string) func(string) string {
		return func(shown string) string { return fmt.Sprintf("%s %q %s", name, shown, rule) }
	}
	checkLoneCRSlots(t, ErrAttestationInput, []loneCRSlot{
		{"task", attestation(func(write *AttestationWrite, value string) { write.Task = value }),
			named(AttributeTask, "is not a task id: "+contracts.StepTaskRule)},
		{"attester", attestation(func(write *AttestationWrite, value string) { write.Attester = value }),
			named(AttributeAttester, "is not a task id: "+contracts.StepTaskRule)},
		{"step", attestation(func(write *AttestationWrite, value string) { write.Step = value }),
			named("step", "is not a uuid: it is the id of the attesting run's step record")},
		{"source_head", attestation(func(write *AttestationWrite, value string) { write.SourceHead = value }),
			named(AttributeSourceHead, "is not a commit: "+commitRule)},
		{"read_head", attestation(func(write *AttestationWrite, value string) { write.ReadHead = value }),
			named(AttributeReadHead, "is not a commit: "+commitRule)},
		{"report", attestation(func(write *AttestationWrite, value string) { write.Report = value }),
			named("report", "is not a uuid: it is the id of the handoff the attesting completion named")},
	})
}
