package contractsource

import (
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

// onlyRead reports a list of texts, or a map of them, that a function gets and never writes, keeps
// or gives back. The lists that it can be stay apart, because nothing the function does joins them.
func (t *textFlow) onlyRead(value ssa.Value) bool {
	only, known := t.reads[value]
	if !known {
		only = textList(value.Type()) && !slices.ContainsFunc(*value.Referrers(), func(use ssa.Instruction) bool {
			return !t.flow.readsElements(use, value, map[ssa.Value]bool{value: true})
		})
		t.reads[value] = only
	}
	return only
}

// assert records that code takes a value out of an interface.
func (t *textFlow) assert(value ssa.Value, typ types.Type, held *textNode) {
	if !sharedType(typ) || types.IsInterface(typ) {
		t.load(t.node(value), typ, held)
		return
	}
	held = held.find()
	held.asserted = append(held.asserted, assertion{typ, value})
	t.asserting = append(t.asserting, held)
}

// settleAssertions gives each value that code takes out of an interface what the interface holds of
// that type. A join can make two interfaces one, so it goes on until none does.
func (t *textFlow) settleAssertions() {
	type pair struct{ taken, held ssa.Value }
	given := map[pair]bool{}
	for changed := true; changed; {
		changed = false
		seen := map[*textNode]bool{}
		for _, node := range t.asserting {
			if node = node.find(); seen[node] {
				continue
			}
			seen[node] = true
			var held typeutil.Map
			for _, value := range node.from {
				if box, ok := value.(*ssa.MakeInterface); ok && sharedType(box.X.Type()) {
					values, _ := held.At(box.X.Type()).([]ssa.Value)
					held.Set(box.X.Type(), append(values, box.X))
				}
			}
			for _, taken := range slices.Clone(node.asserted) {
				values, _ := held.At(taken.typ).([]ssa.Value)
				for _, value := range values {
					if given[pair{taken.value, value}] {
						continue
					}
					given[pair{taken.value, value}], changed = true, true
					if t.onlyRead(taken.value) {
						t.given(taken.value, value)
					} else {
						unify(t.node(taken.value), t.node(value))
					}
				}
			}
		}
	}
}

func textList(typ types.Type) bool {
	switch typ := typ.Underlying().(type) {
	case *types.Slice:
		return textType(typ.Elem())
	case *types.Map:
		return !sharedType(typ.Key()) && textType(typ.Elem())
	}
	return false
}

// listCopy is content that one container gets from another, which keeps its own.
type listCopy struct{ to, from *textNode }

func (t *textFlow) copyContent(to, from *textNode) {
	to, from = to.find(), from.find()
	to.links = append(to.links, from)
	t.copies = append(t.copies, listCopy{to, from})
}

// given copies a list to a value that a function only reads.
func (t *textFlow) given(value, list ssa.Value) {
	t.node(value).made = true
	t.copyContent(t.node(value).element(), t.node(list).element())
	if typ, ok := value.Type().Underlying().(*types.Map); ok && textType(typ.Key()) {
		t.copyContent(t.node(value).keys(), t.node(list).keys())
	}
}

// settleCopies tells each copy whether the content it was made from can hold a zero value.
func (t *textFlow) settleCopies() {
	for changed := true; changed; {
		changed = false
		for _, copied := range t.copies {
			if to, from := copied.to.find(), copied.from.find(); from.sparse && !to.sparse {
				to.sparse, changed = true, true
			}
		}
	}
}

// elements is the rule of any one text in a list. A list that one call gives is read from the call.
func (r *textReader) elements(list, at ssa.Value, frame *textFrame) int {
	key := valueKey{list, framed(list, frame)}
	if rule, ok := r.lists[key]; ok {
		return rule
	}
	rule := r.rule()
	r.lists[key] = rule
	var choices [][]TextPart
	switch value := list.(type) {
	case *ssa.Parameter:
		if key.frame != nil && r.t.onlyRead(value) {
			argument := key.frame.call.Common().Args[slices.Index(value.Parent().Params, value)]
			choices = append(choices, refer(r.elements(argument, at, key.frame.outer)))
		}
	case *ssa.ChangeType:
		choices = append(choices, refer(r.elements(value.X, at, key.frame)))
	case *ssa.Call:
		for _, result := range r.results(value, 0, key.frame) {
			choices = append(choices, refer(r.elements(result.value, at, result.frame)))
		}
	}
	if len(choices) == 0 {
		choices = append(choices, refer(r.node(r.t.node(list).element(), at, key.frame)))
	}
	r.rules[rule-1] = choices
	return rule
}

// sparse reports a list with a place that can still hold the zero value it was made with.
func (r *textReader) sparse(list ssa.Value) bool {
	content := r.t.node(list).element()
	return content.empty() || content.sparse
}
