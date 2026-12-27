package capabilitycensus

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

type builtCode struct {
	funcs     map[string]*program.TextFunc
	decls     map[string]*program.TextDeclaration
	hashes    map[string]string
	own       map[string]string
	unread    map[string][]string
	assigned  map[string]bool
	initOnly  map[string]bool
	taken     map[string]bool
	callers   map[string][]textCall
	fields    map[string][]program.FieldLiteral
	stored    map[string]bool
	maps      map[string]*program.TextMap
	mapWrites map[string]bool
	called    map[string]bool
	built     map[builtKey]builtText
	rendered  map[*program.Text]rendering
	joins     map[*program.Text][]string
	takes     map[string]bool
}

type textCall struct {
	line   string
	caller *program.TextFunc
	call   program.TextCallGraph
}

func newBuiltCode(prog *program.Program) *builtCode {
	code := &builtCode{funcs: map[string]*program.TextFunc{}, decls: map[string]*program.TextDeclaration{}, hashes: map[string]string{}, unread: map[string][]string{},
		own: map[string]string{}, assigned: map[string]bool{}, initOnly: map[string]bool{}, taken: map[string]bool{}, callers: map[string][]textCall{}, fields: map[string][]program.FieldLiteral{},
		stored: map[string]bool{}, maps: map[string]*program.TextMap{}, mapWrites: map[string]bool{}, called: map[string]bool{},
		built: map[builtKey]builtText{}, rendered: map[*program.Text]rendering{}, joins: map[*program.Text][]string{}, takes: map[string]bool{}}
	hashNames := map[string][]string{}
	for _, pkg := range prog.Packages {
		for index := range pkg.Texts {
			fn := pkg.Texts[index]
			code.funcs[fn.Name], code.own[fn.Name] = &fn, fn.Code
		}
		for index := range pkg.Declarations {
			declared := &pkg.Declarations[index]
			code.decls[declared.Name] = declared
		}
		for _, name := range pkg.AssignedVars {
			if !slices.Contains(pkg.InitAssignedVars, name) {
				code.assigned[name] = true
			}
		}
		for _, name := range pkg.InitAssignedVars {
			code.initOnly[name] = true
		}
		for _, each := range pkg.Hashes {
			code.hashes[each.Name], code.own[each.Name] = each.Code, each.Code
			hashNames[each.Name] = each.Names
		}
		for _, name := range pkg.Taken {
			code.taken[name] = true
			code.called[name] = true
		}
		for _, literal := range pkg.FieldLiterals {
			code.fields[literal.Field] = append(code.fields[literal.Field], literal)
		}
		for _, field := range pkg.FieldStores {
			code.stored[field] = true
		}
		for index := range pkg.Maps {
			code.maps[pkg.Maps[index].Name] = &pkg.Maps[index]
		}
		for _, name := range pkg.MapWrites {
			code.mapWrites[name] = true
		}
		for _, name := range pkg.CalledExported {
			code.called[name] = true
		}
	}
	named := map[string]string{}
	namedUnread := map[string][]string{}
	for name, fn := range code.funcs {
		if len(fn.Names) > 0 {
			named[name], namedUnread[name] = code.namedCode("func "+name, fn.Code, fn.Names)
		}
	}
	for name, names := range hashNames {
		if len(names) > 0 {
			named[name], namedUnread[name] = code.namedCode("func "+name, code.hashes[name], names)
		}
	}
	for name, hash := range named {
		if fn := code.funcs[name]; fn != nil {
			fn.Code = hash
		} else {
			code.hashes[name] = hash
		}
	}
	code.unread = namedUnread
	for _, pkg := range prog.Packages {
		for index := range pkg.Texts {
			fn := code.funcs[pkg.Texts[index].Name]
			for _, call := range fn.Calls {
				code.callers[call.Name] = append(code.callers[call.Name], textCall{line: "func " + fn.Name + " " + fn.Code, caller: fn, call: call})
			}
		}
		for index := range pkg.Declarations {
			declared := &pkg.Declarations[index]
			holder := &program.TextFunc{Name: declared.Name, Code: declared.Code}
			var calls func(text program.Text)
			calls = func(text program.Text) {
				if text.Kind == program.TextCall {
					code.callers[text.Name] = append(code.callers[text.Name], textCall{line: "decl " + declared.Name + " " + declared.Code, caller: holder, call: program.TextCallGraph{Text: text}})
				}
				for _, each := range text.Of {
					calls(each)
				}
			}
			calls(declared.Value)
		}
	}
	return code
}

func (code *builtCode) withNames(line, own string, names []string) string {
	hash, unread := code.namedCode(line, own, names)
	if len(unread) > 0 {
		return ""
	}
	return hash
}

func (code *builtCode) namedCode(line, own string, names []string) (string, []string) {
	if own == "" {
		return "", []string{"the code of " + line + ", which the census cannot pin"}
	}
	if len(names) == 0 {
		return own, nil
	}
	lines := map[string]bool{line + " " + own: true}
	var unread []string
	for _, name := range names {
		_, unpinned := code.followFrom(&program.TextFunc{Name: line}, program.Text{Kind: program.TextDecl, Name: name}, lines, false)
		unread = append(unread, unpinned...)
	}
	return linesHash(lines), unread
}

func textName(n *node) string {
	switch {
	case n.object != nil:
		return program.TextName(n.object)
	case n.fn != nil && n.lit == nil && n.fn.Function.Name != "":
		return n.fn.Package.Path + "." + n.fn.Function.Name
	}
	return ""
}

func (code *builtCode) statements(n *node) (hashes []string, others [][]string) {
	fn := code.funcs[textName(n)]
	if fn == nil {
		return nil, nil
	}
	for _, text := range fn.Built {
		hash, unread := code.closure(fn, text)
		hashes, others = append(hashes, hash), append(others, unread)
	}
	return hashes, others
}

func (code *builtCode) closure(in *program.TextFunc, text program.Text) (string, []string) {
	lines := map[string]bool{"func " + in.Name + " " + in.Code: true}
	if in.Code == "" {
		lines[""] = true
	}
	others := code.follow(in, text, lines)
	others = append(others, code.unread[in.Name]...)
	if in.Code == "" {
		others = append(others, "the function "+in.Name+", whose dependencies the census cannot pin")
	}
	return linesHash(lines), others
}

func (code *builtCode) functionCode(name string) string {
	if fn := code.funcs[name]; fn != nil {
		return code.funcCode(fn)
	}
	if hash, ok := code.hashes[name]; ok {
		return code.funcCode(&program.TextFunc{Name: name, Code: hash})
	}
	return ""
}

func (code *builtCode) ownCode(name string) string {
	return code.own[name]
}

func (code *builtCode) declaredCode(name string) string {
	if len(code.unread[name]) > 0 {
		return ""
	}
	if fn := code.funcs[name]; fn != nil {
		return fn.Code
	}
	return code.hashes[name]
}

func (code *builtCode) sendingCode(name string) string {
	if len(code.unread[name]) > 0 {
		return ""
	}
	fn := code.funcs[name]
	if fn == nil {
		return code.hashes[name]
	}
	lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
	if !code.statementCode(fn, lines) {
		return ""
	}
	if len(lines) == 1 {
		return fn.Code
	}
	return linesHash(lines)
}

func (code *builtCode) funcCode(fn *program.TextFunc) string {
	lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
	if !code.statementCode(fn, lines) {
		return ""
	}
	return linesHash(lines)
}

func (code *builtCode) statementCode(fn *program.TextFunc, lines map[string]bool) bool {
	if fn.Code == "" || len(code.unread[fn.Name]) > 0 {
		return false
	}
	return code.statementDependencies(fn, lines)
}

func (code *builtCode) statementDependencies(fn *program.TextFunc, lines map[string]bool) bool {
	for _, text := range fn.Built {
		if _, unread := code.followFrom(fn, text, lines, false); len(unread) > 0 {
			return false
		}
	}
	for _, sent := range fn.Sent {
		if slices.ContainsFunc(fn.Built, func(text program.Text) bool { return reflect.DeepEqual(text, sent.Text) }) {
			continue
		}
		if _, unread := code.followFrom(fn, sent.Text, lines, false); len(unread) > 0 {
			return false
		}
	}
	for _, text := range fn.PinSent {
		if _, unread := code.followFrom(fn, text, lines, false); len(unread) > 0 {
			return false
		}
	}
	return true
}

func (code *builtCode) pinned(name string) (hash string, found bool) {
	var hashes []string
	for full := range code.funcs {
		if shortName(full) == name {
			hashes = append(hashes, code.functionCode(full))
		}
	}
	for full := range code.hashes {
		if shortName(full) == name {
			hashes = append(hashes, code.functionCode(full))
		}
	}
	for full, declared := range code.decls {
		if shortName(full) == name {
			lines := map[string]bool{"decl " + declared.Name + " " + declared.Code: true}
			if _, unread := code.followFrom(&program.TextFunc{Name: declared.Name, Code: declared.Code},
				program.Text{Kind: program.TextDecl, Name: declared.Name}, lines, false); len(unread) > 0 {
				hashes = append(hashes, "")
			} else {
				hashes = append(hashes, linesHash(lines))
			}
		}
	}
	if len(hashes) != 1 || hashes[0] == "" {
		return "", false
	}
	return hashes[0], true
}

func (code *builtCode) codeOf(names []string) (hash string, missing []string) {
	lines := map[string]bool{}
	for _, name := range names {
		sending := code.sendingCode(name)
		switch fn, declared, hashed := code.funcs[name], code.decls[name], code.hashes[name]; {
		case fn != nil && sending != "":
			lines["func "+fn.Name+" "+fn.Code] = true
		case declared != nil && declared.Code != "":
			lines["decl "+declared.Name+" "+declared.Code] = true
			checked := map[string]bool{}
			_, unread := code.followFrom(&program.TextFunc{Name: declared.Name, Code: declared.Code},
				program.Text{Kind: program.TextDecl, Name: declared.Name}, checked, false)
			if len(unread) > 0 || linesHash(checked) == "" {
				missing = append(missing, name)
			}
		case hashed != "" && sending != "":
			lines["func "+name+" "+hashed] = true
		default:
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return "", missing
	}
	return linesHash(lines), missing
}

func linesHash(lines map[string]bool) string {
	if lines[""] {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(slices.Sorted(maps.Keys(lines)), "\n")))
	return hex.EncodeToString(sum[:8])
}

func (code *builtCode) follow(in *program.TextFunc, text program.Text, lines map[string]bool) []string {
	others, _ := code.followFrom(in, text, lines, false)
	return others
}

func (code *builtCode) followFrom(in *program.TextFunc, text program.Text, lines map[string]bool, supplier bool) ([]string, []string) {
	var others, unpinned []string
	unheld := func(why string) {
		others = append(others, why)
		unpinned = append(unpinned, why)
	}
	seen := map[string]bool{}
	visited, exhausted := 0, false
	type frame struct {
		fn          *program.TextFunc
		args        []program.Text
		caller      *frame
		nodes       []program.Text
		depth       int
		supplier    bool
		declaration bool
	}
	var visit func(at *frame, text program.Text)
	visit = func(at *frame, text program.Text) {
		if exhausted {
			return
		}
		text = program.ResolveText(text, at.nodes)
		visited++
		if visited > 1<<16 {
			unheld("text in " + in.Name + " whose dependencies exceed the census's traversal bound")
			lines[""] = true
			exhausted = true
			return
		}
		switch text.Kind {
		case program.TextDecl:
			declared := code.decls[text.Name]
			if declared == nil {
				unheld("the declaration " + text.Name + ", which the census holds no summary of")
				return
			}
			lines["decl "+declared.Name+" "+declared.Code] = true
			if seen["decl "+declared.Name] {
				return
			}
			seen["decl "+declared.Name] = true
			switch {
			case declared.Var && code.assigned[declared.Name]:
				unheld("the package-level variable " + declared.Name + ", which a function of the module assigns")
			case declared.Var && code.initOnly[declared.Name]:
				others = append(others, "the package-level variable "+declared.Name+", which only init assigns")
				return
			}
			visit(&frame{fn: &program.TextFunc{Name: declared.Name}, declaration: true}, declared.Value)
		case program.TextCall:
			callee := code.funcs[text.Name]
			if callee == nil {
				if hash := code.sendingCode(text.Name); hash != "" {
					lines["func "+text.Name+" "+hash] = true
					others = append(others, "a call of "+text.Name+", whose code the census pins and whose result it holds no text of")
				} else {
					unheld("a call of " + text.Name + ", whose result the census holds no text of")
				}
				return
			}
			lines["func "+callee.Name+" "+callee.Code] = true
			others = append(others, code.unread[callee.Name]...)
			unpinned = append(unpinned, code.unread[callee.Name]...)
			if callee.Code == "" {
				lines[""] = true
				unheld("the function " + callee.Name + ", whose dependencies the census cannot pin")
				return
			}
			if at.depth > 32 {
				unheld("a call of " + callee.Name + " nested deeper than the census follows")
				lines[""] = true
				return
			}
			entered := &frame{fn: callee, args: text.Of, caller: at, depth: at.depth + 1, declaration: at.declaration}
			returns := callee.Returns
			if text.Result != 0 {
				if !at.declaration || text.Result < 1 || text.Result > len(callee.Results) || callee.Results[text.Result-1] == nil {
					others = append(others, "result "+strconv.Itoa(text.Result)+" of "+callee.Name+", whose text the census cannot follow")
					return
				}
				returns = callee.Results[text.Result-1]
			}
			for _, returned := range returns {
				visit(entered, returned)
			}
			if len(callee.Built) > 0 || len(callee.Sent) > 0 || len(callee.PinSent) > 0 {
				kept, failed, held := len(others), len(unpinned), seen
				seen = map[string]bool{}
				for _, built := range callee.Built {
					visit(entered, built)
				}
				for _, sent := range callee.Sent {
					if !slices.ContainsFunc(callee.Built, func(text program.Text) bool { return reflect.DeepEqual(text, sent.Text) }) {
						visit(entered, sent.Text)
					}
				}
				for _, sent := range callee.PinSent {
					visit(entered, sent)
				}
				seen = held
				others = append(others[:kept], unpinned[failed:]...)
			}
		case program.TextParam:
			if at.caller != nil {
				if text.Value >= len(at.args) {
					others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+", which a call spreads")
					return
				}
				visit(at.caller, at.args[text.Value])
				return
			}
			if at.supplier {
				others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+
					", a builder Census.BuiltReads pins, whose arguments the statement's own text does not give")
				return
			}
			key := "param " + at.fn.Name + " " + strconv.Itoa(text.Value)
			if seen[key] {
				return
			}
			seen[key] = true
			if code.taken[at.fn.Name] {
				others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+", a function the module takes as a value, whose calls no hash holds")
			}
			for _, each := range code.callers[at.fn.Name] {
				lines[each.line] = true
				others = append(others, code.unread[each.caller.Name]...)
				unpinned = append(unpinned, code.unread[each.caller.Name]...)
				if each.caller.Code == "" {
					lines[""] = true
					unheld("the function " + each.caller.Name + ", whose dependencies the census cannot pin")
				}
				if text.Value >= len(each.call.Of) {
					others = append(others, "parameter "+strconv.Itoa(text.Value)+" of "+at.fn.Name+", which a call of "+each.caller.Name+" spreads")
					continue
				}
				visit(&frame{fn: each.caller, nodes: each.call.Nodes}, each.call.Of[text.Value])
			}
		case program.TextPure, program.TextAll, program.TextJoin, program.TextDeps:
			for _, each := range text.Of {
				visit(at, each)
			}
		case program.TextOther:
			others = append(others, text.Name+" in "+at.fn.Name)
			for _, each := range text.Of {
				visit(at, each)
			}
		case program.TextField:
			if other := code.field(text.Name, lines); other != "" {
				others = append(others, other+" in "+at.fn.Name)
			}
		case program.TextElem:
			if other := code.element(text.Name, lines); other != "" {
				others = append(others, other+" in "+at.fn.Name)
			}
		}
	}
	visit(&frame{fn: in, supplier: supplier}, text)
	slices.Sort(others)
	slices.Sort(unpinned)
	return slices.Compact(others), slices.Compact(unpinned)
}

func (code *builtCode) field(name string, lines map[string]bool) string {
	if code.stored[name] {
		return "the field " + name + ", which a function of the module stores into"
	}
	var values []string
	for _, literal := range code.fields[name] {
		if !literal.Constant {
			return "the field " + name + ", which a composite literal of the module sets to a value built at run time"
		}
		values = append(values, strconv.Quote(literal.Text))
	}
	slices.Sort(values)
	lines["field "+name+" "+strings.Join(slices.Compact(values), ",")] = true
	return ""
}

func (code *builtCode) element(name string, lines map[string]bool) string {
	declared := code.maps[name]
	switch {
	case declared == nil:
		return "an element of the map " + name + ", whose declaration the census holds no summary of"
	case !declared.Constant:
		return "an element of the map " + name + ", whose literal holds a value built at run time"
	case code.mapWrites[name]:
		return "an element of the map " + name + ", which a function of the module writes or hands on"
	}
	lines["map "+name+" "+declared.Code] = true
	return ""
}

func (r *reader) builtHash(n *node, v value) (hash string, ok bool) {
	index, built := strings.CutPrefix(v.name, "built ")
	if !built || len(r.built[n.name]) == 0 && len(r.sameRead[n.name]) == 0 {
		return "", false
	}
	at, err := strconv.Atoi(index)
	if err != nil {
		return "", false
	}
	if r.code == nil {
		r.code = newBuiltCode(r.prog)
	}
	hashes, others := r.code.statements(n)
	if at >= len(hashes) || len(others[at]) > 0 {
		return "", false
	}
	return hashes[at], true
}

func (c *checker) staleBuilt(built map[string]map[string]string) []finding {
	if len(built) == 0 {
		return nil
	}
	code := newBuiltCode(c.prog)
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(built)) {
		var hashes []string
		var unpinnable []string
		for _, n := range c.named[name] {
			pinned, others := code.statements(n)
			for index, hash := range pinned {
				if len(others[index]) > 0 {
					unpinnable = append(unpinnable, others[index]...)
					continue
				}
				hashes = append(hashes, hash)
			}
		}
		fault := func(message string) {
			if named := c.named[name]; len(named) > 0 {
				faults = append(faults, c.findingAt(named[0], checkStop, message))
				return
			}
			faults = append(faults, c.staleAt(name, checkStop, message))
		}
		for _, hash := range slices.Sorted(maps.Keys(built[name])) {
			switch {
			case slices.Contains(hashes, hash):
			case len(unpinnable) > 0:
				fault("its built-statement stop " + hash + " cannot pin a statement it builds at run time, whose text takes " + strings.Join(unpinnable, "; ") +
					", which no hash of code holds: build the text from constants, package-level declarations and functions of the module alone, or answer the read from the judge")
			default:
				now := "none"
				if len(hashes) > 0 {
					now = strings.Join(hashes, ", ")
				}
				fault("its built-statement stop pins the code that builds its statement as " + hash + ", and that code now hashes to " + now +
					": read again each function and declaration the statement's text is built from, and pin its hash (Stops in internal/dispatch/api/capability_census*.go) where the stop's reason holds for it, or take the stop off")
			}
		}
	}
	return faults
}

func (c *checker) staleSiteCode(sites map[string]map[string]SiteStop) []finding {
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(sites)) {
		_, literal := literalIn(name)
		for _, key := range slices.Sorted(maps.Keys(sites[name])) {
			stop := sites[name][key]
			if stop.Code == "" && !literal || len(c.named[name]) == 0 {
				continue
			}
			now := c.codesOf(name)
			if stop.Code != "" && slices.Contains(now, stop.Code) {
				continue
			}
			named := key
			if key == "" {
				named = unreadable.String()
			}
			message := "its site stop of " + named + " pins the code that builds its statements as " + stop.Code + ", and that code now hashes to " + orNone(now) +
				": read again the function and each function and declaration its statements' text is built from, and pin its hash (Stops in internal/dispatch/api/capability_census*.go) " +
				"where the stop's reason holds for it, or take the stop off"
			if literal {
				message = "its site stop of " + named + literalPinFault(stop.Code, now, "SiteStop.Code")
			}
			faults = append(faults, c.findingAt(c.named[name][0], checkStop, message))
		}
	}
	return faults
}

func (c *checker) codesOf(name string) []string {
	var hashes []string
	for _, n := range c.named[name] {
		hash := c.literalCode(n)
		if declared := textName(n); hash == "" && declared != "" {
			if c.code == nil {
				c.code = newBuiltCode(c.prog)
			}
			hash = c.code.functionCode(declared)
		}
		if hash != "" && !slices.Contains(hashes, hash) {
			hashes = append(hashes, hash)
		}
	}
	return hashes
}

func (c *checker) literalStops(table Census) []finding {
	var faults []finding
	fault := func(name, message string) {
		if named := c.named[name]; len(named) > 0 {
			faults = append(faults, c.findingAt(named[0], checkStop, message))
			return
		}
		faults = append(faults, c.staleAt(name, checkStop, message))
	}
	unpinned := func(names []string, stop string) {
		for _, name := range names {
			if _, literal := literalIn(name); literal {
				fault(name, "its "+stop+" names a function literal by its place, and no pin of that stop holds the literal's code: a literal an edit moves "+
					"to that place would take the stop's reason, so stop the function that declares it, or answer the refusal from the judge")
			}
		}
	}
	unpinned(slices.Sorted(maps.Keys(table.Walk)), "walk stop")
	for _, route := range slices.Sorted(maps.Keys(table.Routes)) {
		unpinned(slices.Sorted(maps.Keys(table.Routes[route])), "route stop on "+route)
	}
	unpinned(slices.Sorted(maps.Keys(table.OneRow)), "one-row stop")
	unpinned(slices.Sorted(maps.Keys(table.Built)), "built-statement stop")
	for _, name := range slices.Sorted(maps.Keys(table.SameRead)) {
		_, literal := literalIn(name)
		for _, hash := range slices.Sorted(maps.Keys(table.SameRead[name])) {
			pin := table.SameRead[name][hash].Code
			switch {
			case !literal && pin != "":
				fault(name, "its same-read stop of the statement "+hash+" pins the code "+pin+", which only a stop keyed by a function literal pins: take the pin off")
			case literal && len(c.named[name]) > 0:
				if now := c.codesOf(name); pin == "" || !slices.Contains(now, pin) {
					fault(name, "its same-read stop of the statement "+hash+literalPinFault(pin, now, "SameReadStop.Code"))
				}
			}
		}
	}
	for _, outside := range slices.Sorted(maps.Keys(table.Callbacks)) {
		entry := table.Callbacks[outside]
		for _, name := range entry.Runs {
			if _, literal := literalIn(name); !literal || len(c.named[name]) == 0 {
				continue
			}
			if now, pin := c.codesOf(name), entry.Code[name]; pin == "" || !slices.Contains(now, pin) {
				faults = append(faults, c.findingAt(c.named[name][0], checkUnread, "the entry of Census.Callbacks of "+outside+literalPinFault(pin, now, "Callback.Code")))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Code)) {
			if !slices.Contains(entry.Runs, name) {
				faults = append(faults, c.staleAt(outside, checkUnread, "Census.Callbacks pins the code of "+name+", which its entry does not run: take the pin off"))
			}
		}
	}
	return faults
}

func literalPinFault(pin string, now []string, field string) string {
	if len(now) == 0 {
		return " names a function literal by its place, and the census holds no code of it to pin: name the function that declares it, or " +
			"answer the refusal from the judge"
	}
	pinned := " pins no code of it"
	if pin != "" {
		pinned = " pins its code as " + pin
	}
	return " names a function literal by its place and" + pinned + ", and the literal there now hashes to " + strings.Join(now, ", ") + ": a literal an " +
		"edit moves to that place would take the entry's reason, so read the literal there again and pin its hash (" + field + ", Stops in internal/dispatch/api/capability_census*.go) " +
		"where the entry's reason holds for it, or take the entry off"
}

func (c *checker) literalCode(n *node) string {
	var own string
	var names []string
	var sent []program.Text
	var declaring string
	switch {
	case n.lit != nil:
		sig, _ := c.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
		own, names = program.LiteralCode(c.pass.Fset, n.lit), program.NamedDeclarations(c.pass.TypesInfo, n.lit.Body, sig)
		if n.declaring != nil {
			declaring = textName(n.declaring)
			sent = c.sinkOf(n.declaring).LiteralPinSent(n.lit)
		} else if n.fn != nil {
			sent = n.fn.Function.PinSent
		} else {
			sink := program.NewSink(c.pass.TypesInfo, &ast.BlockStmt{Lbrace: n.lit.Pos(), List: []ast.Stmt{&ast.ExprStmt{X: n.lit}}, Rbrace: n.lit.End()}, nil)
			sink.ReadBodies(func(fn *types.Func) *ast.BlockStmt {
				if declared := c.byObject[fn]; declared != nil {
					return declared.body
				}
				return nil
			})
			sent = sink.LiteralPinSent(n.lit)
		}
	case n.fn != nil && n.fn.Function.Name == "":
		own, names, sent = n.fn.Function.Code, n.fn.Function.Names, n.fn.Function.PinSent
		if n.fn.Declaring != nil {
			declaring = n.fn.Declaring.Package.Path + "." + n.fn.Declaring.Function.Name
		}
	default:
		return ""
	}
	if own == "" {
		return ""
	}
	if c.code == nil {
		c.code = newBuiltCode(c.prog)
	}
	lines := map[string]bool{"literal " + own: true}
	in := &program.TextFunc{Name: declaring, Code: own, PinSent: sent}
	for _, name := range names {
		if _, unread := c.code.followFrom(in, program.Text{Kind: program.TextDecl, Name: name}, lines, false); len(unread) > 0 {
			return ""
		}
	}
	if !c.code.statementDependencies(in, lines) {
		return ""
	}
	if len(lines) == 1 {
		return own
	}
	return linesHash(lines)
}
