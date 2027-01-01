package requiredmembers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

type Answer struct {
	Status                    int
	Header                    http.Header
	Body                      []byte
	Started, Finished         time.Time
	BootStarted, BootFinished time.Time
	QuestionMapState          []byte
	Reached                   bool
	Fault                     string
}

type Request struct {
	Operation Operation
	Sample    Sample
}

// Send sends a request to a server that Serve started.
type Send func(Request) (Answer, error)

// A Fixture's Serve starts a server on a fresh copy of the one seed, for use to send requests to, one after another. It is called on many goroutines at one time: it bounds how many servers run.
type Fixture interface {
	Document(context.Context) ([]byte, error)
	Prepare(context.Context, Operation) (Sample, error)
	// Callers are the operation's admitted request as each caller sends it whom the operation may admit.
	Callers(Operation) iter.Seq[Sample]
	NeverSucceeds(Operation) string
	Unjudged(Operation, []string)
	Serve(ctx context.Context, use func(Send) error) error
}

func sendRestored(ctx context.Context, fixture Fixture, request Request) (Answer, error) {
	var answer Answer
	err := fixture.Serve(ctx, func(send Send) error {
		var err error
		answer, err = send(request)
		return err
	})
	return answer, err
}

type Compare func(context.Context, Operation, Answer, Answer) (string, error)

type Mismatch struct {
	Operation, Form, Pointer, Problem string
}

func (m Mismatch) String() string {
	return strings.Join([]string{m.Operation, m.Form, m.Pointer, m.Problem}, "\t")
}

const deletionTaken = "required deletion"

func Exercise(ctx context.Context, fixture Fixture, compare Compare) ([]Mismatch, error) {
	if compare == nil {
		return nil, fmt.Errorf("required-members needs the shared normalized-answer comparator")
	}
	document, err := fixture.Document(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the composed server's document: %w", err)
	}
	operations, err := Read(document)
	if err != nil {
		return nil, err
	}
	if len(operations) == 0 {
		return nil, fmt.Errorf("the served v2 document names no request with a body or required parameter")
	}
	return ExerciseOperations(ctx, operations, fixture, compare)
}

func ExerciseOperations(ctx context.Context, operations []Operation, fixture Fixture, compare Compare) ([]Mismatch, error) {
	if compare == nil {
		return nil, fmt.Errorf("required-members needs the shared normalized-answer comparator")
	}
	return sorted(concurrently(operations, func(operation Operation) ([]Mismatch, error) {
		return exerciseOperation(ctx, operation, fixture, compare)
	}))
}

// ExerciseDeletions sends each operation's requests that lack a required member to one server, and after them its
// valid ones until one is answered 2xx, which shows that the others were refused for what they lack. It starts about
// one server for each operation, where ExerciseOperations starts one for each request that the server takes. It
// leaves out the deletions that allowed lists (Allowed), since the server takes those.
func ExerciseDeletions(ctx context.Context, operations []Operation, fixture Fixture, allowed []string) ([]Mismatch, error) {
	taken := takenDeletions(allowed)
	return sorted(concurrently(operations, func(operation Operation) ([]Mismatch, error) {
		return exerciseDeletions(ctx, operation, fixture, taken)
	}))
}

// ProveTogether sends the operations' requests to one server, one operation after another, and answers the operations
// that this leaves unproved. For each other one, the server refused each request that lacks a required member and that
// allowed does not list, and then answered a valid one of the same caller 2xx. What one operation stores can fail a
// later one, so an unproved operation shows no fault: ExerciseDeletions judges it, on servers of its own.
func ProveTogether(ctx context.Context, operations []Operation, fixture Fixture, allowed []string) ([]Operation, error) {
	taken := takenDeletions(allowed)
	var left []Operation
	err := fixture.Serve(ctx, func(send Send) error {
		for _, operation := range readsFirst(operations) {
			if fixture.NeverSucceeds(operation) != "" || !proved(operation, fixture, taken, send) {
				left = append(left, operation)
			}
		}
		return nil
	})
	return left, err
}

func readsFirst(operations []Operation) []Operation {
	methods := []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete}
	return slices.SortedStableFunc(slices.Values(operations), func(a, b Operation) int {
		return cmp.Compare(slices.Index(methods, a.Method), slices.Index(methods, b.Method))
	})
}

func proved(operation Operation, fixture Fixture, taken map[string]bool, send Send) bool {
	for seed := range fixture.Callers(operation) {
		forms, err := formsOf(operation, seed)
		if err != nil {
			return false
		}
		if slices.ContainsFunc(untaken(operation, forms, taken), func(next deletion) bool {
			answer, err := send(Request{Operation: operation, Sample: next.Sample})
			return err != nil || answer.unfit() != nil || !shapeRefusal(answer.Status)
		}) {
			continue
		}
		if forms, err = proveOne(operation, seed, forms, send); err == nil && slices.ContainsFunc(forms, (*sentForm).succeeded) {
			return true
		}
	}
	return false
}

func takenDeletions(allowed []string) map[string]bool {
	taken := map[string]bool{}
	for _, row := range allowed {
		if deletion, _, found := strings.Cut(row, "\t"+deletionTaken); found {
			taken[deletion] = true
		}
	}
	return taken
}

func sorted(mismatches []Mismatch, err error) ([]Mismatch, error) {
	slices.SortFunc(mismatches, func(a, b Mismatch) int { return strings.Compare(a.String(), b.String()) })
	mismatches = slices.CompactFunc(mismatches, func(a, b Mismatch) bool { return a.String() == b.String() })
	return mismatches, err
}

func concurrently[Item any](items []Item, exercise func(Item) ([]Mismatch, error)) ([]Mismatch, error) {
	mismatches, problems := make([][]Mismatch, len(items)), make([]error, len(items))
	var running sync.WaitGroup
	for index, item := range items {
		running.Go(func() { mismatches[index], problems[index] = exercise(item) })
	}
	running.Wait()
	return slices.Concat(mismatches...), errors.Join(problems...)
}

func exerciseOperation(ctx context.Context, operation Operation, fixture Fixture, compare Compare) ([]Mismatch, error) {
	name := operation.Name()
	seed, sent, err := unsentForms(ctx, operation, fixture)
	if err != nil {
		return nil, err
	}
	problems := sendForms(ctx, operation, sent, fixture)
	if !slices.ContainsFunc(sent, (*sentForm).succeeded) {
		whole, err := operation.Whole(seed)
		if err != nil {
			return nil, errors.Join(problems, fmt.Errorf("%s: %w", name, err))
		}
		form := &sentForm{Form: whole}
		sent, problems = append(sent, form), errors.Join(problems, sendForms(ctx, operation, []*sentForm{form}, fixture))
	}
	err = unproved(operation, sent, fixture)
	problems = errors.Join(problems, err)
	if err != nil && !slices.ContainsFunc(sent, (*sentForm).succeeded) {
		return nil, problems
	}
	sent = slices.DeleteFunc(sent, func(form *sentForm) bool { return !form.baseline.Reached || form.baseline.Fault != "" })
	mismatches, err := concurrently(sent, func(form *sentForm) ([]Mismatch, error) {
		return exerciseUnknown(ctx, operation, form, fixture, compare)
	})
	refused, refusing := exerciseRefused(ctx, operation, sent, fixture, compare)
	mismatches, problems = append(mismatches, refused...), errors.Join(problems, err, refusing)
	if left := unjudged(sent); len(left) > 0 && !slices.ContainsFunc(sent, func(form *sentForm) bool { return form.Name == wholeForm }) {
		form, refused, err := judgeByWhole(ctx, operation, seed, left, fixture, compare)
		sent, mismatches, problems = append(sent, form), append(mismatches, refused...), errors.Join(problems, err)
	}
	if left := unjudged(sent); len(left) > 0 {
		fixture.Unjudged(operation, left)
	}
	return mismatches, problems
}

func judgeByWhole(ctx context.Context, operation Operation, seed Sample, members []string, fixture Fixture, compare Compare) (*sentForm, []Mismatch, error) {
	whole, err := operation.Whole(seed)
	form := &sentForm{Form: whole}
	if err != nil {
		return form, nil, err
	}
	form.Mutations = slices.DeleteFunc(form.Mutations, func(mutation Mutation) bool {
		return mutation.Kind != Missing || !slices.Contains(members, mutation.Pointer)
	})
	if len(form.Mutations) == 0 {
		return form, nil, nil
	}
	if err := sendForms(ctx, operation, []*sentForm{form}, fixture); err != nil {
		return form, nil, err
	}
	mismatches, err := exerciseRefused(ctx, operation, []*sentForm{form}, fixture, compare)
	return form, mismatches, err
}

func unjudged(forms []*sentForm) []string {
	judged := map[string]bool{}
	for _, form := range forms {
		for pointer, verdict := range form.lacked {
			judged[pointer] = judged[pointer] || verdict
		}
	}
	return slices.DeleteFunc(slices.Sorted(maps.Keys(judged)), func(pointer string) bool { return judged[pointer] })
}

func unsentForms(ctx context.Context, operation Operation, fixture Fixture) (seed Sample, unsent []*sentForm, err error) {
	name := operation.Name()
	seed, err = fixture.Prepare(ctx, operation)
	if err != nil {
		return seed, nil, fmt.Errorf("%s: prepare admitted request: %w", name, err)
	}
	unsent, err = formsOf(operation, seed)
	return seed, unsent, err
}

func formsOf(operation Operation, seed Sample) ([]*sentForm, error) {
	forms, err := operation.Forms(seed)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation.Name(), err)
	}
	if len(forms) == 0 {
		return nil, fmt.Errorf("%s: no minimal request was generated", operation.Name())
	}
	var unsent []*sentForm
	for _, form := range forms {
		unsent = append(unsent, &sentForm{Form: form})
	}
	return unsent, nil
}

func unproved(operation Operation, forms []*sentForm, fixture Fixture) error {
	name := operation.Name()
	succeeds, reason := slices.ContainsFunc(forms, (*sentForm).succeeded), fixture.NeverSucceeds(operation)
	switch {
	case succeeds && reason != "":
		return fmt.Errorf("%s: a valid request is answered 2xx, and the test lists the operation as one that has none: %s", name, reason)
	case succeeds || reason != "":
		return nil
	}
	var answers strings.Builder
	for _, form := range forms {
		fmt.Fprintf(&answers, "\n\t%s: %d %s", form.Name, form.baseline.Status, form.baseline.Body)
	}
	return fmt.Errorf("%s: no valid request is answered 2xx, so a refusal of another shows nothing:%s", name, answers.String())
}

type deletion struct {
	form *sentForm
	Mutation
	answer Answer
}

func untaken(operation Operation, forms []*sentForm, taken map[string]bool) []deletion {
	var deletions []deletion
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			if mutation.Kind == Missing && !taken[strings.Join([]string{operation.Name(), form.Name, mutation.Pointer}, "\t")] {
				deletions = append(deletions, deletion{form: form, Mutation: mutation})
			}
		}
	}
	return deletions
}

func proveOne(operation Operation, seed Sample, forms []*sentForm, send Send) ([]*sentForm, error) {
	for _, form := range forms {
		if err := form.prove(operation, send); err != nil || form.succeeded() {
			return forms, err
		}
	}
	whole, err := operation.Whole(seed)
	if err != nil {
		return forms, err
	}
	form := &sentForm{Form: whole}
	return append(forms, form), form.prove(operation, send)
}

func exerciseDeletions(ctx context.Context, operation Operation, fixture Fixture, taken map[string]bool) ([]Mismatch, error) {
	name := operation.Name()
	seed, forms, err := unsentForms(ctx, operation, fixture)
	if err != nil {
		return nil, err
	}
	left := untaken(operation, forms, taken)
	var passed []deletion
	for proving := false; !proving; {
		if err := fixture.Serve(ctx, func(send Send) error {
			for len(left) > 0 {
				next := left[0]
				left = left[1:]
				if next.answer, err = send(Request{Operation: operation, Sample: next.Sample}); err == nil {
					err = next.answer.unfit()
				}
				if err != nil {
					return fmt.Errorf("%s %s: %w", next.form.Name, next.Pointer, err)
				}
				if !shapeRefusal(next.answer.Status) {
					passed = append(passed, next)
					return nil
				}
			}
			proving = true
			forms, err = proveOne(operation, seed, forms, send)
			return err
		}); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := unproved(operation, forms, fixture); err != nil {
		return nil, err
	}
	var mismatches []Mismatch
	for _, deletion := range passed {
		if deletion.form.baseline.Status == 0 {
			if err := sendForms(ctx, operation, []*sentForm{deletion.form}, fixture); err != nil {
				return mismatches, err
			}
		}
		mismatches = append(mismatches, deletion.form.takes(operation, deletion.Pointer, deletion.answer))
	}
	return mismatches, nil
}

type sentForm struct {
	Form
	baseline Answer
	lacked   map[string]bool
}

func (form *sentForm) prove(operation Operation, send Send) error {
	answer, err := send(Request{Operation: operation, Sample: form.Sample})
	if err == nil {
		err = answer.unfit()
	}
	form.baseline = answer
	if err != nil {
		return fmt.Errorf("%s: %w", form.Name, err)
	}
	return nil
}

func (form *sentForm) takes(operation Operation, pointer string, answer Answer) Mismatch {
	problem := deletionTaken + " accepted"
	if answer.Status/100 != 2 && answer.Status == form.baseline.Status {
		problem = fmt.Sprintf(deletionTaken+" answered %d, as its form is", answer.Status)
	}
	return Mismatch{Operation: operation.Name(), Form: form.Name, Pointer: pointer, Problem: problem}
}

func (form *sentForm) succeeded() bool { return form.baseline.Status/100 == 2 }

type refusal struct {
	form, pointer string
	Sample
	took func(Answer) error
}

type blame map[*sentForm][]string

func (blamed blame) restoring(form *sentForm, members []OmittedMember) []refusal {
	var requests []refusal
	for _, omitted := range members {
		requests = append(requests, refusal{form.Name, omitted.Pointer, omitted.Sample, func(answer Answer) error {
			if !shapeRefusal(answer.Status) {
				blamed[form] = append(blamed[form], omitted.Pointer)
			}
			return nil
		}})
	}
	return requests
}

func refusals(ctx context.Context, operation Operation, forms []*sentForm, compare Compare, blamed blame, found func(Mismatch)) []refusal {
	name := operation.Name()
	var requests []refusal
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			switch {
			case mutation.Kind == Missing:
				requests = append(requests, refusal{form.Name, mutation.Pointer, mutation.Sample, func(answer Answer) error {
					if form.lacked == nil {
						form.lacked = map[string]bool{}
					}
					form.lacked[mutation.Pointer] = shapeRefusal(answer.Status) || answer.Status/100 == 2
					if !shapeRefusal(answer.Status) {
						found(form.takes(operation, mutation.Pointer, answer))
					}
					return nil
				}})
			case shapeRefusal(form.baseline.Status):
				requests = append(requests, refusal{form.Name, mutation.Pointer, mutation.Sample, func(answer Answer) error {
					problem, err := judgeUnknown(ctx, operation, form.baseline, answer, compare)
					if problem != "" {
						found(Mismatch{Operation: name, Form: form.Name, Pointer: mutation.Pointer, Problem: problem})
					}
					return err
				}})
			}
		}
		if shapeRefusal(form.baseline.Status) {
			requests = append(requests, blamed.restoring(form, form.Omitted)...)
		}
	}
	return requests
}

func exerciseRefused(ctx context.Context, operation Operation, forms []*sentForm, fixture Fixture, compare Compare) ([]Mismatch, error) {
	var mismatches []Mismatch
	blamed := blame{}
	found := func(mismatch Mismatch) { mismatches = append(mismatches, mismatch) }
	if err := sendRefused(ctx, operation, forms, fixture, refusals(ctx, operation, forms, compare, blamed, found)); err != nil {
		return mismatches, err
	}
	var together []refusal
	for _, form := range forms {
		if !shapeRefusal(form.baseline.Status) || len(blamed[form]) > 0 {
			continue
		}
		pairs, err := form.Pairs()
		if err != nil {
			return mismatches, fmt.Errorf("%s %s: %w", operation.Name(), form.Name, err)
		}
		together = append(together, blamed.restoring(form, pairs)...)
	}
	if err := sendRefused(ctx, operation, forms, fixture, together); err != nil {
		return mismatches, err
	}
	for _, form := range forms {
		if !shapeRefusal(form.baseline.Status) {
			continue
		}
		if len(blamed[form]) == 0 {
			blamed[form] = []string{"/body"}
		}
		for _, pointer := range blamed[form] {
			found(Mismatch{Operation: operation.Name(), Form: form.Name, Pointer: pointer, Problem: "minimal request refused"})
		}
	}
	return mismatches, nil
}

func sendRefused(ctx context.Context, operation Operation, forms []*sentForm, fixture Fixture, left []refusal) error {
	name := operation.Name()
	for len(left) > 0 {
		err := fixture.Serve(ctx, func(send Send) error {
			for refused := 0; ; refused++ {
				if len(left) == 0 {
					return sendValid(send, operation, forms, refused)
				}
				next := left[0]
				left = left[1:]
				answer, err := send(Request{Operation: operation, Sample: next.Sample})
				if err == nil {
					err = answer.unfit()
				}
				if err == nil {
					err = next.took(answer)
				}
				if err != nil {
					return fmt.Errorf("%s %s: %w", next.form, next.pointer, err)
				}
				if !shapeRefusal(answer.Status) {
					return nil
				}
			}
		})
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func sendValid(send Send, operation Operation, forms []*sentForm, refused int) error {
	valid := slices.MinFunc(forms, func(a, b *sentForm) int { return cmp.Compare(a.baseline.Status, b.baseline.Status) })
	answer, err := send(Request{Operation: operation, Sample: valid.Sample})
	if err != nil {
		return fmt.Errorf("%s: the valid request after %d refused ones: %w", valid.Name, refused, err)
	}
	if answer.Status != valid.baseline.Status {
		return fmt.Errorf("%s: the valid request is answered %d after %d refused ones, and %d on a fresh server: a refusal changed what the server holds",
			valid.Name, answer.Status, refused, valid.baseline.Status)
	}
	return nil
}

func (answer Answer) unfit() error {
	switch {
	case !answer.Reached:
		return fmt.Errorf("mutation did not reach its handler (status %d)", answer.Status)
	case answer.Fault != "":
		return fmt.Errorf("mutation met a server error: %s", answer.Fault)
	}
	return nil
}

func sendForms(ctx context.Context, operation Operation, forms []*sentForm, fixture Fixture) error {
	name := operation.Name()
	_, err := concurrently(forms, func(form *sentForm) ([]Mismatch, error) {
		answer, err := sendRestored(ctx, fixture, Request{Operation: operation, Sample: form.Sample})
		form.baseline = answer
		switch {
		case err != nil:
			return nil, fmt.Errorf("%s %s: baseline: %w", name, form.Name, err)
		case !answer.Reached:
			return nil, fmt.Errorf("%s %s /body: baseline did not reach its handler (status %d)", name, form.Name, answer.Status)
		case answer.Fault != "":
			return nil, fmt.Errorf("%s %s /body: a server error does not show that the request is valid: %s", name, form.Name, answer.Fault)
		}
		return nil, nil
	})
	return err
}

func exerciseUnknown(ctx context.Context, operation Operation, form *sentForm, fixture Fixture, compare Compare) ([]Mismatch, error) {
	if shapeRefusal(form.baseline.Status) {
		return nil, nil
	}
	name := operation.Name()
	unknown := slices.DeleteFunc(slices.Clone(form.Mutations), func(mutation Mutation) bool { return mutation.Kind != Unknown })
	return concurrently(unknown, func(mutation Mutation) ([]Mismatch, error) {
		answer, err := sendRestored(ctx, fixture, Request{Operation: operation, Sample: mutation.Sample})
		if err == nil {
			err = answer.unfit()
		}
		problem := ""
		if err == nil {
			problem, err = judgeUnknown(ctx, operation, form.baseline, answer, compare)
		}
		if err != nil {
			return nil, fmt.Errorf("%s %s %s: %w", name, form.Name, mutation.Pointer, err)
		}
		if problem == "" {
			return nil, nil
		}
		return []Mismatch{{Operation: name, Form: form.Name, Pointer: mutation.Pointer, Problem: problem}}, nil
	})
}

func judgeUnknown(ctx context.Context, operation Operation, baseline, answer Answer, compare Compare) (string, error) {
	difference, err := compare(ctx, operation, baseline, answer)
	if err != nil {
		return "", fmt.Errorf("normalize answer: %w", err)
	}
	if difference != "" {
		return "unknown member changes answer", nil
	}
	return "", nil
}

func shapeRefusal(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}
