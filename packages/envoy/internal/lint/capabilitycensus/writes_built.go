package capabilitycensus

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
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

// unread judges a reading of statement whose SQL the census cannot read: only an entry of
// Census.BuiltReads passes it, while the code that builds its text hashes as the entry pins it, no
// leaf of that text is one no hash holds but those the entry names, no string literal of that
// code reads as a write, a lock or a transaction's begin or end, no non-test file calls a
// function the entry holds uncalled, and each text that code builds passes as a whole statement
// does (judgeBuilt).
func (w *writesWalk) unread(statement writeStatement, at reading) {
	const unread = "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write"
	entry, named := w.table.BuiltReads[statement.key]
	built := w.builder(statement, entry.Functions)
	if !named {
		advice := "name the statement with a constant"
		if built.read && len(built.others) == 0 && len(built.writes) == 0 {
			advice += ", or name it in Census.BuiltReads with why each text it builds only reads, pinning the code that builds it, which hashes to " + built.hash
		}
		w.report(at.fn, at.at, unread, advice)
		return
	}
	w.builtMet[statement.key] = true
	others := slices.DeleteFunc(slices.Clone(built.others), func(other string) bool { return slices.Contains(entry.Leaves, other) })
	stale := slices.DeleteFunc(slices.Clone(entry.Leaves), func(leaf string) bool { return slices.Contains(built.others, leaf) })
	called := slices.DeleteFunc(slices.Clone(entry.Uncalled), func(name string) bool { return !w.c.code.called[name] })
	switch {
	case !built.read:
		w.report(at.fn, at.at, unread+", and the census holds no text of the code that builds it, so its entry of Census.BuiltReads cannot pin it", "name the statement with a constant")
	case len(built.missing) > 0:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads pins the code of "+strings.Join(built.missing, ", ")+", which the census holds no text of",
			"name each function as program.TextName does")
	case len(others) > 0:
		w.report(at.fn, at.at, unread+", and its text takes "+strings.Join(others, "; ")+", which no hash of code holds, so its entry of Census.BuiltReads cannot pin it",
			"build the text from constants, package-level declarations and functions of the module alone")
	case len(stale) > 0:
		w.report(at.fn, at.at, "Census.BuiltReads names "+strings.Join(stale, "; ")+" among the leaves of its statement's text, which the text no longer takes", "take them off the entry")
	case len(called) > 0:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads holds only while no non-test file calls "+strings.Join(called, ", ")+
			", which the program calls or takes as a value", "call it from tests alone, or name the statement with a constant")
	case len(built.writes) > 0:
		w.report(at.fn, at.at, unread+", and the code that builds it holds "+strings.Join(built.writes, ", ")+", which reads as a write, a lock or a transaction's begin or end, "+
			"so its entry of Census.BuiltReads cannot pass it", "send each text a statement of its own, built from constants")
	case built.hash != entry.Code:
		w.report(at.fn, at.at, "Census.BuiltReads pins the code that builds its statement as "+entry.Code+", and that code now hashes to "+built.hash,
			"read again each function and declaration the statement's text is built from, and pin its hash where the entry's reason holds for it, or take the entry off")
	default:
		w.judgeBuilt(statement, at, built)
	}
}

// judgeBuilt judges each text the code that builds statement's text gives (builtTexts): the calls
// of them all that provenCall cannot prove, in one report, and then each text by the other rules
// of a statement the census reads, up to the first that reports. A string literal of that code
// that no text holds, one behind a leaf the entry names, is still read alone (pieceTakes). Where
// that code can give more texts than maxBuiltTexts, which the census does not read, the one report
// names each call that provenCall cannot prove that its string literals make, read alone and as
// the code joins them (unprovenPieces, builtJoins), before the report of the texts it does not
// read.
func (w *writesWalk) judgeBuilt(statement writeStatement, at reading, built builtText) {
	texts, more := w.c.code.builtTexts(built.in, built.text)
	if more {
		pieces := slices.Concat(built.pieces, w.c.code.builtJoins(built.in, built.text))
		if unproven := w.unprovenPieces(pieces); len(unproven) > 0 && !w.admits(statement, at, "", nil) {
			w.report(at.fn, at.at, "it sends a statement whose SQL is built at run time, and the string literals of the code that builds it, alone and as it "+
				"joins them, call "+strings.Join(unproven, ", ")+", "+unprovenFault, unprovenAdvice)
		}
		w.report(at.fn, at.at, "it sends a statement whose SQL is built at run time, and the code that builds it can build more than "+strconv.Itoa(maxBuiltTexts)+
			" texts, which the census does not read, so it cannot tell each from a write", "build fewer")
		return
	}
	standing := ", a text its code builds, " + strings.TrimSpace(builtPart) + " standing for each part built at run time"
	var unproven, calling []string
	reads := make([]sqlRead, len(texts))
	for index, text := range texts {
		read := w.readSQL(text)
		if len(read.unproven) > 0 {
			calling = append(calling, text)
			for _, name := range read.unproven {
				if !slices.Contains(unproven, name) {
					unproven = append(unproven, name)
				}
			}
			read.unproven = nil
		}
		reads[index] = read
	}
	if len(calling) > 0 && !w.admits(statement, at, "", nil) {
		calls := ", which calls "
		if len(calling) > 1 {
			calls = ", and " + strconv.Itoa(len(calling)-1) + " more texts it builds, which between them call "
		}
		w.report(at.fn, at.at, "it sends "+strconv.Quote(calling[0])+standing+calls+strings.Join(unproven, ", ")+", "+unprovenFault, unprovenAdvice)
	}
	for index, text := range texts {
		if w.judgeRead(statement, at, strconv.Quote(text)+standing, text, reads[index]) {
			return
		}
	}
}

// builtText is the code that builds a statement's text at run time, as Census.BuiltReads pins it:
// its hash (builtCode.closure), each leaf of the text no hash holds, each string literal of that
// code, once, and each that reads as a write, a lock or a transaction's begin or end, quoted, and
// the function that sends the statement and the text it sends, which judgeBuilt reads; read is
// false where the census holds no text of the statement (program.TextFunc.Sent), and missing is
// each function an entry pins besides that the census holds no text of.
type builtText struct {
	read    bool
	hash    string
	others  []string
	pieces  []string
	writes  []string
	missing []string
	in      *program.TextFunc
	text    *program.Text
}

// builtKey is a statement built at run time, as builtCode keeps its code: its site, and the
// functions its entry of Census.BuiltReads pins besides, one to a line.
type builtKey struct {
	site      SiteKey
	functions string
}

// builder is the code that builds statement's text, with the code of each of functions besides,
// once for each.
func (w *writesWalk) builder(statement writeStatement, functions []string) builtText {
	if w.c.code == nil {
		w.c.code = newBuiltCode(w.c.prog)
	}
	code := w.c.code
	key := builtKey{site: statement.key, functions: strings.Join(functions, "\n")}
	if built, ok := code.built[key]; ok {
		return built
	}
	built := w.build(code, statement, functions)
	code.built[key] = built
	return built
}

// build is what builder reads of statement's code.
func (w *writesWalk) build(code *builtCode, statement writeStatement, functions []string) builtText {
	fn := code.funcs[textName(statement.fn)]
	if fn == nil || statement.fn.fn == nil {
		return builtText{}
	}
	site := statement.at.site
	if statement.at.at.IsValid() {
		site, _ = report.SiteOf(w.c.pass, statement.at.at)
	}
	for index := range fn.Sent {
		sent := &fn.Sent[index]
		if statement.fn.fn.Package.Site(sent.At) != site {
			continue
		}
		lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
		built := builtText{read: true, others: code.follow(fn, sent.Text, lines), in: fn, text: &sent.Text}
		for _, name := range functions {
			if pinned := code.funcs[name]; pinned != nil {
				lines["func "+pinned.Name+" "+pinned.Code] = true
			} else {
				built.missing = append(built.missing, name)
			}
		}
		built.hash = linesHash(lines)
		for line := range lines {
			kind, rest, _ := strings.Cut(line, " ")
			name, _, _ := strings.Cut(rest, " ")
			var pieces []string
			switch {
			case kind == "func" && code.funcs[name] != nil:
				pieces = code.funcs[name].Pieces
			case kind == "decl" && code.decls[name] != nil:
				pieces = code.decls[name].Pieces
			case kind == "map" && code.maps[name] != nil:
				pieces = code.maps[name].Pieces
			case kind == "field":
				for _, literal := range code.fields[name] {
					pieces = append(pieces, sqltext.Collapse(literal.Text))
				}
			}
			for _, piece := range pieces {
				built.pieces = append(built.pieces, piece)
				takes, ok := code.takes[piece]
				if !ok {
					takes = keyedwrite.Writes(piece) || pieceTakes(piece)
					code.takes[piece] = takes
				}
				if takes {
					built.writes = append(built.writes, strconv.Quote(piece))
				}
			}
		}
		slices.Sort(built.pieces)
		built.pieces = slices.Compact(built.pieces)
		slices.Sort(built.writes)
		built.writes = slices.Compact(built.writes)
		return built
	}
	return builtText{}
}

// pieceTakes reports whether piece, a string literal of the code that builds a statement's text,
// begins or ends a transaction, takes a lock, notifies or calls a function of lockingFunctions, as
// Postgres's scanner reads it: where any of its readings (pieceReadings) the scanner reads does,
// and where the scanner reads none.
func pieceTakes(piece string) bool {
	scanned := false
	for _, reading := range pieceReadings(piece) {
		read := scanSQL(reading, nil)
		if read.unread != "" {
			continue
		}
		if read.takes() {
			return true
		}
		scanned = true
	}
	return !scanned
}

// pieceReadings are the readings of piece, a string literal of the code that builds a statement's
// text, which is a part of the statement and can hold one end of a string literal of it: as it
// stands, as the end of a literal before it, as the start of one after it, and as both.
func pieceReadings(piece string) []string {
	return []string{piece, "'" + piece, piece + "'", "'" + piece + "'"}
}

// unprovenPieces is each call that provenCall cannot prove in any reading (pieceReadings) the
// scanner reads of each of pieces, parts of a statement's text that the code that builds it holds
// or joins, once each.
func (w *writesWalk) unprovenPieces(pieces []string) []string {
	var unproven []string
	for _, piece := range pieces {
		for _, reading := range pieceReadings(piece) {
			for _, name := range w.readSQL(reading).unproven {
				if !slices.Contains(unproven, name) {
					unproven = append(unproven, name)
				}
			}
		}
	}
	return unproven
}

// builtTexts is each text the code that builds text, a statement of in's, can give, read along
// the code follow reads, each part built at run time standing as builtPart, less its line comments
// (lineCommentsCut), collapsed as the fold collapses a statement and less the block comments it
// starts with, once for each text; more is true where that code can give more than maxBuiltTexts,
// and then it answers none.
func (code *builtCode) builtTexts(in *program.TextFunc, text *program.Text) (texts []string, more bool) {
	if held, ok := code.rendered[text]; ok {
		return held.texts, held.more
	}
	r := newRenderer(code)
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

// builtJoins is what the census reads of the texts the code that builds text, a statement of
// in's, gives where it can give more than maxBuiltTexts (builtTexts): each two texts that code
// joins, read along the code as builtTexts reads it, where both hold text, joined, and each text
// it gives, each a text that stands for a join as its ends (renderer.join), cut and collapsed as
// builtTexts cuts and collapses a text, up to maxBuiltTexts joins, once each, sorted. Each is a
// part of the statement, as each string literal of that code is (pieceReadings).
func (code *builtCode) builtJoins(in *program.TextFunc, text *program.Text) []string {
	if joins, ok := code.joins[text]; ok {
		return joins
	}
	r := newRenderer(code)
	r.joins, r.exact = map[string]bool{}, newRenderer(code)
	for _, each := range r.render(&renderFrame{fn: in}, *text) {
		r.joins[each] = true
	}
	var joins []string
	for each := range r.joins {
		joins = append(joins, uncommented(sqltext.Collapse(lineCommentsCut(each))))
	}
	slices.Sort(joins)
	joins = slices.Compact(joins)
	code.joins[text] = joins
	return joins
}

// rendering is what builtTexts read of a statement's text.
type rendering struct {
	texts []string
	more  bool
}

// lineCommentsCut is text, a built statement's text before the fold collapses it, with each line
// comment Postgres's scanner reads in it cut, which still ends at its line end, but one that holds
// a part built at run time, which can hold a line end of its own; text as it is where the scanner
// does not read it. The collapsed text holds no line end, so a line comment there would run on
// over what follows it (scanSQL).
func lineCommentsCut(text string) (cut string) {
	defer func() {
		if recover() != nil {
			cut = text
		}
	}()
	scanned, err := pgquery.Scan(text)
	if err != nil || !utf8.ValidString(text) {
		return text
	}
	var out strings.Builder
	from := 0
	for _, token := range scanned.GetTokens() {
		comment := text[token.GetStart():token.GetEnd()]
		if token.GetToken() != pg_query.Token_SQL_COMMENT || strings.Contains(comment, strings.TrimSpace(builtPart)) {
			continue
		}
		out.WriteString(text[from:token.GetStart()])
		out.WriteString(" ")
		from = int(token.GetEnd())
	}
	out.WriteString(text[from:])
	return out.String()
}

// renderer reads the texts a built statement's code can give: the texts of each package-level
// declaration and of each parameter of a function no frame enters, which no frame changes, once;
// the parameters and declarations it is within, which a cycle meets as a part built at run time;
// and whether it met more texts than maxBuiltTexts. Where joins is set, as builtJoins reads a
// statement past that cap, it keeps there each join of two texts that both hold text (join), and
// exact reads each text the renderer compares or parses rather than joins (plain).
type renderer struct {
	code          *builtCode
	decls, params map[string][]string
	active        map[string]bool
	more          bool
	joins         map[string]bool
	exact         *renderer
}

func newRenderer(code *builtCode) *renderer {
	return &renderer{code: code, decls: map[string][]string{}, params: map[string][]string{}, active: map[string]bool{}}
}

// plain is the renderer that reads a text as it is: exact where joins is set, r otherwise.
func (r *renderer) plain() *renderer {
	if r.exact != nil {
		return r.exact
	}
	return r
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
			argument := r.plain().render(at.caller, at.args[guard.Param])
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
		for _, count := range r.plain().render(at, text.Of[1]) {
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
		for _, format := range r.plain().render(at, text.Of[0]) {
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

// product is each text that joins one text of each segment, in order (join), each once; none
// where a segment gives none.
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
				joined = append(joined, r.join(text, each))
			}
		}
		slices.Sort(joined)
		texts = slices.Compact(joined)
	}
	return texts
}

// join is text and then each. Where joins is set and both hold text, it keeps their join there,
// marking the renderer as having met more than maxBuiltTexts once it holds that many, and answers
// text up to its first part built at run time and each from its last, with builtPart between: a
// call that spans the two is read in the join, and the texts that stand for joins stay few, since
// each holds only its ends, between which no call spans builtPart.
func (r *renderer) join(text, each string) string {
	if r.joins == nil || text == "" || each == "" {
		return text + each
	}
	if len(r.joins) < maxBuiltTexts {
		r.joins[text+each] = true
	} else {
		r.more = true
	}
	head, _, _ := strings.Cut(text, builtPart)
	if at := strings.LastIndex(each, builtPart); at >= 0 {
		each = each[at+len(builtPart):]
	}
	return head + builtPart + each
}
