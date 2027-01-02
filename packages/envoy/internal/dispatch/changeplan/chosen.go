package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

// PlanChosen plans the writes that request asks for, in the order typed judgments choose them
// from the catalogue. A chosen operation that keeps an issue's change, as its route declares, is
// planned by the issue planner, once for all of them; every other one is filled from its route's
// schema as a call of the dispatch tool. Words for which no write is chosen, or only issue
// changes, are planned as Plan plans them.
func PlanChosen(ctx context.Context, source Source, request Request, catalogue goingapi.Catalogue) (Outcome, error) {
	chosen, folded, further, err := chooseWrites(ctx, source, request, catalogue)
	if err != nil {
		return Outcome{}, err
	}
	unsure := func(changes []agentwire.PlanChange) ([]leftOut, string) {
		question, line := further(heldBy(catalogue, request, changes))
		if question != "" {
			return []leftOut{{what: "a further change", question: question}}, ""
		}
		return nil, line
	}
	request.Routed = sameValues(catalogue, folded)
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
		if err == nil {
			var rows []agentwire.PlanChange
			if outcome.Proposal != nil {
				rows = outcome.Proposal.Changes
			}
			left, line := unsure(rows)
			err = noteLeft(ctx, source, left)
			if err == nil && line != "" && len(rows) != 0 {
				err = source.Note(ctx, line)
			}
		}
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
		if blocks := suggestedBlocks(made); len(blocks) != 0 {
			request.suggested = append(request.suggested, suggestion{Head: said, Blocks: blocks})
		}
	}
	asked, line := unsure(changes)
	left = append(left, asked...)
	if len(changes) == 0 && len(left) != 0 {
		if err := noteLeft(ctx, source, left[1:]); err != nil {
			return Outcome{}, err
		}
		return Outcome{Question: left[0].question}, nil
	}
	if err := noteLeft(ctx, source, left); err != nil {
		return Outcome{}, err
	}
	if line != "" {
		if err := source.Note(ctx, line); err != nil {
			return Outcome{}, err
		}
	}
	if count := len(changes); count > goingplan.MaxRows {
		return Outcome{Question: "That is " + strconv.Itoa(count) + " changes, and one plan holds " + strconv.Itoa(goingplan.MaxRows) + ". Which come first?"}, nil
	}
	return Outcome{Proposal: &agentwire.PlanProposal{Summary: sentence(parts), Changes: changes}}, nil
}

type leftOut struct{ what, question string }

func heldBy(catalogue goingapi.Catalogue, request Request, changes []agentwire.PlanChange) func(string) bool {
	keys := issueKeys(request.Words)
	if len(keys) == 0 {
		keys = []string{request.Page.Issue}
	}
	return func(name string) bool {
		values := sameValues(catalogue, []string{name})
		return len(values) != 0 && !slices.ContainsFunc(keys, func(key string) bool {
			return !slices.ContainsFunc(changes, func(change agentwire.PlanChange) bool { return holds(change, key, values) })
		})
	}
}

func holds(change agentwire.PlanChange, key string, values map[string]string) bool {
	var call struct {
		Path string         `json:"path"`
		Body map[string]any `json:"body"`
	}
	if json.Unmarshal(change.Arguments, &call) != nil || call.Path != issuesPath+"/"+key {
		return false
	}
	for member, value := range values {
		if call.Body[member] != value {
			return false
		}
	}
	return true
}

func noteLeft(ctx context.Context, source Source, left []leftOut) error {
	for _, out := range left {
		if err := source.Note(ctx, "Left out: "+out.what+", as I still need to know: "+out.question); err != nil {
			return err
		}
	}
	return nil
}

type suggestion struct {
	Head   string   `json:"head"`
	Blocks []string `json:"blocks"`
}

func suggestedBlocks(made []agentwire.PlanChange) []string {
	var blocks []string
	for _, change := range made {
		var call struct {
			Body struct {
				Anchor struct {
					Quote string `json:"quote"`
				} `json:"anchor"`
				Suggestion *struct{} `json:"suggestion"`
			} `json:"body"`
		}
		if json.Unmarshal(change.Arguments, &call) == nil && call.Body.Suggestion != nil {
			blocks = append(blocks, call.Body.Anchor.Quote)
		}
	}
	return blocks
}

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
	raw, err := goingplan.RewriteRefs(change.Arguments, change.Needs, func(index int) (string, error) { return "$" + strconv.Itoa(index+by), nil })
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
