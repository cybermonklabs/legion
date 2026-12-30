package requiredmembers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	// Reached is false where the answer is one that only the gate before the handler gives.
	Reached bool
	Fault   string
}

type Request struct {
	Operation Operation
	Sample    Sample
}

// Send sends a request to a server that Serve started.
type Send func(Request) (Answer, error)

// A Fixture's Serve starts a server on a fresh copy of the one seed, for use to send the operation's requests to,
// one after another. It is called on many goroutines at one time: it bounds how many servers run.
type Fixture interface {
	Document(context.Context) ([]byte, error)
	Prepare(context.Context, Operation) (Sample, error)
	Serve(ctx context.Context, operation Operation, use func(Send) error) error
}

func sendRestored(ctx context.Context, fixture Fixture, request Request) (Answer, error) {
	var answer Answer
	err := fixture.Serve(ctx, request.Operation, func(send Send) error {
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
	mismatches, err := concurrently(operations, func(operation Operation) ([]Mismatch, error) {
		return exerciseOperation(ctx, operation, fixture, compare)
	})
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
	name := operation.Method + " " + operation.Path
	seed, err := fixture.Prepare(ctx, operation)
	if err != nil {
		return nil, fmt.Errorf("%s: prepare admitted request: %w", name, err)
	}
	forms, err := operation.Forms(seed)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(forms) == 0 {
		return nil, fmt.Errorf("%s: no minimal request was generated", name)
	}
	sent := make([]*sentForm, len(forms))
	for k, form := range forms {
		sent[k] = &sentForm{Form: form}
	}
	mismatches, problems := concurrently(sent, func(form *sentForm) ([]Mismatch, error) {
		return exerciseForm(ctx, operation, form, fixture, compare)
	})
	sent = slices.DeleteFunc(sent, func(form *sentForm) bool { return !form.baseline.Reached || form.baseline.Fault != "" })
	accepted, refusals, err := exerciseDeletions(ctx, operation, sent, fixture)
	problems = errors.Join(problems, err)
	for _, form := range sent {
		if refusals == 0 && len(form.Mutations) > 0 && denied(form.baseline.Status) {
			problems = errors.Join(problems, fmt.Errorf("%s %s: answered %d, and no request of the operation was refused for a member it lacks, so nothing shows that the handler read this one: %s",
				name, form.Name, form.baseline.Status, form.baseline.Body))
		}
	}
	return append(mismatches, accepted...), problems
}

// denied is a status that the gate before a handler and the handler itself both answer. Only the handler reads
// a body, so the gate let the operation's caller through where another request is refused for its shape.
func denied(status int) bool {
	return status == http.StatusForbidden || status == http.StatusNotFound
}

// sentForm is a form and what a fresh server answered its valid request.
type sentForm struct {
	Form
	baseline Answer
}

// exerciseDeletions sends the requests that lack a required member to one server for as long as it refuses each.
// The valid request sent last is answered there as on a fresh server, or a refusal changed what the server holds.
// A request that is accepted changes it, so the ones after it go to another server. It answers the ones that
// were accepted, and how many were refused.
func exerciseDeletions(ctx context.Context, operation Operation, forms []*sentForm, fixture Fixture) ([]Mismatch, int, error) {
	name := operation.Method + " " + operation.Path
	type deletion struct {
		form string
		Mutation
	}
	var left []deletion
	for _, form := range forms {
		for _, mutation := range form.Mutations {
			if mutation.Kind == Missing {
				left = append(left, deletion{form.Name, mutation})
			}
		}
	}
	var mismatches []Mismatch
	refusals := 0
	for len(left) > 0 {
		err := fixture.Serve(ctx, operation, func(send Send) error {
			refused := 0
			defer func() { refusals += refused }()
			for ; len(left) > 0; refused++ {
				next := left[0]
				left = left[1:]
				answer, err := send(Request{Operation: operation, Sample: next.Sample})
				if err == nil {
					err = answer.unfit()
				}
				if err != nil {
					return fmt.Errorf("%s %s: %w", next.form, next.Pointer, err)
				}
				if !shapeRefusal(answer.Status) {
					mismatches = append(mismatches, Mismatch{Operation: name, Form: next.form, Pointer: next.Pointer, Problem: "required deletion accepted"})
					return nil
				}
			}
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
		})
		if err != nil {
			return mismatches, refusals, fmt.Errorf("%s: %w", name, err)
		}
	}
	return mismatches, refusals, nil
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

func exerciseForm(ctx context.Context, operation Operation, form *sentForm, fixture Fixture, compare Compare) ([]Mismatch, error) {
	name := operation.Method + " " + operation.Path
	baseline, err := sendRestored(ctx, fixture, Request{Operation: operation, Sample: form.Sample})
	if err != nil {
		return nil, fmt.Errorf("%s %s: baseline: %w", name, form.Name, err)
	}
	form.baseline = baseline
	if !baseline.Reached {
		return nil, fmt.Errorf("%s %s /body: baseline did not reach its handler (status %d)", name, form.Name, baseline.Status)
	}
	if baseline.Fault != "" {
		return nil, fmt.Errorf("%s %s /body: a server error does not show that the request is valid: %s", name, form.Name, baseline.Fault)
	}
	var mismatches []Mismatch
	var problems []error
	if shapeRefusal(baseline.Status) {
		blamed, err := isolateRefusedOmitted(ctx, operation, form.Form, fixture)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s %s: isolate refused minimal request: %w", name, form.Name, err))
		}
		for _, ptr := range blamed {
			mismatches = append(mismatches, Mismatch{Operation: name, Form: form.Name, Pointer: ptr, Problem: "minimal request refused"})
		}
	}
	unknown := slices.DeleteFunc(slices.Clone(form.Mutations), func(mutation Mutation) bool { return mutation.Kind != Unknown })
	mutated, err := concurrently(unknown, func(mutation Mutation) ([]Mismatch, error) {
		problem, err := exerciseUnknown(ctx, operation, baseline, mutation, fixture, compare)
		if err != nil {
			return nil, fmt.Errorf("%s %s %s: %w", name, form.Name, mutation.Pointer, err)
		}
		if problem == "" {
			return nil, nil
		}
		return []Mismatch{{Operation: name, Form: form.Name, Pointer: mutation.Pointer, Problem: problem}}, nil
	})
	return append(mismatches, mutated...), errors.Join(append(problems, err)...)
}

func exerciseUnknown(ctx context.Context, operation Operation, baseline Answer, mutation Mutation, fixture Fixture, compare Compare) (string, error) {
	answer, err := sendRestored(ctx, fixture, Request{Operation: operation, Sample: mutation.Sample})
	if err != nil {
		return "", fmt.Errorf("send %s: %w", mutation.Kind, err)
	}
	if err := answer.unfit(); err != nil {
		return "", err
	}
	difference, err := compare(ctx, operation, baseline, answer)
	if err != nil {
		return "", fmt.Errorf("normalize answer: %w", err)
	}
	if difference != "" {
		return "unknown member changes answer", nil
	}
	return "", nil
}

func isolateRefusedOmitted(ctx context.Context, operation Operation, form Form, fixture Fixture) ([]string, error) {
	var blamed []string
	var problems []error
	for _, omitted := range form.Omitted {
		retried, err := sendRestored(ctx, fixture, Request{Operation: operation, Sample: omitted.Sample})
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", omitted.Pointer, err))
			continue
		}
		if !retried.Reached {
			problems = append(problems, fmt.Errorf("%s: restored omitted member did not reach its handler (status %d)", omitted.Pointer, retried.Status))
			continue
		}
		if retried.Fault != "" {
			problems = append(problems, fmt.Errorf("%s: restored omitted member met a server error: %s", omitted.Pointer, retried.Fault))
			continue
		}
		if !shapeRefusal(retried.Status) {
			blamed = append(blamed, omitted.Pointer)
		}
	}
	if len(blamed) == 0 {
		blamed = []string{"/body"}
	}
	return blamed, errors.Join(problems...)
}

func shapeRefusal(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}
