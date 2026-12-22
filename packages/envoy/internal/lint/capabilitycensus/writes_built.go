package capabilitycensus

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// How the walk of the writes reads a statement whose text is built at run time, where its entry
// of Census.BuiltReads passes the code that builds it: as each text that code can give
// (builtTexts), whole, by the rules of any statement (judgeBuilt), each part built at run time
// standing as builtPart.

// builtPart stands for each part of a built text that is built at run time: a parameter, one
// token, which no statement binds, since Postgres numbers a statement's parameters from 1. It
// stands between spaces, as the fold stands such a part, so no word of the text welds to it.
const builtPart = " $0 "

// maxBuiltTexts is the most texts the census reads of one built statement.
const maxBuiltTexts = 1024

// builtTexts is each text the code that builds text, a statement of in's, can give, read along
// the code follow reads, each part built at run time standing as builtPart, less its line comments
// (lineCommentsCut), collapsed as the fold collapses a statement and less the block comments it
// starts with, once for each text; more is true where that code can give more than maxBuiltTexts,
// and then it answers none.
func (code *builtCode) builtTexts(in *program.TextFunc, text *program.Text) (texts []string, more bool) {
	if held, ok := code.rendered[text]; ok {
		return held.texts, held.more
	}
	r := &renderer{code: code, decls: map[string][]string{}, params: map[string][]string{}, active: map[string]bool{}}
	rendered := r.render(&renderFrame{fn: in}, *text)
	if !r.more {
		for _, each := range rendered {
			texts = append(texts, uncommented(sqltext.Collapse(lineCommentsCut(each))))
		}
		slices.Sort(texts)
		texts = slices.Compact(texts)
	}
	code.rendered[text] = rendering{texts: texts, more: r.more}
	return texts, r.more
}

// rendering is what builtTexts read of a statement's text.
type rendering struct {
	texts []string
	more  bool
}

// renderer reads the texts a built statement's code can give: the texts of each package-level
// declaration and of each parameter of a function no frame enters, which no frame changes, once;
// the parameters and declarations it is within, which a cycle meets as a part built at run time;
// and whether it met more texts than maxBuiltTexts.
type renderer struct {
	code          *builtCode
	decls, params map[string][]string
	active        map[string]bool
	more          bool
}

// renderFrame is the function a text is read in and, for one entered through a call, that call's
// arguments, read in the caller's frame, as follow's frame is.
type renderFrame struct {
	fn     *program.TextFunc
	args   []program.Text
	caller *renderFrame
	depth  int
}

// render is each text text can give, read in frame at: a value no hash holds, which follow
// answers as a leaf, is a part built at run time; of a function's returns and of a local's values,
// only those whose guards its frame's arguments can meet (reached).
func (r *renderer) render(at *renderFrame, text program.Text) []string {
	part := []string{builtPart}
	if r.more {
		return part
	}
	switch text.Kind {
	case program.TextConst:
		return []string{text.Name}
	case program.TextDecl:
		return r.decl(text.Name)
	case program.TextCall:
		callee := r.code.funcs[text.Name]
		if callee == nil || at.depth > 32 {
			return part
		}
		entered := &renderFrame{fn: callee, args: text.Of, caller: at, depth: at.depth + 1}
		var texts []string
		for _, returned := range r.reached(entered, callee.Returns) {
			texts = r.union(texts, r.render(entered, returned))
		}
		return texts
	case program.TextParam:
		return r.param(at, text.Value)
	case program.TextPure:
		return r.pure(at, text)
	case program.TextAll:
		var texts []string
		for _, each := range r.reached(at, text.Of) {
			texts = r.union(texts, r.render(at, each))
		}
		return texts
	case program.TextJoin:
		segments := make([][]string, 0, len(text.Of))
		for _, each := range text.Of {
			segments = append(segments, r.render(at, each))
		}
		return r.product(segments)
	case program.TextField:
		return r.field(text.Name)
	case program.TextElem:
		return r.element(text.Name)
	}
	return part
}

// reached is each of alternatives, a function's returns or a local's values read in frame at,
// whose guards (program.Text.When) the frame's arguments do not refute: a guard of no parameter
// refutes, and a guard of one refutes where its argument, read in the caller's frame, gives one
// text, with no part built at run time, that the guard does not meet. Where every alternative is
// refuted the census has misread the guards, and it reads them all.
func (r *renderer) reached(at *renderFrame, alternatives []program.Text) []program.Text {
	refuted := func(each program.Text) bool {
		return slices.ContainsFunc(each.When, func(guard program.TextGuard) bool {
			if guard.Param < 0 {
				return true
			}
			if at.caller == nil || guard.Param >= len(at.args) {
				return false
			}
			argument := r.render(at.caller, at.args[guard.Param])
			return len(argument) == 1 && !strings.Contains(argument[0], builtPart) && (argument[0] == guard.Value) != guard.Equal
		})
	}
	if kept := slices.DeleteFunc(slices.Clone(alternatives), refuted); len(kept) > 0 {
		return kept
	}
	return alternatives
}

// decl is each text the package-level declaration name can give: its declared value's, where no
// function of the module assigns it.
func (r *renderer) decl(name string) []string {
	if texts, ok := r.decls[name]; ok {
		return texts
	}
	declared := r.code.decls[name]
	key := "decl " + name
	if declared == nil || declared.Var && r.code.assigned[name] || r.active[key] {
		return []string{builtPart}
	}
	r.active[key] = true
	texts := r.render(&renderFrame{fn: &program.TextFunc{Name: declared.Name}}, declared.Value)
	delete(r.active, key)
	r.decls[name] = texts
	return texts
}

// param is each text parameter index of the function of frame at can give: its argument's, read
// in the caller's frame, where the frame was entered through a call, and otherwise the argument of
// each call of the module that hands it one, and a part built at run time where the module takes
// the function as a value.
func (r *renderer) param(at *renderFrame, index int) []string {
	part := []string{builtPart}
	if at.caller != nil {
		if index >= len(at.args) {
			return part
		}
		return r.render(at.caller, at.args[index])
	}
	key := "param " + at.fn.Name + " " + strconv.Itoa(index)
	if texts, ok := r.params[key]; ok {
		return texts
	}
	if r.active[key] {
		return part
	}
	r.active[key] = true
	var texts []string
	if r.code.taken[at.fn.Name] {
		texts = part
	}
	for _, each := range r.code.callers[at.fn.Name] {
		if index >= len(each.call.Of) {
			texts = r.union(texts, part)
			continue
		}
		texts = r.union(texts, r.render(&renderFrame{fn: each.caller}, each.call.Of[index]))
	}
	delete(r.active, key)
	r.params[key] = texts
	return texts
}

// pure is each text a call of a pure string function can give: strings.Join's elements joined
// by its separator, strings.Repeat's text repeated as often as its count says (zero to three
// times where the census holds no count, which holds each pair of tokens more repeats can hold),
// fmt.Sprintf's format with each verb's argument where the verb prints a string or an integer as
// it is (%s, %v, %d) or quotes it (%q), and strconv.Itoa's digits.
func (r *renderer) pure(at *renderFrame, text program.Text) []string {
	part := []string{builtPart}
	switch {
	case text.Name == "strings.Join" && len(text.Of) > 0:
		elements, separator := text.Of[:len(text.Of)-1], r.render(at, text.Of[len(text.Of)-1])
		var segments [][]string
		for index, element := range elements {
			if index > 0 {
				segments = append(segments, separator)
			}
			segments = append(segments, r.render(at, element))
		}
		return r.product(segments)
	case text.Name == "strings.Repeat" && len(text.Of) == 2:
		var texts []string
		for _, count := range r.render(at, text.Of[1]) {
			times := []int{0, 1, 2, 3}
			if n, err := strconv.Atoi(count); err == nil && n >= 0 && n <= 16 {
				times = []int{n}
			}
			for _, repeated := range r.render(at, text.Of[0]) {
				for _, n := range times {
					texts = r.union(texts, []string{strings.Repeat(repeated, n)})
				}
			}
		}
		return texts
	case text.Name == "fmt.Sprintf" && len(text.Of) > 0:
		var texts []string
		for _, format := range r.render(at, text.Of[0]) {
			texts = r.union(texts, r.sprintf(at, format, text.Of[1:]))
		}
		return texts
	case text.Name == "strconv.Itoa" && len(text.Of) == 1:
		return r.render(at, text.Of[0])
	}
	return part
}

// sprintf is each text fmt.Sprintf gives of format and arguments, read in frame at: a verb pure
// does not read, and a directive fmt prints a complaint for, is a part built at run time.
func (r *renderer) sprintf(at *renderFrame, format string, arguments []program.Text) []string {
	printf := sqltext.NewPrintf(len(arguments))
	var segments [][]string
	start := 0
	for index := strings.IndexByte(format, '%'); index >= 0; index = strings.IndexByte(format[start:], '%') {
		index += start
		segments = append(segments, []string{format[start:index]})
		verb, end, argument := printf.Directive(format, index)
		start = end
		switch {
		case verb == '%' && argument < 0:
			segments = append(segments, []string{"%"})
		case argument < 0 || argument >= len(arguments):
			segments = append(segments, []string{builtPart})
		case verb == 's' || verb == 'v' || verb == 'd':
			segments = append(segments, r.render(at, arguments[argument]))
		case verb == 'q':
			var quoted []string
			for _, each := range r.render(at, arguments[argument]) {
				quoted = append(quoted, strconv.Quote(each))
			}
			segments = append(segments, quoted)
		default:
			segments = append(segments, []string{builtPart})
		}
	}
	segments = append(segments, []string{format[start:]})
	return r.product(segments)
}

// field is each text the string field name can give: each value the module's composite literals
// set it to, where no function stores into it and each sets it to a constant, "" where none sets
// it.
func (r *renderer) field(name string) []string {
	if r.code.stored[name] {
		return []string{builtPart}
	}
	texts := []string{}
	for _, literal := range r.code.fields[name] {
		if !literal.Constant {
			return []string{builtPart}
		}
		texts = r.union(texts, []string{literal.Text})
	}
	if len(texts) == 0 {
		return []string{""}
	}
	return texts
}

// element is each text an element of the package-level map name can give: each value its literal
// holds, where it holds only constants and no function writes it or hands it on, and "", which a
// key it does not hold gives.
func (r *renderer) element(name string) []string {
	declared := r.code.maps[name]
	if declared == nil || !declared.Constant || r.code.mapWrites[name] {
		return []string{builtPart}
	}
	return r.union([]string{""}, declared.Values)
}

// union is the texts of both, each once, sorted; it marks the renderer as having met more than
// maxBuiltTexts where they do.
func (r *renderer) union(texts, more []string) []string {
	texts = append(texts, more...)
	slices.Sort(texts)
	texts = slices.Compact(texts)
	if len(texts) > maxBuiltTexts {
		r.more = true
		return []string{builtPart}
	}
	return texts
}

// product is each text that joins one text of each segment, in order, each once; none where a
// segment gives none.
func (r *renderer) product(segments [][]string) []string {
	texts := []string{""}
	for _, segment := range segments {
		if len(texts)*len(segment) > maxBuiltTexts {
			r.more = true
			return []string{builtPart}
		}
		joined := make([]string, 0, len(texts)*len(segment))
		for _, text := range texts {
			for _, each := range segment {
				joined = append(joined, text+each)
			}
		}
		slices.Sort(joined)
		texts = slices.Compact(joined)
	}
	return texts
}
