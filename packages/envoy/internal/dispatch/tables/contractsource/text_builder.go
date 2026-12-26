package contractsource

import (
	"slices"

	"golang.org/x/tools/go/ssa"
)

// builderWrites reads what a strings.Builder holds at a place in the function that writes it, in
// the order of the function's blocks.
type builderWrites struct {
	reader         *textReader
	builder        ssa.Value
	frame          *textFrame
	entries, exits map[*ssa.BasicBlock]int
}

// ordered reports whether each write to the builder is an instruction of the function that holds
// it, or of a function that it calls with the builder.
func (r *textReader) ordered(builder ssa.Value, open []*ssa.Function) bool {
	if slices.Contains(open, builder.Parent()) || builder.Referrers() == nil {
		return false
	}
	open = append(slices.Clip(open), builder.Parent())
	for _, use := range *builder.Referrers() {
		switch use := use.(type) {
		case *ssa.DebugRef:
		case *ssa.MakeInterface:
			for _, boxed := range *use.Referrers() {
				if _, debug := boxed.(*ssa.DebugRef); !debug && !formats(boxed, use) {
					return false
				}
			}
		case *ssa.Call:
			target := use.Common().StaticCallee()
			index := slices.Index(use.Common().Args, builder)
			if target == nil || index < 0 || slices.Contains(use.Common().Args[index+1:], builder) {
				return false
			}
			if id := libraryIdentity(target); builderReceiver(id) {
				if index != 0 || !slices.Contains([]string{"WriteString", "WriteByte", "WriteRune", "String", "Len", "Cap", "Grow"}, id.Name) {
					return false
				}
			} else if !r.t.flow.isApplication(target) || len(target.Blocks) == 0 || !r.ordered(target.Params[index], open) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// formats reports a fmt.Fprintf that writes to the boxed builder.
func formats(use ssa.Instruction, box *ssa.MakeInterface) bool {
	call, ok := use.(*ssa.Call)
	if !ok || call.Common().StaticCallee() == nil || len(call.Common().Args) != 3 || call.Common().Args[0] != box {
		return false
	}
	id := libraryIdentity(call.Common().StaticCallee())
	return id.Package == "fmt" && id.Name == "Fprintf"
}

func (w *builderWrites) exit(block *ssa.BasicBlock) int {
	if rule, ok := w.exits[block]; ok {
		return rule
	}
	rule := w.reader.rule()
	w.exits[block] = rule
	parts := w.until(block, nil)
	w.reader.rules[rule-1] = [][]TextPart{parts}
	return rule
}

func (w *builderWrites) entry(block *ssa.BasicBlock) int {
	if rule, ok := w.entries[block]; ok {
		return rule
	}
	rule := w.reader.rule()
	w.entries[block] = rule
	var choices [][]TextPart
	if len(block.Preds) == 0 {
		choices = append(choices, []TextPart{})
	}
	edges := w.reader.live(w.frame)
	for _, before := range block.Preds {
		if edges.takes(before, block) {
			choices = append(choices, refer(w.exit(before)))
		}
	}
	if len(choices) == 0 {
		choices = append(choices, []TextPart{})
	}
	w.reader.rules[rule-1] = choices
	return rule
}

// until is what the builder holds before the instruction, or at the block's end where it is nil.
func (w *builderWrites) until(block *ssa.BasicBlock, last ssa.Instruction) []TextPart {
	end := len(block.Instrs)
	if last != nil {
		end = slices.Index(block.Instrs, last)
	}
	var parts []TextPart
	start := 0
	if made, ok := w.builder.(*ssa.Alloc); ok && made.Block() == block && slices.Index(block.Instrs, ssa.Instruction(made)) < end {
		start = slices.Index(block.Instrs, ssa.Instruction(made)) + 1
	} else if len(block.Preds) != 0 {
		parts = refer(w.entry(block))
	}
	for _, instruction := range block.Instrs[start:end] {
		call, ok := instruction.(*ssa.Call)
		if !ok || call.Common().StaticCallee() == nil {
			continue
		}
		arguments := call.Common().Args
		if len(arguments) == 3 {
			if box, ok := arguments[0].(*ssa.MakeInterface); ok && box.X == w.builder && formats(call, box) {
				parts = append(parts, TextPart{Rule: w.format(call)})
				continue
			}
		}
		index := slices.Index(arguments, w.builder)
		if index < 0 {
			continue
		}
		if id := libraryIdentity(call.Common().StaticCallee()); builderReceiver(id) {
			if len(arguments) == 2 && id.Name != "Grow" {
				parts = w.write(parts, arguments[1])
			}
			continue
		}
		parts = append(parts, TextPart{Rule: w.called(call, index)})
	}
	return parts
}

func (w *builderWrites) write(parts []TextPart, value ssa.Value) []TextPart {
	if textType(value.Type()) {
		return w.reader.joined(value, w.frame, parts)
	}
	if text, ok := foldText(value, 0); ok {
		return addText(parts, text)
	}
	w.reader.refuse(value, "text can come from a computed character")
	return parts
}

func (w *builderWrites) format(call *ssa.Call) int {
	rule := w.reader.rule()
	choices := w.reader.format(call, 1, call, w.frame)
	w.reader.rules[rule-1] = choices
	return rule
}

// called is what a function writes to the builder that it is given.
func (w *builderWrites) called(call *ssa.Call, index int) int {
	target := call.Common().StaticCallee()
	inner := &builderWrites{
		reader: w.reader, builder: target.Params[index], frame: w.reader.enter(call, w.frame),
		entries: map[*ssa.BasicBlock]int{}, exits: map[*ssa.BasicBlock]int{},
	}
	rule := w.reader.rule()
	var choices [][]TextPart
	for _, block := range target.Blocks {
		if _, returns := block.Instrs[len(block.Instrs)-1].(*ssa.Return); returns {
			choices = append(choices, refer(inner.exit(block)))
		}
	}
	w.reader.rules[rule-1] = choices
	return rule
}
