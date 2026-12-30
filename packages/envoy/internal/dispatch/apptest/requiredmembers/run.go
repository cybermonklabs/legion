package requiredmembers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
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

type Fixture interface {
	Document(context.Context) ([]byte, error)
	Prepare(context.Context, Operation) (Sample, error)
	SendRestored(context.Context, Request) (Answer, error)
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
	var mismatches []Mismatch
	var problems []error
	for _, operation := range operations {
		opMismatches, err := exerciseOperation(ctx, operation, fixture, compare)
		mismatches = append(mismatches, opMismatches...)
		if err != nil {
			problems = append(problems, err)
		}
	}
	slices.SortFunc(mismatches, func(a, b Mismatch) int { return strings.Compare(a.String(), b.String()) })
	mismatches = slices.CompactFunc(mismatches, func(a, b Mismatch) bool { return a.String() == b.String() })
	return mismatches, errors.Join(problems...)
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
	var mismatches []Mismatch
	var problems []error
	for _, form := range forms {
		baseline, err := fixture.SendRestored(ctx, Request{Operation: operation, Sample: form.Sample})
		if err != nil {
			problems = append(problems, fmt.Errorf("%s %s: baseline: %w", name, form.Name, err))
			continue
		}
		if !baseline.Reached {
			problems = append(problems, fmt.Errorf("%s %s /body: baseline did not reach its handler (status %d)", name, form.Name, baseline.Status))
			continue
		}
		if baseline.Fault != "" {
			problems = append(problems, fmt.Errorf("%s %s /body: a server error does not show that the request is valid: %s", name, form.Name, baseline.Fault))
			continue
		}
		if shapeRefusal(baseline.Status) {
			blamed, err := isolateRefusedOmitted(ctx, operation, form, fixture)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s %s: isolate refused minimal request: %w", name, form.Name, err))
			}
			for _, ptr := range blamed {
				mismatches = append(mismatches, Mismatch{Operation: name, Form: form.Name, Pointer: ptr, Problem: "minimal request refused"})
			}
		}
		for _, mutation := range form.Mutations {
			answer, err := fixture.SendRestored(ctx, Request{Operation: operation, Sample: mutation.Sample})
			if err != nil {
				problems = append(problems, fmt.Errorf("%s %s %s: send %s: %w", name, form.Name, mutation.Pointer, mutation.Kind, err))
				continue
			}
			if !answer.Reached {
				problems = append(problems, fmt.Errorf("%s %s %s: mutation did not reach its handler (status %d)", name, form.Name, mutation.Pointer, answer.Status))
				continue
			}
			if answer.Fault != "" {
				problems = append(problems, fmt.Errorf("%s %s %s: mutation met a server error: %s", name, form.Name, mutation.Pointer, answer.Fault))
				continue
			}
			switch mutation.Kind {
			case Missing:
				if !shapeRefusal(answer.Status) {
					mismatches = append(mismatches, Mismatch{
						Operation: name, Form: form.Name, Pointer: mutation.Pointer, Problem: "required deletion accepted",
					})
				}
			case Unknown:
				difference, err := compare(ctx, operation, baseline, answer)
				if err != nil {
					problems = append(problems, fmt.Errorf("%s %s %s: normalize answer: %w", name, form.Name, mutation.Pointer, err))
					continue
				}
				if difference != "" {
					mismatches = append(mismatches, Mismatch{
						Operation: name, Form: form.Name, Pointer: mutation.Pointer, Problem: "unknown member changes answer",
					})
				}
			default:
				problems = append(problems, fmt.Errorf("%s %s: unknown mutation kind %q", name, form.Name, mutation.Kind))
			}
		}
	}
	return mismatches, errors.Join(problems...)
}

func isolateRefusedOmitted(ctx context.Context, operation Operation, form Form, fixture Fixture) ([]string, error) {
	var blamed []string
	var problems []error
	for _, omitted := range form.Omitted {
		retried, err := fixture.SendRestored(ctx, Request{Operation: operation, Sample: omitted.Sample})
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
