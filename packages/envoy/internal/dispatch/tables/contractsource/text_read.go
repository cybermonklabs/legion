package contractsource

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const (
	// TextNumber stands in constant text for a number that the program computes.
	TextNumber = "\x01"
	// TextQuoted stands for text that is not known and in which each single quote is doubled. It has
	// no meaning outside a quoted literal.
	TextQuoted = "\x02"
	// TextStatement stands for a whole statement that this check reads at another place, or for the
	// part of one that stands before or after a text put inside it.
	TextStatement = "\x03"
	// TextCatalogName stands for the name of a relation or a schema that a query read from PostgreSQL's
	// catalogs, so it names one that exists.
	TextCatalogName = "\x04"
)

// TextPart is constant text, or the number of the rule whose text stands there.
type TextPart struct {
	Text string `json:"text,omitempty"`
	Rule int    `json:"rule,omitempty"`
}

// Composition is every text that one composed statement can hold. Rule 1 is the whole statement,
// and each rule is any one of its choices.
type Composition [][][]TextPart

// textFrame is the call whose activation a value belongs to. A nil frame is any call.
type textFrame struct {
	call  *ssa.Call
	outer *textFrame
}

type frameKey struct {
	call  *ssa.Call
	outer *textFrame
}

type valueKey struct {
	value ssa.Value
	frame *textFrame
}

type nodeKey struct {
	node  *textNode
	frame *textFrame
}

type textReader struct {
	t       *textFlow
	rules   Composition
	entered int
	values  map[valueKey]int
	nodes   map[nodeKey]int
	fields  map[insideKey]int
	lists   map[valueKey]int
	copies  []textCopy
	matches []textMatch
	unknown map[string]bool
}

const (
	textFrameDepth  = 32
	textFrameLimit  = 8192
	textReasonLimit = 8
)

func (t *textFlow) composition(root framedValue) (Composition, []string) {
	key := valueKey{root.value, framed(root.value, root.frame)}
	if kept, ok := t.read[key]; ok {
		return kept.composed, kept.unknown
	}
	t.read[key] = readText{unknown: []string{"text is replaced in a loop that this check does not read"}}
	r := &textReader{t: t, values: map[valueKey]int{}, nodes: map[nodeKey]int{}, fields: map[insideKey]int{}, lists: map[valueKey]int{}, unknown: map[string]bool{}}
	r.value(root.value, root.frame)
	if len(r.unknown) == 0 {
		r.finish()
	}
	reasons := make([]string, 0, len(r.unknown))
	for reason := range r.unknown {
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)
	kept := readText{unknown: reasons}
	if len(reasons) == 0 && len(r.rules[0]) != 0 {
		kept.composed = r.rules.compact()
	}
	t.read[key] = kept
	return kept.composed, kept.unknown
}

func (r *textReader) refuse(at ssa.Value, reason string) {
	if at != nil {
		position := at.Pos()
		if !position.IsValid() && at.Parent() != nil {
			position = at.Parent().Pos()
		}
		if position.IsValid() {
			reason = r.t.flow.program.SSA.Fset.Position(position).String() + ": " + reason
		}
	}
	r.unknown[reason] = true
}

func (r *textReader) rule() int {
	r.rules = append(r.rules, nil)
	return len(r.rules)
}

// enter is the frame of a call of an application function, or nil where the call repeats a
// function that is already open or the frames are too many: any call includes that one.
func (r *textReader) enter(call *ssa.Call, frame *textFrame) *textFrame {
	key := frameKey{call, frame}
	target := call.Common().StaticCallee()
	depth := 0
	for open := frame; open != nil; open = open.outer {
		if open.call.Common().StaticCallee() == target {
			return nil
		}
		depth++
	}
	if r.entered++; depth >= textFrameDepth || r.entered > textFrameLimit {
		return nil
	}
	if r.t.frames[key] == nil {
		r.t.frames[key] = &textFrame{call: call, outer: frame}
	}
	return r.t.frames[key]
}

// framed keeps a frame only for a value of the function that the frame calls.
func framed(value ssa.Value, frame *textFrame) *textFrame {
	if frame != nil && value.Parent() == frame.call.Common().StaticCallee() {
		return frame
	}
	return nil
}

func (r *textReader) value(value ssa.Value, frame *textFrame) int {
	key := valueKey{value, framed(value, frame)}
	if rule, ok := r.values[key]; ok {
		return rule
	}
	rule := r.rule()
	r.values[key] = rule
	if len(r.unknown) >= textReasonLimit {
		return rule
	}
	choices := r.choices(value, key.frame)
	r.rules[rule-1] = choices
	return rule
}

func refer(rule int) []TextPart { return []TextPart{{Rule: rule}} }

func constantChoices(texts ...string) [][]TextPart {
	var choices [][]TextPart
	for _, text := range texts {
		if text == "" {
			choices = append(choices, []TextPart{})
		} else {
			choices = append(choices, []TextPart{{Text: text}})
		}
	}
	return choices
}

func (r *textReader) choices(value ssa.Value, frame *textFrame) [][]TextPart {
	if r.t.judged(value) {
		return constantChoices(TextStatement)
	}
	if passed, ok := r.t.passedSQL(value); ok && frame == nil {
		choices := constantChoices(TextStatement)
		for _, statement := range passed {
			choices = append(choices, refer(r.value(statement, nil)))
		}
		return choices
	}
	if text, ok := foldText(value, 0); ok {
		return constantChoices(text)
	}
	stored := func() []TextPart { return refer(r.node(r.t.node(value), value, frame)) }
	switch value := value.(type) {
	case *ssa.BinOp:
		if value.Op == token.ADD {
			if choices, spliced := r.splice(value, frame); spliced {
				return choices
			}
			return [][]TextPart{r.joined(value, frame, nil)}
		}
	case *ssa.ChangeType:
		return [][]TextPart{refer(r.value(value.X, frame))}
	case *ssa.Convert:
		if textType(value.X.Type()) {
			return [][]TextPart{refer(r.value(value.X, frame))}
		}
		if r.t.migrationText(value.X) {
			return constantChoices(TextStatement)
		}
	case *ssa.MakeInterface:
		return r.boxed(value.X, frame)
	case *ssa.Phi:
		steps, known := r.step(framedValue{value, frame}, nil)
		if !known {
			return [][]TextPart{stored()}
		}
		choices := make([][]TextPart, 0, len(steps))
		for _, step := range steps {
			choices = append(choices, refer(r.value(step.value, step.frame)))
		}
		return choices
	case *ssa.UnOp:
		if text, ok := r.t.flow.embedded[value.X]; ok {
			if r.t.node(value.X).element().empty() {
				return constantChoices(text)
			}
			return append(constantChoices(text), stored())
		}
		if steps, known := r.step(framedValue{value, frame}, nil); known {
			choices := make([][]TextPart, 0, len(steps))
			for _, step := range steps {
				choices = append(choices, refer(r.inside(step.value, step.path, step.frame)))
			}
			return choices
		}
		if reason := r.t.ungiven(value.X); reason != "" {
			r.refuse(value, "text can come from "+reason)
		}
		if element, ok := value.X.(*ssa.IndexAddr); ok {
			choices := [][]TextPart{refer(r.elements(element.X, value, frame))}
			if r.sparse(element.X) {
				choices = append(choices, constantChoices("")...)
			}
			return choices
		}
		if r.t.holdsText(value) {
			return [][]TextPart{stored()}
		}
		return append(constantChoices(""), stored())
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok {
			if choices := r.returned(call, value.Index, frame); choices != nil {
				return choices
			}
			return [][]TextPart{stored()}
		}
		return append(constantChoices(""), stored())
	case *ssa.Field:
		return [][]TextPart{refer(r.inside(value.X, []int{value.Field}, frame))}
	case *ssa.Lookup, *ssa.Index, *ssa.TypeAssert:
		return append(constantChoices(""), stored())
	case *ssa.Parameter:
		if frame != nil {
			return [][]TextPart{refer(r.value(frame.call.Common().Args[slices.Index(value.Parent().Params, value)], frame.outer))}
		}
		return [][]TextPart{stored()}
	case *ssa.FreeVar:
		return [][]TextPart{stored()}
	case *ssa.Call:
		target := value.Common().StaticCallee()
		if target != nil && !(r.t.flow.isApplication(target) && len(target.Blocks) != 0) {
			return r.library(value, libraryIdentity(target), frame)
		}
		if choices := r.returned(value, 0, frame); choices != nil {
			return choices
		}
		return [][]TextPart{stored()}
	}
	r.refuse(value, "text comes from an operation that this check does not read")
	return nil
}

// floatChoices spells what strconv writes for a number that the program computes.
func floatChoices(verb byte) [][]TextPart {
	texts := []string{"NaN", "+Inf", "-Inf"}
	for _, number := range []string{TextNumber, TextNumber + "." + TextNumber} {
		for _, sign := range []string{"", "-"} {
			texts = append(texts, sign+number)
			if verb != 'f' {
				texts = append(texts, sign+number+"e+"+TextNumber, sign+number+"e-"+TextNumber)
			}
		}
	}
	return constantChoices(texts...)
}

// ungiven names the parameter that can be the storage around a field or an element, where no call
// gives it a value.
func (t *textFlow) ungiven(address ssa.Value) string {
	for {
		switch inside := address.(type) {
		case *ssa.FieldAddr:
			address = inside.X
		case *ssa.IndexAddr:
			address = inside.X
		default:
			return t.node(address).ungiven
		}
	}
}

// holdsText reports a load that never finds the zero value of a place that nothing wrote.
func (t *textFlow) holdsText(load *ssa.UnOp) bool {
	if _, element := load.X.(*ssa.IndexAddr); element {
		content := t.node(load.X).element()
		return !content.empty() && !content.sparse
	}
	return t.flow.initialized(load)
}

// framedValue is a value of the function that its frame calls.
type framedValue struct {
	value ssa.Value
	frame *textFrame
}

func (r *textReader) returned(call *ssa.Call, index int, frame *textFrame) [][]TextPart {
	var choices [][]TextPart
	for _, result := range r.results(call, index, frame) {
		choices = append(choices, refer(r.value(result.value, result.frame)))
	}
	return choices
}

// results lists what one result of a call of an application function can be, in the frame of the
// call. It lists nothing where no frame can hold the call.
func (r *textReader) results(call *ssa.Call, index int, frame *textFrame) []framedValue {
	target := call.Common().StaticCallee()
	if target == nil || !r.t.flow.isApplication(target) || len(target.Blocks) == 0 {
		return nil
	}
	entered := r.enter(call, frame)
	if entered == nil {
		return nil
	}
	var results []framedValue
	edges := r.live(entered)
	for _, block := range target.Blocks {
		if !edges.runs(block) {
			continue
		}
		if returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok {
			results = append(results, framedValue{returned.Results[index], entered})
		}
	}
	return results
}

func (r *textReader) joined(value ssa.Value, frame *textFrame, parts []TextPart) []TextPart {
	if text, ok := foldText(value, 0); ok {
		return addText(parts, text)
	}
	if sum, ok := value.(*ssa.BinOp); ok && sum.Op == token.ADD {
		return r.joined(sum.Y, frame, r.joined(sum.X, frame, parts))
	}
	return append(parts, TextPart{Rule: r.value(value, frame)})
}

func addText(parts []TextPart, text string) []TextPart {
	if text == "" {
		return parts
	}
	if last := len(parts) - 1; last >= 0 && parts[last].Rule == 0 {
		parts[last].Text += text
		return parts
	}
	return append(parts, TextPart{Text: text})
}

// foldText evaluates the text operations of the standard library on constants, exactly.
func foldText(value ssa.Value, depth int) (string, bool) {
	if text, ok := constantSQL(value); ok {
		return text, true
	}
	if literal, ok := value.(*ssa.Const); ok && literal.Value != nil && literal.Value.Kind() == constant.Int {
		if code, exact := constant.Int64Val(literal.Value); exact {
			return string(rune(code)), true
		}
	}
	call, ok := value.(*ssa.Call)
	index := 0
	if part, extracted := value.(*ssa.Extract); extracted {
		call, ok = part.Tuple.(*ssa.Call)
		index = part.Index
	}
	if !ok || depth > 32 || call.Common().StaticCallee() == nil {
		return "", false
	}
	id := libraryIdentity(call.Common().StaticCallee())
	if id.Package != "strings" || id.Receiver != "" {
		return "", false
	}
	var texts []string
	for _, argument := range call.Common().Args {
		text, ok := foldText(argument, depth+1)
		if !ok {
			return "", false
		}
		texts = append(texts, text)
	}
	if index != 0 && id.Name != "Cut" {
		return "", false
	}
	switch id.Name {
	case "CutPrefix":
		return strings.TrimPrefix(texts[0], texts[1]), true
	case "CutSuffix":
		return strings.TrimSuffix(texts[0], texts[1]), true
	case "Cut":
		before, after, _ := strings.Cut(texts[0], texts[1])
		return []string{before, after, ""}[index], index != 2
	case "TrimPrefix":
		return strings.TrimPrefix(texts[0], texts[1]), true
	case "TrimSuffix":
		return strings.TrimSuffix(texts[0], texts[1]), true
	case "ReplaceAll":
		return strings.ReplaceAll(texts[0], texts[1], texts[2]), true
	case "TrimSpace":
		return strings.TrimSpace(texts[0]), true
	}
	return "", false
}

func (r *textReader) node(node *textNode, at ssa.Value, frame *textFrame) int {
	node = node.find()
	if node.mixed {
		frame = nil
	}
	key := nodeKey{node, frame}
	if rule, ok := r.nodes[key]; ok {
		return rule
	}
	rule := r.rule()
	r.nodes[key] = rule
	if len(r.unknown) >= textReasonLimit {
		return rule
	}
	if node.empty() && node.storage && node.kept {
		r.rules[rule-1] = constantChoices("")
		return rule
	}
	if (r.t.neverGiven(at) || r.t.neverReturned(at)) && r.t.node(at) == node {
		return rule
	}
	if node.empty() {
		r.refuse(at, "text has no source that this check can read")
		return rule
	}
	if node.outside != "" {
		r.refuse(at, "text can come from "+node.outside)
	}
	var choices [][]TextPart
	for _, value := range node.from {
		if node.storage && r.t.neverGiven(value) {
			r.refuse(value, "text can come from the parameter "+value.Name()+" of "+value.Parent().String()+", which nothing in this program calls")
		}
		choices = append(choices, refer(r.value(value, frame)))
	}
	for _, format := range node.formats {
		choices = append(choices, r.format(format, 1, at, frame)...)
	}
	for _, cut := range node.splits {
		choices = append(choices, r.split(cut)...)
	}
	for _, column := range node.scans {
		if r.t.catalogName(column) {
			choices = append(choices, constantChoices(TextCatalogName)...)
		} else {
			r.refuse(column.call, "text can come from the rows of a query")
		}
	}
	seen := map[*textNode]bool{node: true}
	for _, link := range node.links {
		if link = link.find(); !seen[link] {
			seen[link] = true
			if parameter, ok := at.(*ssa.Parameter); ok && link.empty() && r.called(parameter, node) {
				continue
			}
			choices = append(choices, refer(r.node(link, at, frame)))
		}
	}
	r.rules[rule-1] = choices
	return rule
}

// called reports whether some call of the parameter's function is known without this link.
func (r *textReader) called(parameter *ssa.Parameter, node *textNode) bool {
	if len(node.from) != 0 {
		return true
	}
	return slices.ContainsFunc(node.links, func(link *textNode) bool { return !link.find().empty() })
}

func (r *textReader) boxed(value ssa.Value, frame *textFrame) [][]TextPart {
	basic, ok := value.Type().Underlying().(*types.Basic)
	switch {
	case !ok || formatsItself(value.Type()):
	case basic.Info()&types.IsString != 0:
		return [][]TextPart{refer(r.value(value, frame))}
	case basic.Info()&types.IsInteger != 0:
		return constantChoices(TextNumber)
	case basic.Info()&types.IsBoolean != 0:
		return constantChoices("true", "false")
	}
	if pkg, name := typeIdentity(value.Type()); pkg == "time" && name == "Duration" {
		return constantChoices(TextQuoted)
	}
	r.refuse(value, "a formatted "+value.Type().String()+" writes its own text")
	return nil
}

// constantOperand is the value that fmt gets for a constant of a type with no method of its own.
func constantOperand(value ssa.Value) (any, bool) {
	if box, ok := value.(*ssa.MakeInterface); ok {
		value = box.X
	}
	literal, ok := value.(*ssa.Const)
	if !ok || literal.Value == nil || formatsItself(literal.Type()) {
		return nil, false
	}
	basic, ok := literal.Type().Underlying().(*types.Basic)
	switch {
	case !ok:
		return nil, false
	case basic.Info()&types.IsString != 0:
		return constant.StringVal(literal.Value), true
	case basic.Info()&types.IsBoolean != 0:
		return constant.BoolVal(literal.Value), true
	case basic.Info()&types.IsUnsigned != 0:
		return literal.Uint64(), true
	case basic.Info()&types.IsInteger != 0:
		return literal.Int64(), true
	case basic.Kind() == types.Float64:
		return literal.Float64(), true
	}
	return nil, false
}

// printed joins operands as fmt.Sprint does, which puts a space between two that are not strings.
func (r *textReader) printed(call *ssa.Call, frame *textFrame) ([]TextPart, bool) {
	operands, ordered := r.t.flow.elements(call.Common().Args[0], call)
	if !ordered {
		return nil, false
	}
	var parts []TextPart
	spaced := false
	for index, operand := range operands {
		box, ok := operand.(*ssa.MakeInterface)
		if !ok {
			return nil, false
		}
		text := textType(box.X.Type())
		if index != 0 && spaced && !text {
			parts = addText(parts, " ")
		}
		spaced = !text
		if literal, ok := constantOperand(operand); ok {
			parts = addText(parts, fmt.Sprint(literal))
		} else {
			parts = append(parts, TextPart{Rule: r.value(operand, frame)})
		}
	}
	return parts, true
}

// formatVerb captures a verb's flags, argument number, width with precision, and letter.
var formatVerb = regexp.MustCompile(`%([-+# 0]*)(?:\[(\d+)\])?(\d*(?:\.\d*)?)([a-zA-Z%])`)

// format reads a call of fmt whose arguments from the first on are a format and its operands.
func (r *textReader) format(call *ssa.Call, first int, at ssa.Value, frame *textFrame) [][]TextPart {
	if text, ok := foldText(call.Common().Args[first], 0); ok {
		return r.formatted(text, call, first, at, frame)
	}
	texts, few := r.oneOf(call.Common().Args[first], frame)
	if !few || len(texts) > textsLimit {
		r.refuse(at, "a format is not constant text")
		return nil
	}
	var choices [][]TextPart
	for _, text := range texts {
		choices = append(choices, r.formatted(text, call, first, at, frame)...)
	}
	return choices
}

func (r *textReader) formatted(text string, call *ssa.Call, first int, at ssa.Value, frame *textFrame) [][]TextPart {
	operands, positional := r.t.flow.elements(call.Common().Args[first+1], call)
	var parts []TextPart
	next, last := 0, 0
	for _, match := range formatVerb.FindAllStringSubmatchIndex(text, -1) {
		parts = addText(parts, text[last:match[0]])
		last = match[1]
		flags, width, verb := text[match[2]:match[3]], text[match[6]:match[7]], text[match[8]:match[9]]
		if verb == "%" {
			parts = addText(parts, "%")
			continue
		}
		if match[4] >= 0 {
			index, _ := strconv.Atoi(text[match[4]:match[5]])
			next = index - 1
		}
		if !positional || next < 0 || next >= len(operands) {
			r.refuse(at, "a format has operands that this check cannot count")
			return nil
		}
		operand := operands[next]
		next++
		if literal, ok := constantOperand(operand); ok {
			parts = addText(parts, fmt.Sprintf("%"+flags+width+verb, literal))
			continue
		}
		padded := flags + width
		if !strings.Contains("svdqt", verb) || padded != "" && (verb != "d" || padded[0] != '0' || strings.Contains(padded, ".")) {
			r.refuse(at, "a format uses "+text[match[0]:match[1]]+" in a way that this check does not read")
			return nil
		}
		if verb == "q" {
			parts = addText(parts, `"`)
		}
		parts = append(parts, TextPart{Rule: r.value(operand, frame)})
		if verb == "q" {
			parts = addText(parts, `"`)
		}
	}
	if strings.Contains(formatVerb.ReplaceAllString(text, ""), "%") {
		r.refuse(at, "a format holds a verb that this check does not read")
	}
	return [][]TextPart{addText(parts, text[last:])}
}

func nameText(text string) bool {
	return strings.ContainsFunc(text, func(char rune) bool {
		return char == '_' || char == '$' || char >= 0x80 || char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z'
	})
}

func (r *textReader) library(call *ssa.Call, id PrimitiveFunction, frame *textFrame) [][]TextPart {
	arguments := call.Common().Args
	if builderReceiver(id) && id.Name == "String" {
		if _, made := arguments[0].(*ssa.Alloc); made && r.ordered(arguments[0], nil) {
			writes := &builderWrites{reader: r, builder: arguments[0], frame: frame, entries: map[*ssa.BasicBlock]int{}, exits: map[*ssa.BasicBlock]int{}}
			return [][]TextPart{writes.until(call.Block(), call)}
		}
		text := r.rule()
		r.rules[text-1] = [][]TextPart{{}, {{Rule: r.node(r.t.collected(arguments[0]), call, frame)}, {Rule: text}}}
		return [][]TextPart{refer(text)}
	}
	if id.Package == driverPath && id.Name == "Sanitize" {
		name := r.rule()
		element := r.elements(arguments[0], call, frame)
		r.rules[name-1] = [][]TextPart{{{Text: `"`}, {Rule: element}, {Text: `"`}}, {{Rule: name}, {Text: "."}, {Rule: name}}}
		return [][]TextPart{refer(name)}
	}
	switch id.Package + "." + id.Name {
	case "strings.Join":
		if parts, ordered := r.t.flow.elements(arguments[0], call); ordered && len(parts) != 0 && len(parts) <= textsLimit {
			joined := r.joined(parts[0], frame, nil)
			for _, part := range parts[1:] {
				joined = r.joined(part, frame, r.joined(arguments[1], frame, joined))
			}
			return [][]TextPart{joined}
		}
		list := r.rule()
		element := r.elements(arguments[0], call, frame)
		separator := r.joined(arguments[1], frame, []TextPart{{Rule: element}})
		r.rules[list-1] = [][]TextPart{{}, refer(element), append(separator, TextPart{Rule: list})}
		return [][]TextPart{refer(list)}
	case "strings.Replace", "strings.ReplaceAll":
		if id.Receiver != "" {
			if choices, known := r.replaced(call, frame); known {
				return choices
			}
		} else if choices, known := r.replaceText(call, id, frame); known {
			return choices
		}
	case "strconv.Itoa", "strconv.FormatInt", "strconv.FormatUint":
		if len(arguments) == 1 {
			return constantChoices(TextNumber)
		}
		if base, ok := arguments[1].(*ssa.Const); ok && base.Int64() == 10 {
			return constantChoices(TextNumber)
		}
	case "strconv.FormatFloat":
		if verb, ok := arguments[1].(*ssa.Const); ok {
			return floatChoices(byte(verb.Int64()))
		}
	case "encoding/hex.EncodeToString", "crypto/rand.Text":
		return constantChoices(TextQuoted)
	case "time.Format":
		if layout, constant := foldText(arguments[1], 0); constant && !strings.Contains(layout, "'") {
			return constantChoices(TextQuoted)
		}
	case "strconv.FormatBool":
		return constantChoices("true", "false")
	case "time.String":
		if strings.HasSuffix(id.Receiver, "Duration") {
			return constantChoices(TextQuoted)
		}
	case "cmp.Or":
		if values, ordered := r.t.flow.elements(arguments[0], call); ordered && textType(call.Type()) {
			choices := constantChoices("")
			for _, value := range values {
				choices = append(choices, refer(r.value(value, frame)))
			}
			return choices
		}
	case "regexp.ReplaceAllStringFunc":
		if choices, ok := r.placeholders(call, frame); ok {
			return choices
		}
	case "fmt.Sprint":
		if parts, ok := r.printed(call, frame); ok {
			return [][]TextPart{parts}
		}
	case "fmt.Sprintf":
		return r.format(call, 0, call, frame)
	}
	r.refuse(call, "text comes from "+id.Package+"."+id.Name)
	return nil
}

// finish copies the rules under each replaced text, now that they are complete, and refuses a rule
// that no finite text satisfies: its flow has no source.
func (r *textReader) finish() {
	r.copyReplaced()
	for _, matched := range r.matches {
		r.copyMatches(matched)
	}
	r.rules.prune()
	if len(r.unknown) == 0 && !r.rules.finite() {
		r.unknown["text comes only from itself"] = true
	}
}

// prune drops each choice that needs a text which nothing in the program gives. Such a text is a rule
// with no choice, and a rule that loses every choice is one too. It also drops each part that is always
// empty.
func (rules Composition) prune() {
	for changed := true; changed; {
		changed = false
		for index, choices := range rules {
			rules[index] = slices.DeleteFunc(choices, func(choice []TextPart) bool {
				return slices.ContainsFunc(choice, func(part TextPart) bool { return part.Rule != 0 && len(rules[part.Rule-1]) == 0 })
			})
			changed = changed || len(choices) != 0 && len(rules[index]) == 0
		}
	}
	for changed := true; changed; {
		changed = false
		for index, choices := range rules {
			for at, choice := range choices {
				kept := slices.DeleteFunc(slices.Clone(choice), func(part TextPart) bool {
					return part.Rule != 0 && len(rules[part.Rule-1]) == 1 && len(rules[part.Rule-1][0]) == 0
				})
				if len(kept) != len(choice) {
					rules[index][at], changed = kept, true
				}
			}
		}
	}
}

// finite reports whether each rule holds at least one text.
func (rules Composition) finite() bool {
	done := make([]bool, len(rules))
	for changed := true; changed; {
		changed = false
		for index, choices := range rules {
			if !done[index] && len(choices) == 0 {
				done[index], changed = true, true
			}
			if !done[index] && slices.ContainsFunc(choices, func(choice []TextPart) bool {
				return !slices.ContainsFunc(choice, func(part TextPart) bool { return part.Rule != 0 && !done[part.Rule-1] })
			}) {
				done[index], changed = true, true
			}
		}
	}
	return !slices.Contains(done, false)
}

// compact drops the rules that the statement does not reach and those that only name another.
func (rules Composition) compact() Composition {
	target := func(rule int) int {
		for range rules {
			choices := rules[rule-1]
			if len(choices) != 1 || len(choices[0]) != 1 || choices[0][0].Rule == 0 || choices[0][0].Rule == rule {
				break
			}
			rule = choices[0][0].Rule
		}
		return rule
	}
	numbers := map[int]int{}
	var kept []int
	number := func(rule int) int {
		rule = target(rule)
		if numbers[rule] == 0 {
			kept = append(kept, rule)
			numbers[rule] = len(kept)
		}
		return numbers[rule]
	}
	number(1)
	var result Composition
	for index := 0; index < len(kept); index++ {
		var choices [][]TextPart
		seen := map[string]bool{}
		for _, choice := range rules[kept[index]-1] {
			parts := make([]TextPart, 0, len(choice))
			var key []byte
			for _, part := range choice {
				if part.Rule != 0 {
					part.Rule = number(part.Rule)
				}
				parts = append(parts, part)
				key = strconv.AppendQuote(strconv.AppendInt(key, int64(part.Rule), 10), part.Text)
			}
			if !seen[string(key)] {
				seen[string(key)] = true
				choices = append(choices, parts)
			}
		}
		result = append(result, choices)
	}
	return result
}

// textsLimit bounds the statements that a composition is spelled out as.
const textsLimit = 64

// texts spells out a composition that holds few texts. A computed number that is no part of a name
// is written as 1, which PostgreSQL reads as it reads each other number.
func (rules Composition) texts() ([]string, bool) {
	spelled, few := rules.spell(textsLimit)
	if !few || slices.ContainsFunc(spelled, func(text string) bool {
		return strings.ContainsAny(text, TextQuoted+TextCatalogName) || namedNumber.MatchString(text)
	}) {
		return nil, false
	}
	result := make([]string, 0, len(spelled))
	for _, text := range spelled {
		result = append(result, strings.ReplaceAll(text, TextNumber, "1"))
	}
	return result, true
}

// spell lists the texts of a composition that holds no more than the limit.
func (rules Composition) spell(limit int) ([]string, bool) {
	if len(rules) == 0 {
		return nil, true
	}
	spelled, open := make([][]string, len(rules)), make([]bool, len(rules))
	var spell func(int) bool
	spell = func(rule int) bool {
		if spelled[rule-1] != nil {
			return true
		}
		if open[rule-1] {
			return false
		}
		open[rule-1] = true
		texts := []string{}
		for _, choice := range rules[rule-1] {
			joined := []string{""}
			for _, part := range choice {
				ends := []string{part.Text}
				if part.Rule != 0 {
					if !spell(part.Rule) {
						return false
					}
					ends = spelled[part.Rule-1]
				}
				if len(joined)*len(ends) > limit {
					return false
				}
				next := make([]string, 0, len(joined)*len(ends))
				for _, text := range joined {
					for _, end := range ends {
						next = append(next, text+end)
					}
				}
				joined = next
			}
			for _, text := range joined {
				if !slices.Contains(texts, text) {
					texts = append(texts, text)
				}
			}
			if len(texts) > limit {
				return false
			}
		}
		spelled[rule-1], open[rule-1] = texts, false
		return true
	}
	if len(rules) == 0 || !spell(1) {
		return nil, false
	}
	return spelled[0], true
}

// namedNumber finds a computed number that is part of a name, or beside other digits.
var namedNumber = regexp.MustCompile(`[\pL_0-9\x01]\x01|\$[\pL_0-9]+\$\x01|\x01[\pL_$0-9]`)

// statements lists the separate texts that value can be. A copy of a whole text keeps its
// sources apart, so that the callers of one execution helper are not read as one statement.
func (t *textFlow) statements(value ssa.Value) ([]framedValue, []string) {
	w := &statementWalk{textReader: &textReader{t: t, unknown: map[string]bool{}}, seen: map[insideKey]bool{}, nodes: map[nodeKey]bool{}}
	w.visit(framedValue{value: value}, nil)
	reasons := make([]string, 0, len(w.unknown))
	for reason := range w.unknown {
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)
	return w.roots, reasons
}

type statementWalk struct {
	*textReader
	roots []framedValue
	seen  map[insideKey]bool
	nodes map[nodeKey]bool
}

// visit follows the text that path leads to inside a value, or the value itself.
func (w *statementWalk) visit(at framedValue, path []int) {
	if at.value == nil {
		w.roots = append(w.roots, framedValue{value: ssa.NewConst(constant.MakeString(""), types.Typ[types.String])})
		return
	}
	if len(path) == 0 && w.t.judged(at.value) {
		return
	}
	at.frame = framed(at.value, at.frame)
	key := insideKey{at.value, pathText(path), at.frame}
	if w.seen[key] {
		return
	}
	w.seen[key] = true
	if passed, ok := w.t.passedSQL(at.value); ok && at.frame == nil {
		for _, statement := range passed {
			w.visit(framedValue{value: statement}, nil)
		}
		return
	}
	if len(path) == 0 && !w.copies(at) {
		w.roots = append(w.roots, at)
		return
	}
	if load, ok := at.value.(*ssa.UnOp); ok && len(path) == 0 {
		if text, ok := w.t.flow.embedded[load.X]; ok {
			w.roots = append(w.roots, framedValue{value: ssa.NewConst(constant.MakeString(text), types.Typ[types.String])})
			if w.t.node(load.X).element().empty() || len(w.t.node(load).links) == 1 && w.t.node(load).links[0].find().empty() {
				return
			}
		}
	}
	if steps, known := w.step(at, path); known {
		for _, step := range steps {
			w.visit(step.framedValue, step.path)
		}
		return
	}
	if load, ok := at.value.(*ssa.UnOp); ok && load.Op == token.MUL {
		if reason := w.t.ungiven(load.X); reason != "" {
			w.refuse(at.value, "a statement can come from "+reason)
		}
	}
	node := w.t.node(at.value)
	if len(path) != 0 {
		node = w.t.inner(at.value.Type(), path)
	}
	w.follow(node, at)
}

// copies reports a value that only passes on a text that another value holds.
func (w *statementWalk) copies(at framedValue) bool {
	switch value := at.value.(type) {
	case *ssa.ChangeType, *ssa.UnOp, *ssa.Phi, *ssa.Parameter, *ssa.FreeVar, *ssa.Field, *ssa.Lookup, *ssa.Index, *ssa.Extract, *ssa.TypeAssert:
		return true
	case *ssa.MakeInterface:
		return textType(value.X.Type()) && !formatsItself(value.X.Type())
	case *ssa.Call:
		target := value.Common().StaticCallee()
		_, builtin := value.Common().Value.(*ssa.Builtin)
		return !builtin && (target == nil || w.t.flow.isApplication(target) && len(target.Blocks) != 0)
	}
	return false
}

func (w *statementWalk) follow(node *textNode, at framedValue) {
	node = node.find()
	if node.mixed {
		at.frame = nil
	}
	if w.nodes[nodeKey{node, at.frame}] {
		return
	}
	w.nodes[nodeKey{node, at.frame}] = true
	if (w.t.neverGiven(at.value) || w.t.neverReturned(at.value)) && w.t.node(at.value) == node {
		return
	}
	if node.empty() {
		w.refuse(at.value, "a statement has no source that this check can read")
	}
	if node.outside != "" {
		w.refuse(at.value, "a statement can come from "+node.outside)
	}
	for _, cut := range node.splits {
		for _, part := range w.split(cut) {
			w.roots = append(w.roots, framedValue{value: ssa.NewConst(constant.MakeString(partsText(part)), types.Typ[types.String])})
		}
	}
	for _, column := range node.scans {
		if !w.t.catalogDefinition(column) {
			w.refuse(column.call, "a statement can come from the rows of a query")
		}
	}
	for _, source := range node.from {
		w.visit(framedValue{source, at.frame}, nil)
	}
	for _, link := range node.links {
		link = link.find()
		if parameter, ok := at.value.(*ssa.Parameter); ok && link.empty() && w.called(parameter, node) {
			continue
		}
		w.follow(link, at)
	}
}
