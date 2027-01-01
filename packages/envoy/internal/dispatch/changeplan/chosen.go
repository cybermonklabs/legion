package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

// PlanChosen plans the writes that request asks for, in the order ChooseOperations chooses them
// from the catalogue. A chosen operation that keeps an issue's change, as its route declares, is
// planned by the issue planner, once for all of them; every other one is filled from its route's
// schema as a call of the dispatch tool. Words for which no write is chosen, or only issue
// changes, are planned as Plan plans them.
func PlanChosen(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) (Outcome, error) {
	chosen, err := ChooseOperations(ctx, source, request, catalogue)
	if err != nil {
		return Outcome{}, err
	}
	var operations []goingapi.Operation
	filled := false
	for _, name := range chosen {
		if operation, held := catalogue.Named(name); held {
			operations = append(operations, operation)
			filled = filled || operation.Kept == ""
		}
	}
	if !filled {
		outcome, err := Plan(ctx, source, request)
		if err != nil || len(chosen) != 0 || !outcome.NoChange {
			return outcome, err
		}
		return cannotDo(ctx, source, request, catalogue, outcome)
	}
	var changes []agentwire.PlanChange
	var parts []string
	var left []leftOut
	issues := false
	for _, operation := range operations {
		if operation.Kept != "" {
			if issues {
				continue
			}
			issues = true
			outcome, err := planIssues(ctx, source, request, true)
			if err != nil {
				return outcome, err
			}
			if outcome.Question != "" {
				left = append(left, leftOut{what: "the change of the issue", question: outcome.Question})
				continue
			}
			if outcome.Proposal == nil {
				continue
			}
			before := len(changes)
			for _, change := range outcome.Proposal.Changes {
				moved, err := shifted(change, before)
				if err != nil {
					return Outcome{}, err
				}
				changes = append(changes, moved)
			}
			parts = append(parts, outcome.Proposal.Summary)
			continue
		}
		made, said, err := fillOperations(ctx, source, catalogue, operation, request)
		var asked askError
		if errors.As(err, &asked) {
			left = append(left, leftOut{what: lowered(rowHead(catalogue, operation)), question: asked.question})
			continue
		}
		if err != nil {
			return Outcome{}, err
		}
		changes = append(changes, made...)
		parts = append(parts, said)
	}
	if len(changes) == 0 && len(left) != 0 {
		return Outcome{Question: left[0].question}, nil
	}
	for _, out := range left {
		if err := source.Note(ctx, "Left out: "+out.what+", as I still need to know: "+out.question); err != nil {
			return Outcome{}, err
		}
	}
	if count := len(changes); count > goingplan.MaxRows {
		return Outcome{Question: "That is " + strconv.Itoa(count) + " changes, and one plan holds " + strconv.Itoa(goingplan.MaxRows) + ". Which come first?"}, nil
	}
	return Outcome{Proposal: &agentwire.PlanProposal{Summary: sentence(parts), Changes: changes}}, nil
}

type leftOut struct{ what, question string }

func sentence(parts []string) string {
	for at := 1; at < len(parts); at++ {
		parts[at] = lowered(parts[at])
	}
	return strings.Join(parts, " and ")
}

func lowered(said string) string {
	if runes := []rune(said); len(runes) > 1 && unicode.IsLower(runes[1]) {
		return string(unicode.ToLower(runes[0])) + string(runes[1:])
	}
	return said
}

func shifted(change agentwire.PlanChange, by int) (agentwire.PlanChange, error) {
	if by == 0 {
		return change, nil
	}
	var arguments map[string]any
	if err := json.Unmarshal(change.Arguments, &arguments); err != nil {
		return change, err
	}
	if path, isText := arguments["path"].(string); isText {
		segments := strings.Split(path, "/")
		for at, segment := range segments {
			segments[at] = shiftedRef(segment, by).(string)
		}
		arguments["path"] = strings.Join(segments, "/")
	}
	if body, isObject := arguments["body"].(map[string]any); isObject {
		for name, value := range body {
			body[name] = shiftedRef(value, by)
		}
	}
	raw, err := json.Marshal(arguments)
	if err != nil {
		return change, err
	}
	moved := change
	moved.Arguments = raw
	moved.Needs = make([]int, len(change.Needs))
	for at, index := range change.Needs {
		moved.Needs[at] = index + by
	}
	return moved, nil
}

func shiftedRef(value any, by int) any {
	switch typed := value.(type) {
	case string:
		digits, prefixed := strings.CutPrefix(typed, "$")
		index, err := strconv.Atoi(digits)
		if !prefixed || err != nil || strings.Trim(digits, "0123456789") != "" {
			return typed
		}
		return "$" + strconv.Itoa(index+by)
	case []any:
		moved := make([]any, len(typed))
		for at, item := range typed {
			moved[at] = shiftedRef(item, by)
		}
		return moved
	}
	return value
}
