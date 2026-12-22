package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The judge's carry. A judge's walk, and judgeStep's, counts an edge for reach only where the
// caller carries each result of the call that can hold a refusal: an error, an error type,
// apicode.Code or *ruleAtCall, which it returns, wraps as fmt.Errorf's one %w operand, hands to a
// carry helper whose result it carries, or binds to a local the statements after the call test for
// nil and return (program.Kept, kept.go); a result whose part, or whose interface, can hold one is
// carried only where the census table names its site (Census.Results), and a use no form carries
// only where it names the call's site (Census.Translations). A function the judge passes to a
// callee counts only through the callee's call of that parameter, and only as a call that carries
// passes it; a function literal no call of the walk runs counts with the function that declares it,
// and an at-call counts only where its result is carried. An edge that does not carry reaches
// nothing beneath it, so a rule beneath it is unreached and reports; the write's own walk stays
// plain reachability. Carry is judged per call: what a call that does not carry brings (what its
// callees reach along edges that carry, the rules its at-calls name, and what each call beneath it
// that does not carry brings in turn) is unreached on the walk even where another call reaches it,
// since a refusal another call reaches is not the one this call drops; a call beneath it that the
// census proves the same call as one the dropping function carries loses nothing (sameCarried).
// judgeStep's call of its judge parameter is the edge to every declared judge, so a judge
// reaches nothing where that call does not carry.
//
// On a judge's walk the census reports besides (carry:) each result of a part or an interface the
// table does not name, each place a result can change after a return (program.Rewrite), each
// context derived with a cause or a value the table does not name, each parameter a passed
// function is stored, returned or captured through, and each call a Drops stop's function drops
// other than unbound, as _ or logged; each return of a carry helper that answers neither its error
// nor a verdict; each call that carries of the function of a translation that leaves its error to
// a later call (Translation.Later) whose caller makes no such call after it that answers for it
// (laterAnswers); each entry of Translations, Results, Joins, Contexts, Rewrites and CarryHelpers
// whose function's code no longer hashes to its pin (Translation.Code); and each entry of the
// table that names nothing.
// CAPABILITY_CENSUS_CARRY_OUT=<path> writes the answers record: each call of a function the
// judges reach that does not carry, and each call that does not carry beneath one.

// carryOutVar names the file the census writes the answers record of the carry rule to.
const carryOutVar = "CAPABILITY_CENSUS_CARRY_OUT"

// verdicts are the constructors whose value a carry helper may answer in its first position.
var verdicts = []string{"api.ruleAtCallOf", "api.deniedStep", "api.inputRefusedStep", "api.atCallStep", "api.unreadableTargetStep"}

// carrying is the carry rule's state for one run: the census table's part it reads, each
// function's keeping, each call's runs and each body's read of what its variables reach, read
// once, and what the judges' walks found.
type carrying struct {
	helpers         map[string]CarryEntry
	translations    map[SiteKey]Translation
	joins           map[SiteKey]CarryEntry
	results         map[SiteKey]ResultCarry
	contexts        map[string]CarryEntry
	rewrites        map[SiteKey]CarryEntry
	laterInterfaces map[string]string
	laterOutside    map[string]LaterCallee
	// rewritten is each entry of rewrites a judge's walk met, promised each entry of
	// translations with a later call whose function a call that carries on a judge's walk runs,
	// and laterRead each entry of laterInterfaces and laterOutside a later call's check read.
	rewritten map[SiteKey]bool
	promised  map[SiteKey]bool
	laterRead map[string]bool
	keepings  map[*node]*keeping
	runs      map[*call]*callRuns
	throughs  map[*node]*program.ThroughRead
	// unchanged is whether a function changes nothing a parameter reaches before a call
	// (boundExpr), and opens why each call whose code the summary does not read can change the
	// memory a later call reads (laterOpen), each read once.
	unchanged map[unchangedKey]bool
	opens     map[laterOpenKey]string
	// describe reads what a value of a type of package api's syntax holds; reaches is what each
	// Holding holds through the module's records (reachOf), typeHelds the Holding of a value of each
	// named type as a receiver (typeReach), types each named type's record (typeRecord), outside
	// where the closure records each named type outside the module, implementers each interface's
	// implementers by its marker (laterImplementers), and converted the types a conversion gives an
	// interface, each read once.
	describe     *program.Describer
	reaches      map[program.HeldRef]*laterReach
	typeHelds    map[string]*program.Holding
	types        map[string]program.TypeRead
	outside      map[string]outsideRecord
	implementers map[string][]string
	converted    []string
	faults       []finding
	record       map[string]bool
}

func newCarrying(table Census) *carrying {
	return &carrying{
		helpers: table.CarryHelpers, translations: table.Translations, joins: table.Joins, results: table.Results, contexts: table.Contexts,
		rewrites: table.Rewrites, laterInterfaces: table.LaterInterfaces, laterOutside: table.LaterOutside, rewritten: map[SiteKey]bool{},
		promised: map[SiteKey]bool{}, laterRead: map[string]bool{}, keepings: map[*node]*keeping{}, runs: map[*call]*callRuns{},
		throughs: map[*node]*program.ThroughRead{}, unchanged: map[unchangedKey]bool{}, opens: map[laterOpenKey]string{},
		describe: program.NewDescriber(), reaches: map[program.HeldRef]*laterReach{}, typeHelds: map[string]*program.Holding{},
		types: map[string]program.TypeRead{}, implementers: map[string][]string{}, record: map[string]bool{},
	}
}

// keeping is n's body as the carry rule reads it (program.Keeping): how it keeps each result of
// each call, and each rewrite and derived context, each at its place; and, for a function of
// package api, the clause site of each return that is its clause's one statement.
type keeping struct {
	calls    map[*call][]program.KeptRead
	rewrites []carryPlace
	derives  []carryPlace
	returns  map[*ast.ReturnStmt]program.NeedRead
}

// carryPlace is a rewrite or a derived context: where, how and what it names, and, for a rewrite
// a defer statement holds, that statement's site (program.Rewrite).
type carryPlace struct {
	at      token.Pos
	site    report.Site
	how     program.RewriteHow
	name    string
	deferAt SiteKey
}

// keepingOf is n's keeping: package api's read from its syntax, any other's from its summary.
func (r *run) keepingOf(n *node) *keeping {
	if held, ok := r.carry.keepings[n]; ok {
		return held
	}
	held := &keeping{calls: map[*call][]program.KeptRead{}}
	r.carry.keepings[n] = held
	switch {
	case n.api:
		var sig *types.Signature
		switch {
		case n.object != nil:
			sig = n.object.Signature()
		case n.lit != nil:
			sig, _ = r.c.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
		}
		outer := n.body
		if n.declaring != nil {
			outer = n.declaring.body
		}
		read := program.ReadKeeping(r.c.pass.TypesInfo, n.body, sig, n.function(), outer)
		for _, c := range n.calls {
			if c.expr != nil {
				held.calls[c] = read.Calls[c.expr]
			}
		}
		for _, each := range read.Rewrites {
			held.rewrites = append(held.rewrites, carryPlace{at: each.At, how: each.How, name: each.Name, deferAt: deferSite(n, each.Defer, each.Ordinal)})
		}
		for _, each := range read.Derives {
			held.derives = append(held.derives, carryPlace{at: each.At, name: each.Name})
		}
		held.returns = read.Returns
	case n.fn != nil:
		pkg := n.fn.Package
		for _, c := range n.calls {
			if c.site != nil {
				held.calls[c] = pkg.KeptReads(c.site.Call.Kept)
			}
		}
		for _, each := range n.fn.Function.Rewrites {
			held.rewrites = append(held.rewrites, carryPlace{site: pkg.Site(each.At), how: each.How, name: each.Name, deferAt: deferSite(n, each.Defer, each.Ordinal)})
		}
		for _, each := range n.fn.Function.Derives {
			held.derives = append(held.derives, carryPlace{site: pkg.Site(each.At), name: each.Name})
		}
	}
	return held
}

// deferSite is the census table's key of n's defer statement of form and ordinal, the zero key
// for a rewrite no defer statement holds.
func deferSite(n *node, form string, ordinal int) SiteKey {
	if form == "" {
		return SiteKey{}
	}
	return SiteKey{Function: n.name, Form: form, Ordinal: ordinal}
}

// carries reports whether n carries each result of c that can hold a refusal, and why not: as the
// use whose call site Census.Translations names, or in a form of the carry rule whose needs the
// census table meets.
func (r *run) carries(n *node, c *call) (bool, string) {
	for _, kept := range r.keepingOf(n).calls[c] {
		if kept.Site.Kind != 0 && r.carry.holds(n, kept.Site) {
			continue
		}
		if !kept.Carried {
			if kept.Site.Kind != 0 {
				return false, kept.Why + " (" + needText(kept.Site) + ", where the judge keeps it so on purpose)"
			}
			return false, kept.Why
		}
		for _, need := range kept.Needs {
			if !r.carry.holds(n, need) {
				return false, "it needs " + needText(need)
			}
		}
	}
	return true, ""
}

// holds reports whether the census table meets need of a use in n.
func (carry *carrying) holds(n *node, need program.NeedRead) bool {
	if len(need.Helpers) > 0 && !slices.ContainsFunc(need.Helpers, func(helper string) bool { _, named := carry.helpers[helper]; return !named }) {
		return true
	}
	key := SiteKey{Function: n.name, Form: need.Form, Ordinal: need.Ordinal}
	var named bool
	switch need.Kind {
	case program.TranslationSite:
		_, named = carry.translations[key]
	case program.JoinSite:
		_, named = carry.joins[key]
	case program.ResultSite:
		_, named = carry.results[key]
	}
	return named
}

// needText says what need asks of the census table.
func needText(need program.NeedRead) string {
	var parts []string
	if len(need.Helpers) > 0 {
		parts = append(parts, "CarryHelpers to name "+strings.Join(need.Helpers, " and "))
	}
	if need.Kind != 0 {
		parts = append(parts, fmt.Sprintf("%s to name its site %q #%d", siteTable(need.Kind), need.Form, need.Ordinal))
	}
	return strings.Join(parts, ", or ")
}

// siteTable is the field of Census that names a site of kind.
func siteTable(kind program.SiteKind) string {
	switch kind {
	case program.TranslationSite:
		return "Translations"
	case program.JoinSite:
		return "Joins"
	}
	return "Results"
}

// callRuns is what a call runs itself, apart from what it is passed: the functions the call names
// or the value it runs through holds (own), the parameters of its caller it runs through (params),
// and the functions each argument passes, by the argument's index (arguments).
type callRuns struct {
	own       map[*node]bool
	params    []int
	argued    map[*node]bool
	arguments map[int]funcs
}

// runsOf reads c's runs, once.
func (r *run) runsOf(n *node, c *call) *callRuns {
	if held, ok := r.carry.runs[c]; ok {
		return held
	}
	runs := &callRuns{own: map[*node]bool{}, argued: map[*node]bool{}, arguments: map[int]funcs{}}
	r.carry.runs[c] = runs
	if c.site != nil {
		for fn := range c.site.Runs() {
			if each := r.c.nodes[fn]; each != nil {
				runs.own[each] = true
			}
		}
	}
	if through, ok := r.c.throughValue(n, c); ok {
		got := r.c.funcsOf(n, through, false, false, map[any]bool{})
		for _, fn := range got.fns {
			runs.own[fn] = true
		}
		runs.params = got.params
	}
	for _, index := range r.c.funcArguments(n, c) {
		got := r.c.funcsOf(n, r.c.funcArgument(n, c, index), false, true, map[any]bool{})
		runs.arguments[index] = got
		for _, fn := range got.fns {
			runs.argued[fn] = true
		}
	}
	return runs
}

// carryReach is what a judge's walk reaches along edges that carry: each function it counts as
// reached, and each rule an at-call it counts names, with the codes it gives each; and dropped,
// by name, each function and at-call rule a call that does not carry brings, with that call's
// line of the answers record. names holds none of dropped: a call that drops a refusal is not
// answered for by another call that reaches the same function, which can hand it another error.
type carryReach struct {
	reached map[*node]bool
	names   map[string]bool
	atCalls map[string][]code
	dropped map[string][]string
}

// carrySpread is a judge's walk as the carry rule spreads along it: what each call runs on the
// walk, each function a call of the walk runs, which counts only through that call, and the walk's
// origins.
type carrySpread struct {
	w        *walk
	callees  map[*call][]*node
	targeted map[*node]bool
	origins  map[*node]bool
}

// spread is what a carry spread reaches from its seeds (carrySpread.from): each function along
// edges that carry, each call of those functions that does not carry, once, and what each of
// their calls that carries runs (carrySpread.targets), as passed holds it once the spread ends.
type spread struct {
	reached   map[*node]bool
	uncarried []uncarriedCall
	runs      map[*call][]*node
}

// uncarriedCall is a call of n's on a judge's walk that runs ran, or calls n's params, and does
// not carry, for why.
type uncarriedCall struct {
	n   *node
	c   *call
	ran []*node
	why string
}

// carried is what w reaches along edges that carry, read once; nothing where w's origin is reached
// through an edge that does not carry (walk.cut). It keeps the faults and the answers record of
// what it reaches on the run.
func (w *walk) carried() *carryReach {
	if w.reach != nil {
		return w.reach
	}
	reach := &carryReach{reached: map[*node]bool{}, names: map[string]bool{}, atCalls: map[string][]code{}, dropped: map[string][]string{}}
	w.reach = reach
	if w.cut {
		return reach
	}
	r := w.run
	s := carrySpread{w: w, callees: map[*call][]*node{}, targeted: map[*node]bool{}, origins: map[*node]bool{}}
	for _, each := range w.edges {
		s.callees[each.call] = append(s.callees[each.call], each.callee)
		s.targeted[each.callee] = true
	}
	for _, origin := range w.origins {
		s.origins[origin] = true
	}
	passed := map[paramKey][]*node{}
	walked := s.from(w.origins, passed)
	reach.reached = walked.reached
	reach.names, reach.atCalls = s.names(walked.reached)
	for _, each := range walked.uncarried {
		line := r.uncarried(each.n, each.c, each.ran, r.runsOf(each.n, each.c).params, each.why)
		brought, _ := s.names(s.brings(each, each, passed, nil, map[*call]bool{each.c: true}))
		for name := range brought {
			if !slices.Contains(reach.dropped[name], line) {
				reach.dropped[name] = append(reach.dropped[name], line)
			}
		}
	}
	for name := range reach.dropped {
		delete(reach.names, name)
	}
	r.laterFaults(walked)
	r.carryFaultsOf(w, reach, passed)
	return reach
}

// from is what seeds reach along edges that carry, with passed, the functions each parameter is
// passed by a call that carries, which it grows (spread).
func (s carrySpread) from(seeds []*node, passed map[paramKey][]*node) spread {
	r := s.w.run
	found := spread{reached: map[*node]bool{}, runs: map[*call][]*node{}}
	reached := found.reached
	met := map[*call]bool{}
	var queue []*node
	add := func(n *node) {
		if n != nil && s.w.visited[n] && !reached[n] {
			reached[n] = true
			queue = append(queue, n)
		}
	}
	for _, seed := range seeds {
		add(seed)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, literal := range n.literals {
			if !s.targeted[literal] {
				add(literal)
			}
		}
		for _, c := range n.calls {
			runs := r.runsOf(n, c)
			var ran []*node
			for _, callee := range s.callees[c] {
				if runs.own[callee] || !runs.argued[callee] {
					ran = append(ran, callee)
				}
			}
			if len(ran) == 0 && len(runs.params) == 0 {
				continue
			}
			if carries, why := r.carries(n, c); !carries {
				if !met[c] {
					met[c] = true
					found.uncarried = append(found.uncarried, uncarriedCall{n: n, c: c, ran: ran, why: why})
				}
				continue
			}
			targets := s.targets(n, c, runs, passed)
			found.runs[c] = targets
			for _, callee := range targets {
				add(callee)
			}
			for index, got := range runs.arguments {
				fns := slices.Clone(got.fns)
				for _, param := range got.params {
					fns = append(fns, passed[paramKey{n, param}]...)
				}
				for _, callee := range targets {
					key := paramKey{callee, index}
					grew := false
					for _, fn := range fns {
						if !slices.Contains(passed[key], fn) {
							passed[key] = append(passed[key], fn)
							grew = true
						}
					}
					if grew && reached[callee] {
						queue = append(queue, callee)
					}
				}
			}
		}
	}
	return found
}

// targets is what c, a call of n's that carries, runs: what it runs itself on the walk, and
// through n's parameters what passed holds, the functions the calls that carry pass n there. The
// walk reads a parameter as every function any call it came through passes (walk.paramCallees), a
// call that does not carry among them, so the spread reads it off passed instead; where n is an
// origin, whose parameters no call of the walk passes, it keeps the walk's reading.
func (s carrySpread) targets(n *node, c *call, runs *callRuns, passed map[paramKey][]*node) []*node {
	var through map[edge]bool
	if s.w.args != nil {
		through = s.w.args.through
	}
	var targets []*node
	for _, callee := range s.callees[c] {
		if runs.own[callee] || !runs.argued[callee] && (s.origins[n] || !through[edge{caller: n, call: c, callee: callee}]) {
			targets = append(targets, callee)
		}
	}
	for _, param := range runs.params {
		for _, fn := range passed[paramKey{n, param}] {
			if !slices.Contains(targets, fn) {
				targets = append(targets, fn)
			}
		}
	}
	return targets
}

// brings is what each, a call that does not carry, would reach if it carried: what it would run
// (targets), with what it passes them, read off passed, along edges that carry, and what each call
// beneath it that does not carry brings in turn, since a refusal a nested drop loses is lost to
// each as each's own is. A nested drop the census proves the same call as one that top's function
// carries loses nothing (sameCarried). top is the drop of the walk's spread that each lies beneath,
// or each itself; bound is the expression of top's function each parameter of each's function
// holds (bindings), and seen each drop already read beneath top.
func (s carrySpread) brings(top, each uncarriedCall, passed map[paramKey][]*node, bound map[*node][]ast.Expr, seen map[*call]bool) map[*node]bool {
	r := s.w.run
	runs := r.runsOf(each.n, each.c)
	seeds := s.targets(each.n, each.c, runs, passed)
	handed := map[paramKey][]*node{}
	for index, got := range runs.arguments {
		fns := slices.Clone(got.fns)
		for _, param := range got.params {
			fns = append(fns, passed[paramKey{each.n, param}]...)
		}
		for _, callee := range seeds {
			handed[paramKey{callee, index}] = slices.Clone(fns)
		}
	}
	beneath := s.from(seeds, handed)
	if len(beneath.uncarried) == 0 {
		return beneath.reached
	}
	inner := r.bindings(top, each, bound, seeds, beneath)
	for _, nested := range beneath.uncarried {
		if seen[nested.c] || r.sameCarried(top, nested, inner) {
			continue
		}
		seen[nested.c] = true
		r.uncarried(nested.n, nested.c, nested.ran, r.runsOf(nested.n, nested.c).params, nested.why)
		maps.Copy(beneath.reached, s.brings(top, nested, handed, inner, seen))
	}
	return beneath.reached
}

// names is the name of each function of reached, and each rule an at-call of one names where the
// at-call's result is carried, with the codes the at-calls give each.
func (s carrySpread) names(reached map[*node]bool) (map[string]bool, map[string][]code) {
	names := map[string]bool{}
	atCalls := map[string][]code{}
	for n := range reached {
		names[n.name] = true
	}
	for _, at := range s.w.atCalls {
		c := at.in.callAt(at.expr)
		if !reached[at.in] || c == nil {
			continue
		}
		if carries, _ := s.w.run.carries(at.in, c); !carries {
			continue
		}
		for _, named := range atCallRules(at) {
			names[named.name] = true
			if !slices.Contains(atCalls[named.name], at.code) {
				atCalls[named.name] = append(atCalls[named.name], at.code)
			}
		}
	}
	return names, atCalls
}

// droppedText says which calls that do not carry bring a function a walk reaches (lines, their
// lines of the answers record), "" for none.
func droppedText(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return "; a call of its walk that does not carry its result brings it, and another call that reaches it does not answer for that call, " +
		"which can hand it another error: " + strings.Join(slices.Sorted(slices.Values(lines)), "; ")
}

// atCallRules is the rules an at-call names: the one place the carry rule reads them.
func atCallRules(at atCall) []*node {
	return at.rules
}

// stepCarries reports whether judgeStep's calls of its own func parameters, its call of the
// route's judge, carry; true where it makes none.
func (r *run) stepCarries(step *walk) bool {
	for _, origin := range step.origins {
		if origin == nil {
			continue
		}
		for _, c := range origin.calls {
			if len(r.runsOf(origin, c).params) == 0 {
				continue
			}
			if carries, why := r.carries(origin, c); !carries {
				r.uncarried(origin, c, nil, r.runsOf(origin, c).params, why)
				return false
			}
		}
	}
	return true
}

// uncarried keeps a line of the answers record for c, a call of n's that runs ran or calls n's
// params and does not carry, for why, and answers it.
func (r *run) uncarried(n *node, c *call, ran []*node, params []int, why string) string {
	var names []string
	for _, callee := range ran {
		names = append(names, callee.name)
	}
	for _, param := range params {
		names = append(names, "parameter "+strconv.Itoa(param))
	}
	slices.Sort(names)
	line := fmt.Sprintf("%s: %s calls %s: %s", r.callPlace(n, c), n.name, strings.Join(names, ", "), why)
	r.carry.record[line] = true
	return line
}

// callPlace is where c, a call of n's, is: "<path>:<line>".
func (r *run) callPlace(n *node, c *call) string {
	switch {
	case n.api && c.expr != nil:
		return r.c.place(c.expr.Pos())
	case c.site != nil:
		site := c.site.Site()
		return site.Path + ":" + strconv.Itoa(site.Line)
	}
	return n.name
}

// carryAt is a finding of the carry check about n, at c's place.
func (r *run) carryAt(n *node, c *call, message string) finding {
	found := finding{check: checkCarry, subject: n.function(), message: message}
	switch {
	case n.api && c.expr != nil:
		found.at = c.expr.Pos()
	case c.site != nil:
		found.site = c.site.Site()
	}
	return found
}

// carryFaultsOf keeps, for each function reach counts, the faults of its results of a part or an
// interface the table does not name, of each place its results can change after a return, of a
// context it derives with a cause or a value the table does not name, and of a parameter it is
// passed a function in that it stores, returns or captures; and, for each Drops stop w met, of
// each call it drops other than as a shared drop may. Each fault is of a function's own body, the
// same whichever call reaches it, so one reading serves every call.
func (r *run) carryFaultsOf(w *walk, reach *carryReach, passed map[paramKey][]*node) {
	carry := r.carry
	for _, n := range slices.SortedFunc(maps.Keys(reach.reached), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		held := r.keepingOf(n)
		for _, c := range n.calls {
			for _, kept := range held.calls[c] {
				if kept.Type != program.KeptPart && kept.Type != program.KeptInterface || len(c.callees) == 0 && len(r.runsOf(n, c).params) == 0 {
					continue
				}
				if kept.Carried && !slices.ContainsFunc(kept.Needs, func(need program.NeedRead) bool { return !carry.holds(n, need) }) {
					continue
				}
				what := fmt.Sprintf("a part of result %d of the call can hold a refusal", kept.Result)
				if kept.Type == program.KeptInterface {
					what = fmt.Sprintf("result %d of the call is an interface that can hold a refusal", kept.Result)
				}
				site := kept.Why
				if len(kept.Needs) > 0 {
					site = fmt.Sprintf("its site %q #%d", kept.Needs[0].Form, kept.Needs[0].Ordinal)
				}
				carry.faults = append(carry.faults, r.carryAt(n, c, what+", and the census table does not say how the judge carries it ("+site+"): name the site in "+
					"Census.Results (capabilitycensus.Stops) with how the judge carries it, or answer the refusal as an error"))
			}
		}
		for _, each := range held.rewrites {
			if _, named := carry.rewrites[each.deferAt]; named && each.deferAt.Function != "" {
				carry.rewritten[each.deferAt] = true
				continue
			}
			message := rewriteText(each) + ", so what the judge answers is not what its return statement answers: change the function so nothing that runs after its return can change its results"
			if each.deferAt.Function != "" {
				message += fmt.Sprintf(", or name the defer statement's site %q #%d in Census.Rewrites (capabilitycensus.Stops) with why it changes no answer", each.deferAt.Form, each.deferAt.Ordinal)
			}
			carry.faults = append(carry.faults, finding{at: each.at, site: each.site, check: checkCarry, subject: n.function(), message: message})
		}
		if _, named := carry.contexts[n.name]; !named {
			for _, each := range held.derives {
				carry.faults = append(carry.faults, finding{at: each.at, site: each.site, check: checkCarry, subject: n.function(), message: "it returns a context.Context it derives with " +
					each.name + ", which can carry a refusal past the judge's carry: answer the refusal as an error, or name the function in Census.Contexts (capabilitycensus.Stops) " +
					"with why the context carries none"})
			}
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(passed), func(x, y paramKey) int {
		return strings.Compare(x.fn.name+"#"+strconv.Itoa(x.param), y.fn.name+"#"+strconv.Itoa(y.param))
	}) {
		if !reach.reached[key.fn] || key.fn.fn == nil || !slices.ContainsFunc(passed[key], r.answersRefusal) {
			continue
		}
		for _, use := range key.fn.fn.Function.Uses {
			if use.Param == key.param && !use.Followed && use.Answers {
				carry.faults = append(carry.faults, r.c.findingAt(key.fn, checkCarry, fmt.Sprintf("its parameter %d, which the judge passes a function, is stored, returned or captured, "+
					"so the census cannot tell that the judge carries what that function answers: call the parameter, or hand it on, and nothing else", key.param)))
			}
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.dropped), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		held := r.keepingOf(n)
		for _, c := range n.calls {
			kept := held.calls[c]
			if len(c.callees) == 0 || len(kept) == 0 {
				continue
			}
			if len(kept) == 1 && kept[0].Type == program.KeptRefusal && !kept[0].Carried && kept[0].Drop != program.DropOther {
				continue
			}
			why := kept[0].Why
			if len(kept) > 1 {
				why = "another of its results can hold a refusal"
			}
			carry.faults = append(carry.faults, r.carryAt(n, c, "the Drops stop of "+n.name+" holds a call whose refusal it does not drop by itself ("+why+"): a shared drop holds only "+
				"a call whose error it leaves unbound, binds to _ or only logs in its if err != nil block, with no other result that can hold a refusal; answer the refusal with a carry form"))
		}
	}
}

// rewriteText says how each can change a function's results after its return.
func rewriteText(each carryPlace) string {
	switch each.how {
	case program.RewriteDeferred:
		return "the deferred call of " + each.name + " is no static call and no cancel of a context, and can change its named results after its return"
	case program.RewriteNamesResult:
		return "the deferred call names its named result " + each.name + ", which it can change after its return"
	case program.RewriteAddress:
		return "it takes the address of its named result " + each.name + ", through which it can change after its return"
	case program.RewriteLiteral:
		return "a function literal captures its named result " + each.name + ", which it can change after its return"
	}
	return "the deferred call names " + each.name + ", which it returns and which can hold a refusal, and can change it after its return"
}

// carryFaults is every fault the judges' walks kept (carryFaultsOf, laterFaults), the faults of
// each carry helper's returns, of each entry of the census table's carry part that names nothing,
// of each translation's later call no judge's walk is held to (laterEntryFaults), of each code pin
// of that part that no longer holds (pinFaults) and of each entry of LaterInterfaces and
// LaterOutside no later call's check reads (laterTableFaults); and it writes the answers record
// where CAPABILITY_CENSUS_CARRY_OUT names a file.
func (r *run) carryFaults() []finding {
	faults := slices.Clone(r.carry.faults)
	needs := map[program.SiteKind]map[SiteKey]bool{program.TranslationSite: {}, program.JoinSite: {}, program.ResultSite: {}}
	helpers := map[string]bool{}
	for _, n := range r.c.all {
		if !n.api && n.fn == nil {
			continue
		}
		held := r.keepingOf(n)
		for _, reads := range held.calls {
			for _, kept := range reads {
				for _, need := range append(slices.Clone(kept.Needs), kept.Site) {
					for _, helper := range need.Helpers {
						helpers[helper] = true
					}
					if need.Kind != 0 {
						needs[need.Kind][SiteKey{Function: n.name, Form: need.Form, Ordinal: need.Ordinal}] = true
					}
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.carry.helpers)) {
		helper := r.helperNode(name)
		switch {
		case helper == nil:
			faults = append(faults, r.c.staleAt(name, checkCarry, "Census.CarryHelpers names it, and the census finds no function of package api by that name, nor a local of "+
				"one bound once to a function literal: point the entry at the helper, or take it out"))
			continue
		case !helpers[name]:
			faults = append(faults, r.c.findingAt(helper, checkCarry, "Census.CarryHelpers names "+name+", and no call hands it a result to carry: take the entry out"))
		}
		faults = append(faults, r.helperFaults(helper, needs[program.TranslationSite])...)
	}
	for _, table := range []struct {
		kind  program.SiteKind
		sites []SiteKey
	}{
		{program.TranslationSite, slices.Collect(maps.Keys(r.carry.translations))},
		{program.JoinSite, slices.Collect(maps.Keys(r.carry.joins))},
		{program.ResultSite, slices.Collect(maps.Keys(r.carry.results))},
	} {
		for _, key := range slices.SortedFunc(slices.Values(table.sites), compareSites) {
			if needs[table.kind][key] {
				continue
			}
			message := fmt.Sprintf("Census.%s names its site %q #%d, which it does not hold where a judge's walk can need it: point the entry at the site, or take it out",
				siteTable(table.kind), key.Form, key.Ordinal)
			if named := r.c.named[key.Function]; len(named) > 0 {
				faults = append(faults, r.c.findingAt(named[0], checkCarry, message))
				continue
			}
			faults = append(faults, r.c.staleAt(key.Function, checkCarry, message))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.carry.contexts)) {
		named := r.c.named[name]
		if !slices.ContainsFunc(named, func(n *node) bool { return len(r.keepingOf(n).derives) > 0 }) {
			if len(named) > 0 {
				faults = append(faults, r.c.findingAt(named[0], checkCarry, "Census.Contexts names it, and it returns no context.Context it derives with a cause or a value: take the entry out"))
				continue
			}
			faults = append(faults, r.c.staleAt(name, checkCarry, "Census.Contexts names it, and the program holds no such function: take the entry out"))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.rewrites), compareSites) {
		if r.carry.rewritten[key] {
			continue
		}
		message := fmt.Sprintf("Census.Rewrites names its defer statement %q #%d, which no judge's walk meets as a change of a result after a return: point the entry at the site, or take it out", key.Form, key.Ordinal)
		if named := r.c.named[key.Function]; len(named) > 0 {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, message))
			continue
		}
		faults = append(faults, r.c.staleAt(key.Function, checkCarry, message))
	}
	faults = append(faults, r.laterEntryFaults()...)
	faults = append(faults, r.pinFaults()...)
	faults = append(faults, r.laterTableFaults()...)
	if path := os.Getenv(carryOutVar); path != "" {
		lines := slices.Sorted(maps.Keys(r.carry.record))
		text := fmt.Sprintf("%d calls the judges reach do not carry\n%s", len(lines), strings.Join(lines, "\n"))
		if err := os.WriteFile(path, []byte(text+"\n"), 0o644); err != nil {
			faults = append(faults, finding{check: checkInput, subject: carryOutVar, message: err.Error()})
		}
	}
	return faults
}

// helperNode is the function of package api a carry helper's name names: a declared function, or
// the one literal a local of one is bound to ("<function>.<local>").
func (r *run) helperNode(name string) *node {
	if n := r.c.apiNode(name); n != nil {
		return n
	}
	cut := strings.LastIndex(name, ".")
	if cut < 0 {
		return nil
	}
	declared := r.c.apiNode(name[:cut])
	if declared == nil {
		return nil
	}
	local := name[cut+1:]
	var literals []*ast.FuncLit
	bound := 0
	ast.Inspect(declared.body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for index, target := range assign.Lhs {
			ident, ok := target.(*ast.Ident)
			if !ok || ident.Name != local {
				continue
			}
			bound++
			if len(assign.Lhs) == len(assign.Rhs) {
				if lit, ok := ast.Unparen(assign.Rhs[index]).(*ast.FuncLit); ok {
					literals = append(literals, lit)
				}
			}
		}
		return true
	})
	if bound != 1 || len(literals) != 1 {
		return nil
	}
	return r.c.byLit[literals[0]]
}

// helperFaults is the fault of each return of helper's own body that answers neither the
// parameter itself in its error position nor a verdict in its first, and is no clause the table
// names a translation.
func (r *run) helperFaults(helper *node, translations map[SiteKey]bool) []finding {
	sig := r.signatureOf(helper)
	if sig == nil || sig.Results().Len() == 0 {
		return []finding{r.c.findingAt(helper, checkCarry, "Census.CarryHelpers names it, and it answers nothing a judge can carry: take the entry out")}
	}
	held := r.keepingOf(helper)
	errorLast := types.Identical(sig.Results().At(sig.Results().Len()-1).Type(), types.Universe.Lookup("error").Type())
	var faults []finding
	ast.Inspect(helper.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if r.helperAnswers(helper, x, errorLast) {
				return true
			}
			if site, ok := held.returns[x]; ok {
				if _, named := r.carry.translations[SiteKey{Function: helper.name, Form: site.Form, Ordinal: site.Ordinal}]; named {
					translations[SiteKey{Function: helper.name, Form: site.Form, Ordinal: site.Ordinal}] = true
					return true
				}
			}
			faults = append(faults, finding{at: x.Pos(), check: checkCarry, subject: helper.function(), message: "the carry helper answers here neither its error parameter in " +
				"its error position nor a verdict (" + strings.Join(verdicts, ", ") + ") in its first, so a judge that hands it a refusal can drop it: answer the parameter, " +
				"or name the clause in Census.Translations (capabilitycensus.Stops) with its reason"})
		}
		return true
	})
	return faults
}

// signatureOf is n's signature, nil where the census holds neither n's declaration nor its literal.
func (r *run) signatureOf(n *node) *types.Signature {
	switch {
	case n.object != nil:
		return n.object.Signature()
	case n.lit != nil:
		sig, _ := r.c.pass.TypesInfo.TypeOf(n.lit).(*types.Signature)
		return sig
	}
	return nil
}

// answersRefusal reports whether a result of fn can hold a refusal, or the census cannot read its
// signature. A passed function that answers none, as a parameter whose type answers none
// (ParameterUse.Answers), has nothing for a judge to carry: where its callee stores it, the judge
// only loses its reach, which reports any rule it holds as unreached.
func (r *run) answersRefusal(fn *node) bool {
	sig := r.signatureOf(fn)
	if sig == nil {
		return true
	}
	for result := range sig.Results().Variables() {
		if program.HoldsError(result.Type()) {
			return true
		}
	}
	return false
}

// helperAnswers reports whether ret, a return of helper's, answers one of helper's parameters
// itself in its error position (where its last result is an error), or in its first a verdict or
// an at-call it is handed (a parameter of type *ruleAtCall), its only result included.
func (r *run) helperAnswers(helper *node, ret *ast.ReturnStmt, errorLast bool) bool {
	if len(ret.Results) == 0 {
		return false
	}
	param := func(expression ast.Expr) *types.Var {
		ident, ok := ast.Unparen(expression).(*ast.Ident)
		if !ok {
			return nil
		}
		if variable, ok := r.c.pass.TypesInfo.Uses[ident].(*types.Var); ok && slices.Contains(helper.params, variable) {
			return variable
		}
		return nil
	}
	if errorLast && param(ret.Results[len(ret.Results)-1]) != nil {
		return true
	}
	if errorLast && len(ret.Results) < 2 {
		return false
	}
	if handed := param(ret.Results[0]); handed != nil && namedKey(handed.Type()) == apiPath+".ruleAtCall" {
		return true
	}
	verdict, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr)
	return ok && slices.Contains(verdicts, r.c.calledName(verdict))
}
