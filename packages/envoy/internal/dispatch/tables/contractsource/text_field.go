package contractsource

import (
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

// insideKey is one text inside a struct value, which path leads to from the value.
type insideKey struct {
	value ssa.Value
	path  string
	frame *textFrame
}

// inside is the rule of the text that path leads to inside a struct value.
func (r *textReader) inside(value ssa.Value, path []int, frame *textFrame) int {
	if value == nil {
		return r.fixed("")
	}
	if len(path) == 0 {
		return r.value(value, frame)
	}
	key := insideKey{value, pathText(path), framed(value, frame)}
	if rule, ok := r.fields[key]; ok {
		return rule
	}
	rule := r.rule()
	r.fields[key] = rule
	r.rules[rule-1] = r.insideChoices(value, path, key.frame)
	return rule
}

func (r *textReader) fixed(text string) int {
	rule := r.rule()
	r.rules[rule-1] = constantChoices(text)
	return rule
}

// pathValue is a value with the fields that lead from it to a text.
type pathValue struct {
	framedValue
	path []int
}

// step answers what a value, or the text that path leads to inside it, is a copy of. It answers
// false where only the places that the value can come from are known, in no exact order.
func (r *textReader) step(at framedValue, path []int) ([]pathValue, bool) {
	one := func(value ssa.Value, frame *textFrame, path []int) ([]pathValue, bool) {
		return []pathValue{{framedValue{value, frame}, path}}, true
	}
	switch value := at.value.(type) {
	case *ssa.Const:
		return one(nil, nil, nil)
	case *ssa.ChangeType:
		return one(value.X, at.frame, path)
	case *ssa.MakeInterface:
		return one(value.X, at.frame, path)
	case *ssa.Field:
		return one(value.X, at.frame, append([]int{value.Field}, path...))
	case *ssa.Phi:
		edges := r.live(at.frame)
		steps := make([]pathValue, 0, len(value.Edges))
		for index, edge := range value.Edges {
			if edges.takes(value.Block().Preds[index], value.Block()) {
				steps = append(steps, pathValue{framedValue{edge, at.frame}, path})
			}
		}
		return steps, len(steps) != 0
	case *ssa.UnOp:
		if value.Op != token.MUL {
			break
		}
		written, known := r.t.reaching(value, path)
		if !known {
			written, known = r.t.listed(value.X, path)
		}
		if known {
			steps := make([]pathValue, 0, len(written))
			for _, write := range written {
				frame := at.frame
				if write.outer {
					frame = nil
				}
				steps = append(steps, pathValue{framedValue{write.value, frame}, write.path})
			}
			return steps, true
		}
	case *ssa.Parameter:
		if at.frame != nil {
			return one(at.frame.call.Common().Args[slices.Index(value.Parent().Params, value)], at.frame.outer, path)
		}
	case *ssa.Call:
		return r.returnedSteps(value, 0, at.frame, path)
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok {
			return r.returnedSteps(call, value.Index, at.frame, path)
		}
	}
	return nil, false
}

func (r *textReader) returnedSteps(call *ssa.Call, index int, frame *textFrame, path []int) ([]pathValue, bool) {
	results := r.results(call, index, frame)
	steps := make([]pathValue, 0, len(results))
	for _, result := range results {
		steps = append(steps, pathValue{result, path})
	}
	return steps, len(steps) != 0
}

func (r *textReader) insideChoices(value ssa.Value, path []int, frame *textFrame) [][]TextPart {
	var choices [][]TextPart
	if steps, known := r.step(framedValue{value, frame}, path); known {
		for _, step := range steps {
			choices = append(choices, refer(r.inside(step.value, step.path, step.frame)))
		}
		return choices
	}
	return append(constantChoices(""), refer(r.node(r.t.inner(value.Type(), path), value, frame)))
}

// inner is the field at the end of the path inside a struct type.
func (t *textFlow) inner(structure types.Type, path []int) *textNode {
	for _, step := range path[:len(path)-1] {
		structure = structure.Underlying().(*types.Struct).Field(step).Type()
	}
	return t.field(structure, path[len(path)-1])
}

func pathText(path []int) string {
	steps := make([]string, len(path))
	for index, step := range path {
		steps[index] = strconv.Itoa(step)
	}
	return strings.Join(steps, ".")
}
