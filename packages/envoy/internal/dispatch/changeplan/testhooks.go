//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type through struct {
	scripted
	read   func(path string, query url.Values) (json.RawMessage, bool)
	decide func(questions map[string]agentloop.Question) map[string]agentloop.Decision
}

func (s through) Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error) {
	if raw, held := s.read(path, query); held {
		return raw, true, nil
	}
	return s.scripted.Read(ctx, path, query)
}

func (s through) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	found, err := s.scripted.Decide(ctx, state, questions)
	if err != nil {
		return nil, err
	}
	maps.Copy(found, s.decide(questions))
	return found, nil
}

func FilledThroughForTest(t *testing.T, catalogue goingapi.Catalogue, operation goingapi.Operation, request Request, read func(path string, query url.Values) (json.RawMessage, bool),
	decide func(questions map[string]agentloop.Question) map[string]agentloop.Decision, yes map[string]bool, written string) []string {
	t.Helper()
	issues := map[string]Issue{request.Page.Issue: {Key: request.Page.Issue, Project: request.Page.Project}}
	return filledBy(t, through{scripted: scripted{yes: yes, titles: written, issues: issues}, read: read, decide: decide}, catalogue, operation, request)
}

func FilledForTest(t *testing.T, catalogue goingapi.Catalogue, operation goingapi.Operation, request Request, reads, choices map[string]string, yes map[string]bool, written string) []string {
	t.Helper()
	issues := map[string]Issue{request.Page.Issue: {Key: request.Page.Issue, Project: request.Page.Project}}
	for _, key := range issueKeys(request.Words) {
		issues[key] = Issue{Key: key, Project: request.Page.Project}
	}
	return filledBy(t, scripted{reads: reads, choices: choices, yes: yes, titles: written, issues: issues}, catalogue, operation, request)
}

func filledBy(t *testing.T, source Source, catalogue goingapi.Catalogue, operation goingapi.Operation, request Request) []string {
	t.Helper()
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

type asking struct {
	scripted
	asked map[string]string
}

func (a asking) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	for id, question := range questions {
		a.asked[id] = string(question.Criteria)
	}
	return a.scripted.Decide(ctx, state, questions)
}

func CriteriaForTest(t *testing.T, catalogue goingapi.Catalogue, operation goingapi.Operation, request Request, reads, choices map[string]string, written string) map[string]string {
	t.Helper()
	issues := map[string]Issue{request.Page.Issue: {Key: request.Page.Issue, Project: request.Page.Project}}
	for _, key := range issueKeys(request.Words) {
		issues[key] = Issue{Key: key, Project: request.Page.Project}
	}
	source := asking{scripted: scripted{reads: reads, choices: choices, titles: written, issues: issues}, asked: map[string]string{}}
	var asked askError
	if _, _, err := fillOperations(t.Context(), source, catalogue, operation, request); err != nil && !errors.As(err, &asked) {
		t.Fatal(err)
	}
	return source.asked
}

func FilledAnsweredForTest(t *testing.T, catalogue goingapi.Catalogue, operation goingapi.Operation, request Request, reads map[string]string, odds map[string]map[string]float64, scores map[string]float64) ([]string, []string) {
	t.Helper()
	source := asking{scripted: scripted{reads: reads, odds: odds, scores: scores, issues: map[string]Issue{request.Page.Issue: {Key: request.Page.Issue, Project: request.Page.Project}}}, asked: map[string]string{}}
	return filledBy(t, source, catalogue, operation, request), slices.Sorted(maps.Keys(source.asked))
}

// ChooseOperations is the names of the catalogue's write operations that request asks for, in the
// order chosen, and none when it asks for no write. Typed judgments choose them, against the request
// and the page it was typed on, from one choice that holds every write of the catalogue and an
// explicit answer that the words ask for none. Each write is offered as what it does to which kind
// of record, the first sentence of its route's description, and an example of words that ask for
// it. Every write that changes a document's text is one option, and code chooses which of them
// plans the change. A write whose route names another that makes its change is offered only for
// the members it alone carries, and the other write's offer names the changes it makes for it;
// when such a write is chosen, a further call asks whether the words ask for one of those members,
// and the other write stands in for it when they do not. The words ask for no write when the
// answer that there is none, taken one and a half times, is more likely than every write
// together; otherwise the most likely write is the first, so that near writes which share the
// likelihood do not lose to none. A second call shows the write chosen for the first change and
// asks, for each change up to the fourth, which write makes it, among every write and the answer
// that there is no such change; these questions do not wait on each other's answers. Each change
// is read by the rule of the first: it is kept unless the answer that there is no such change,
// taken one and a half times, is more likely than every write together, also after an earlier
// change that answered there is none, since the questions are asked apart and one can miss a
// change another finds. A write chosen for an earlier change may make a later one too, and is
// then not chosen twice.
func ChooseOperations(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) ([]string, error) {
	chosen, _, _, err := chooseWrites(ctx, source, request, catalogue)
	return chosen, err
}
