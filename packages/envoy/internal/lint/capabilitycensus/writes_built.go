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

const builtPart = " $0 "

const maxBuiltTexts = 1024

func (w *writesWalk) unread(statement writeStatement, at reading) {
	const unread = "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write"
	entry, named := w.table.BuiltReads[statement.key]
	built := w.builder(statement, entry.Functions, entry.Uncalled)
	if !named {
		advice := "name the statement with a constant"
		if built.read && built.hash != "" && len(built.others) == 0 && len(built.writes) == 0 {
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
	case built.hash == "" && built.read:
		w.report(at.fn, at.at, unread+", and its entry of Census.BuiltReads cannot pin code whose dependencies the census cannot pin"+
			"; its text takes "+strings.Join(built.others, "; "), "build the statement from constants, declarations nothing assigns and functions of the module")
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

func (w *writesWalk) judgeBuilt(statement writeStatement, at reading, built builtText) {
	texts, more := w.c.code.builtTexts(built.in, built.text)
	if more {
		pieces := slices.Concat(built.pieces, w.c.code.builtJoins(built.in, built.text))
		if unproven := w.unprovenPieces(pieces); len(unproven) > 0 {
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
		if calls := read.unprovenCalls(); len(calls) > 0 {
			calling = append(calling, text)
			for _, name := range calls {
				if !slices.Contains(unproven, name) {
					unproven = append(unproven, name)
				}
			}
			read.unproven = nil
		}
		reads[index] = read
	}
	if len(calling) > 0 {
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

type builtKey struct {
	site      SiteKey
	functions string
}

func (w *writesWalk) builder(statement writeStatement, functions, uncalled []string) builtText {
	if w.c.code == nil {
		w.c.code = newBuiltCodeWithBoundaries(w.c.prog, w.c.collectionBoundaries)
	}
	code := w.c.code.underConditions(w.c.code.collectionConditions(uncalled, w.table.Seams))
	key := builtKey{site: statement.key, functions: strings.Join(functions, "\n")}
	if built, ok := code.built[key]; ok {
		return built
	}
	built := w.build(code, statement, functions)
	code.built[key] = built
	return built
}

func (w *writesWalk) build(code *builtCode, statement writeStatement, functions []string) builtText {
	return w.buildUnder(code, statement, functions, code.conditions)
}

func (w *writesWalk) buildUnder(code *builtCode, statement writeStatement, functions []string, conditions []program.ProofCondition) builtText {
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
		sources := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
		others, _ := code.followSourcesUnder(fn, sent.Text, lines, sources, false, conditions)
		built := builtText{read: true, others: others, in: fn, text: &sent.Text}
		if !code.statementCodeUnder(fn, lines, conditions) {
			lines[""] = true
			built.others = append(built.others, "the function "+fn.Name+", whose dependencies the census cannot pin")
		}
		for _, name := range functions {
			if pinned := code.funcs[name]; pinned != nil {
				lines["func "+pinned.Name+" "+pinned.Code] = true
				sources["func "+pinned.Name+" "+pinned.Code] = true
				if !code.statementCodeUnder(pinned, lines, conditions) {
					lines[""] = true
					built.others = append(built.others, "the function "+pinned.Name+", whose dependencies the census cannot pin")
				}
				others, unpinned := code.followSourcesUnder(pinned, program.Text{Kind: program.TextAll, Of: returnedTexts(pinned)}, lines, sources, true, conditions)
				built.others = append(built.others, others...)
				if len(unpinned) > 0 {
					lines[""] = true
				}
			} else if hash, found := code.hashes[name]; found {
				lines["func "+name+" "+hash] = true
				sources["func "+name+" "+hash] = true
				if code.ownCodeUnder(name, conditions) == "" {
					lines[""] = true
					built.others = append(built.others, "the function "+name+", whose dependencies the census cannot pin")
				}
			} else {
				built.missing = append(built.missing, name)
			}
		}
		built.hash = linesHash(lines)
		for line := range sources {
			kind, rest, _ := strings.Cut(line, " ")
			name, _, _ := strings.Cut(rest, " ")
			var pieces []string
			var placed map[string]bool
			switch {
			case kind == "func" && code.funcs[name] != nil:
				held := code.funcs[name]
				pieces = held.Pieces
				elsewhere := slices.Concat(held.Calls, held.Built)
				for _, sent := range held.Sent {
					elsewhere = append(elsewhere, sent.Text)
				}
				placed = placedPieces(returnedTexts(held), elsewhere)
			case kind == "decl":
				if declared, _, _ := code.effectiveDeclaration(name); declared != nil {
					pieces = declared.Pieces
					placed = placedPieces([]program.Text{declared.Value}, nil)
				}
			case kind == "map" && code.maps[name] != nil:
				pieces = code.maps[name].Pieces
			case kind == "field":
				for _, literal := range code.fields[name] {
					pieces = append(pieces, sqltext.Collapse(literal.Text))
				}
			case kind == "literal":
				pieces = []string{rest}
			}
			for _, piece := range pieces {
				built.pieces = append(built.pieces, piece)
				takes, ok := code.takes[piece]
				if !ok {
					takes = keyedwrite.Writes(piece) || pieceTakes(piece)
					code.takes[piece] = takes
				}
				if takes && (keyedwrite.Writes(piece) || !placed[piece]) {
					built.writes = append(built.writes, strconv.Quote(piece))
				}
			}
		}
		slices.Sort(built.others)
		built.others = slices.Compact(built.others)
		slices.Sort(built.pieces)
		built.pieces = slices.Compact(built.pieces)
		slices.Sort(built.writes)
		built.writes = slices.Compact(built.writes)
		return built
	}
	return builtText{}
}

func returnedTexts(fn *program.TextFunc) []program.Text {
	if len(fn.Results) == 0 {
		return fn.Returns
	}
	var texts []program.Text
	count := 0
	for _, result := range fn.Results {
		if len(result) > 0 {
			texts = result
			count += len(result)
		}
	}
	if count == len(texts) {
		return texts
	}
	texts = make([]program.Text, 0, count)
	for _, result := range fn.Results {
		texts = append(texts, result...)
	}
	return texts
}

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

func placedPieces(texts, elsewhere []program.Text) map[string]bool {
	var shallow []string
	deep := map[string]bool{}
	readable := true
	var visit func(text program.Text, top bool)
	visit = func(text program.Text, top bool) {
		switch text.Kind {
		case program.TextOther, program.TextCycle, program.TextDeps:
			readable = false
		case program.TextConst:
			if top {
				shallow = append(shallow, sqltext.Collapse(text.Name))
			} else {
				deep[sqltext.Collapse(text.Name)] = true
			}
		}
		for _, each := range text.Of {
			visit(each, top && (text.Kind == program.TextJoin || text.Kind == program.TextAll))
		}
	}
	var rendered []string
	for _, text := range texts {
		visit(text, true)
		each, ok := shallowTexts(text)
		if !ok {
			return nil
		}
		rendered = append(rendered, each...)
	}
	for _, text := range elsewhere {
		visit(text, false)
	}
	if !readable {
		return nil
	}
	for _, each := range rendered {
		read := scanSQL(uncommented(sqltext.Collapse(lineCommentsCut(each))), nil)
		if read.unread != "" || read.takes() {
			return nil
		}
	}
	placed := map[string]bool{}
	for _, piece := range shallow {
		if !deep[piece] {
			placed[piece] = true
		}
	}
	return placed
}

func shallowTexts(text program.Text) ([]string, bool) {
	switch text.Kind {
	case program.TextConst:
		return []string{text.Name}, true
	case program.TextJoin:
		segments := make([][]string, 0, len(text.Of))
		for _, each := range text.Of {
			segment, ok := shallowTexts(each)
			if !ok {
				return nil, false
			}
			segments = append(segments, segment)
		}
		return productOf(segments, func(text, each string) string { return text + each })
	case program.TextAll:
		var texts []string
		for _, each := range text.Of {
			alternatives, ok := shallowTexts(each)
			if !ok {
				return nil, false
			}
			texts = append(texts, alternatives...)
		}
		slices.Sort(texts)
		texts = slices.Compact(texts)
		return texts, len(texts) <= maxBuiltTexts
	}
	return []string{builtPart}, true
}

func pieceReadings(piece string) []string {
	return []string{piece, "'" + piece, piece + "'", "'" + piece + "'"}
}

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

func (code *builtCode) builtTexts(in *program.TextFunc, text *program.Text) (texts []string, more bool) {
	if held, ok := code.rendered[text]; ok {
		return held.texts, held.more
	}
	r := newTextRenderer(code)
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

func (code *builtCode) builtJoins(in *program.TextFunc, text *program.Text) []string {
	if joins, ok := code.joins[text]; ok {
		return joins
	}
	read := &joinReading{joins: map[string]bool{}}
	r := newRenderer[[]string](code, read)
	r.exact = newTextRenderer(code)
	for _, each := range r.render(&renderFrame{fn: in}, *text) {
		read.joins[each] = true
	}
	var joins []string
	for each := range read.joins {
		joins = append(joins, uncommented(sqltext.Collapse(lineCommentsCut(each))))
	}
	slices.Sort(joins)
	joins = slices.Compact(joins)
	code.joins[text] = joins
	return joins
}

type rendering struct {
	texts []string
	more  bool
}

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

type renderer[T any] struct {
	code          *builtCode
	read          textReading[T]
	exact         *renderer[[]string]
	decls, params map[string]T
	active        map[string]bool
	more          bool
}

func newRenderer[T any](code *builtCode, read textReading[T]) *renderer[T] {
	return &renderer[T]{code: code, read: read, decls: map[string]T{}, params: map[string]T{}, active: map[string]bool{}}
}

func newTextRenderer(code *builtCode) *renderer[[]string] {
	r := newRenderer[[]string](code, wholeTexts{})
	r.exact = r
	return r
}

type textReading[T any] interface {
	part() T
	of(texts ...string) T
	union(a, b T) (T, bool)
	product(segments []T) (T, bool)
	repeat(t T, times []int) T
	quote(t T) T
}

type wholeTexts struct{}

func (wholeTexts) part() []string {
	return []string{builtPart}
}

func (wholeTexts) of(texts ...string) []string {
	return slices.Clone(texts)
}

func (wholeTexts) union(a, b []string) ([]string, bool) {
	texts := append(a, b...)
	slices.Sort(texts)
	texts = slices.Compact(texts)
	return texts, len(texts) <= maxBuiltTexts
}

func (wholeTexts) product(segments [][]string) ([]string, bool) {
	return productOf(segments, func(text, each string) string { return text + each })
}

func (wholeTexts) repeat(texts []string, times []int) []string {
	var repeated []string
	for _, each := range texts {
		for _, n := range times {
			repeated = append(repeated, strings.Repeat(each, n))
		}
	}
	return repeated
}

func (wholeTexts) quote(texts []string) []string {
	quoted := make([]string, 0, len(texts))
	for _, each := range texts {
		quoted = append(quoted, strconv.Quote(each))
	}
	return quoted
}

func productOf(segments [][]string, join func(text, each string) string) ([]string, bool) {
	texts := []string{""}
	for _, segment := range segments {
		if len(texts)*len(segment) > maxBuiltTexts {
			return nil, false
		}
		joined := make([]string, 0, len(texts)*len(segment))
		for _, text := range texts {
			for _, each := range segment {
				joined = append(joined, join(text, each))
			}
		}
		slices.Sort(joined)
		texts = slices.Compact(joined)
	}
	return texts, true
}

type joinReading struct {
	wholeTexts
	joins map[string]bool
	full  bool
}

func (j *joinReading) product(segments [][]string) ([]string, bool) {
	texts, ok := productOf(segments, j.join)
	return texts, ok && !j.full
}

func (j *joinReading) join(text, each string) string {
	if text == "" || each == "" {
		return text + each
	}
	joined := text + each
	if len(j.joins) < maxBuiltTexts {
		j.joins[joined] = true
	} else {
		j.full = true
	}
	return ends(joined)
}

func ends(joined string) (text string) {
	defer func() {
		if recover() != nil {
			text = joined
		}
	}()
	scanned, err := pgquery.Scan(joined)
	if err != nil || !utf8.ValidString(joined) {
		return joined
	}
	tokens := scanned.GetTokens()
	is := tokenIs(tokens)
	name := func(at int) bool {
		return at >= 0 && at < len(tokens) && (is(at, pg_query.Token_IDENT, pg_query.Token_UIDENT) ||
			tokens[at].GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD)
	}
	lead, at := 0, nextToken(tokens, -1)
	if name(at) || is(at, pg_query.Token_ASCII_46) {
		if name(at) {
			at = nextToken(tokens, at)
		}
		for is(at, pg_query.Token_ASCII_46) {
			at = nextToken(tokens, at)
			if !name(at) {
				break
			}
			at = nextToken(tokens, at)
		}
		lead = len(joined)
		if at < len(tokens) {
			lead = int(tokens[previousToken(tokens, at)].GetEnd())
		}
	}
	if is(at, pg_query.Token_ASCII_40) {
		lead = int(tokens[at].GetEnd())
	}
	trail := len(joined)
	at = previousToken(tokens, len(tokens))
	if is(at, pg_query.Token_ASCII_46) {
		trail = int(tokens[at].GetStart())
		at = previousToken(tokens, at)
	}
	if name(at) {
		trail = int(tokens[at].GetStart())
		for before := previousToken(tokens, at); is(before, pg_query.Token_ASCII_46); before = previousToken(tokens, at) {
			trail = int(tokens[before].GetStart())
			at = previousToken(tokens, before)
			if !name(at) {
				break
			}
			trail = int(tokens[at].GetStart())
		}
	}
	if lead >= trail {
		return joined
	}
	return joined[:lead] + builtPart + joined[trail:]
}

type renderFrame struct {
	fn     *program.TextFunc
	args   []program.Text
	caller *renderFrame
	depth  int
}

func (r *renderer[T]) render(at *renderFrame, text program.Text) T {
	if r.more {
		return r.read.part()
	}
	switch text.Kind {
	case program.TextConst:
		return r.read.of(text.Name)
	case program.TextDecl:
		return r.decl(text.Name)
	case program.TextCall:
		callee := r.code.funcs[text.Name]
		if callee == nil || at.depth > 32 {
			return r.read.part()
		}
		entered := &renderFrame{fn: callee, args: text.Of, caller: at, depth: at.depth + 1}
		var texts T
		returns := callee.Returns
		if text.Result != 0 {
			if text.Result < 1 || text.Result > len(callee.Results) || callee.Results[text.Result-1] == nil {
				return r.read.part()
			}
			returns = callee.Results[text.Result-1]
		}
		for _, returned := range r.reached(entered, returns) {
			texts = r.union(texts, r.render(entered, returned))
		}
		return texts
	case program.TextParam:
		return r.param(at, text.Value)
	case program.TextPure:
		return r.pure(at, text)
	case program.TextAll:
		var texts T
		for _, each := range r.reached(at, text.Of) {
			texts = r.union(texts, r.render(at, each))
		}
		return texts
	case program.TextJoin:
		segments := make([]T, 0, len(text.Of))
		for _, each := range text.Of {
			segments = append(segments, r.render(at, each))
		}
		return r.product(segments)
	case program.TextField:
		return r.field(text.Name)
	case program.TextElem:
		return r.element(text.Name)
	}
	return r.read.part()
}

func (r *renderer[T]) reached(at *renderFrame, alternatives []program.Text) []program.Text {
	refuted := func(each program.Text) bool {
		return slices.ContainsFunc(each.When, func(guard program.TextGuard) bool {
			if guard.Param < 0 {
				return true
			}
			if at.caller == nil || guard.Param >= len(at.args) {
				return false
			}
			argument := r.exact.render(at.caller, at.args[guard.Param])
			return len(argument) == 1 && !strings.Contains(argument[0], builtPart) && (argument[0] == guard.Value) != guard.Equal
		})
	}
	if kept := slices.DeleteFunc(slices.Clone(alternatives), refuted); len(kept) > 0 {
		return kept
	}
	return alternatives
}

func (r *renderer[T]) decl(name string) T {
	if texts, ok := r.decls[name]; ok {
		return texts
	}
	declared, faults, assigned := r.code.effectiveDeclaration(name)
	key := "decl " + name
	if declared == nil || len(faults) > 0 || declared.Var && assigned || r.active[key] {
		return r.read.part()
	}
	r.active[key] = true
	texts := r.render(&renderFrame{fn: &program.TextFunc{Name: declared.Name}}, declared.Value)
	delete(r.active, key)
	r.decls[name] = texts
	return texts
}

func (r *renderer[T]) param(at *renderFrame, index int) T {
	if at.caller != nil {
		if index >= len(at.args) {
			return r.read.part()
		}
		return r.render(at.caller, at.args[index])
	}
	key := "param " + at.fn.Name + " " + strconv.Itoa(index)
	if texts, ok := r.params[key]; ok {
		return texts
	}
	if r.active[key] {
		return r.read.part()
	}
	r.active[key] = true
	var texts T
	if r.code.taken[at.fn.Name] {
		texts = r.read.part()
	}
	for _, each := range r.code.callers[at.fn.Name] {
		if index >= len(each.call.Of) {
			texts = r.union(texts, r.read.part())
			continue
		}
		texts = r.union(texts, r.render(&renderFrame{fn: each.caller}, each.call.Of[index]))
	}
	delete(r.active, key)
	r.params[key] = texts
	return texts
}

func (r *renderer[T]) pure(at *renderFrame, text program.Text) T {
	switch {
	case text.Name == "strings.Join" && len(text.Of) > 0:
		elements, separator := text.Of[:len(text.Of)-1], r.render(at, text.Of[len(text.Of)-1])
		var segments []T
		for index, element := range elements {
			if index > 0 {
				segments = append(segments, separator)
			}
			segments = append(segments, r.render(at, element))
		}
		return r.product(segments)
	case text.Name == "strings.Repeat" && len(text.Of) == 2:
		var texts T
		for _, count := range r.exact.render(at, text.Of[1]) {
			times := []int{0, 1, 2, 3}
			if n, err := strconv.Atoi(count); err == nil && n >= 0 && n <= 16 {
				times = []int{n}
			}
			texts = r.union(texts, r.read.repeat(r.render(at, text.Of[0]), times))
		}
		return texts
	case text.Name == "fmt.Sprintf" && len(text.Of) > 0:
		var texts T
		for _, format := range r.exact.render(at, text.Of[0]) {
			texts = r.union(texts, r.sprintf(at, format, text.Of[1:]))
		}
		return texts
	case text.Name == "strconv.Itoa" && len(text.Of) == 1:
		return r.render(at, text.Of[0])
	}
	return r.read.part()
}

func (r *renderer[T]) sprintf(at *renderFrame, format string, arguments []program.Text) T {
	printf := sqltext.NewPrintf(len(arguments))
	var segments []T
	start := 0
	for index := strings.IndexByte(format, '%'); index >= 0; index = strings.IndexByte(format[start:], '%') {
		index += start
		segments = append(segments, r.read.of(format[start:index]))
		verb, end, argument := printf.Directive(format, index)
		start = end
		switch {
		case verb == '%' && argument < 0:
			segments = append(segments, r.read.of("%"))
		case argument < 0 || argument >= len(arguments):
			segments = append(segments, r.read.part())
		case verb == 's' || verb == 'v' || verb == 'd':
			segments = append(segments, r.render(at, arguments[argument]))
		case verb == 'q':
			segments = append(segments, r.read.quote(r.render(at, arguments[argument])))
		default:
			segments = append(segments, r.read.part())
		}
	}
	segments = append(segments, r.read.of(format[start:]))
	return r.product(segments)
}

func (r *renderer[T]) field(name string) T {
	literals := r.code.fields[name]
	switch {
	case r.code.stored[name]:
		return r.read.part()
	case len(literals) == 0:
		return r.read.of("")
	}
	var texts T
	for _, literal := range literals {
		if !literal.Constant {
			return r.read.part()
		}
		texts = r.union(texts, r.read.of(literal.Text))
	}
	return texts
}

func (r *renderer[T]) element(name string) T {
	declared := r.code.maps[name]
	if declared == nil || !declared.Constant || r.code.mapWrites[name] {
		return r.read.part()
	}
	return r.union(r.read.of(""), r.read.of(declared.Values...))
}

func (r *renderer[T]) union(a, b T) T {
	texts, ok := r.read.union(a, b)
	if !ok {
		r.more = true
		return r.read.part()
	}
	return texts
}

func (r *renderer[T]) product(segments []T) T {
	texts, ok := r.read.product(segments)
	if !ok {
		r.more = true
		return r.read.part()
	}
	return texts
}
