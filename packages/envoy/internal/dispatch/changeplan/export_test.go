package changeplan

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func FilledForTest(t *testing.T, catalogue goingapi.Catalogue, operation goingapi.Operation, request Request, reads, choices map[string]string, yes map[string]bool, written string) []string {
	t.Helper()
	issues := map[string]Issue{request.Issue: {Key: request.Issue, Project: request.Project}}
	for _, key := range issueKeys(request.Words) {
		issues[key] = Issue{Key: key, Project: request.Project}
	}
	source := scripted{reads: reads, choices: choices, yes: yes, titles: written, issues: issues}
	changes, _, err := fillOperations(t.Context(), source, catalogue, operation, request)
	var asked askError
	switch {
	case errors.As(err, &asked):
		return []string{asked.question}
	case err != nil:
		return []string{"error: " + err.Error()}
	}
	var rows []string
	for _, change := range changes {
		rows = append(rows, shownCall(t, change))
	}
	return rows
}

type AskedForTest struct {
	Argument, Question string
	Fillable           bool
}

func FieldsForTest(catalogue goingapi.Catalogue, operation goingapi.Operation) []string {
	f := &filler{ctx: context.Background(), catalogue: catalogue, operation: operation}
	var names []string
	for _, field := range f.fields() {
		names = append(names, field.name)
	}
	return names
}

func QuestionsForTest(catalogue goingapi.Catalogue, operation goingapi.Operation) []AskedForTest {
	f := &filler{ctx: context.Background(), catalogue: catalogue, operation: operation, path: map[string]string{}, query: map[string]goingapi.QueryValues{},
		body: map[string]any{}, issues: map[string]*Issue{}, found: map[string]*finding{}}
	f.byOps()
	fields := f.fillable(f.fields())
	slots := f.pathSlots()
	for _, field := range fields {
		if field.kind == fillRecord {
			slots = append(slots, f.memberSlot(field))
		}
	}
	var asked []AskedForTest
	for _, s := range slots {
		asked = append(asked, AskedForTest{Argument: s.id, Question: f.slotAsk(s), Fillable: true})
		if len(f.listsOf(s)) == 0 {
			continue
		}
		f.found[s.id] = &finding{noun: s.noun, read: true, parents: []string{"DEMO-7"}}
		asked = append(asked, AskedForTest{Argument: s.id, Question: f.slotAsk(s), Fillable: true})
		f.found[s.id].entries = []entry{{id: "x-1", called: "the spec", shownAs: "the spec of DEMO-7"}, {id: "x-2", called: "the plan", shownAs: "the plan of DEMO-7"}}
		asked = append(asked, AskedForTest{Argument: s.id, Question: f.slotAsk(s), Fillable: true})
		delete(f.found, s.id)
	}
	for _, field := range fields {
		if field.kind == fillRecord || !field.required && field.kind == fillOther {
			continue
		}
		asked = append(asked, AskedForTest{Argument: field.key(), Question: f.fieldAsk(field), Fillable: field.kind != fillOther})
	}
	return asked
}

const CannotFillForTest = cannotFill
