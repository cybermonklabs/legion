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
// callees reach along edges that carry, and the rules its at-calls name) is unreached on the walk
// even where another call reaches it, since a refusal another call reaches is not the one this call
// drops. judgeStep's call of its judge parameter is the edge to every declared judge, so a judge
// reaches nothing where that call does not carry.
//
// On a judge's walk the census reports besides (carry:) each result of a part or an interface the
// table does not name, each place a result can change after a return (program.Rewrite), each
// context derived with a cause or a value the table does not name, each parameter a passed
// function is stored, returned or captured through, and each call a Drops stop's function drops
// other than unbound, as _ or logged; each return of a carry helper that answers neither its error
// nor a verdict; each entry of Census.Later whose function the walk reaches while it carries no
// call of the function the entry names; and each entry of the table that names nothing.
// CAPABILITY_CENSUS_CARRY_OUT=<path> writes the answers record: each call of a function the
// judges reach that does not carry.

// carryOutVar names the file the census writes the answers record of the carry rule to.
const carryOutVar = "CAPABILITY_CENSUS_CARRY_OUT"

// verdicts are the constructors whose value a carry helper may answer in its first position.
var verdicts = []string{"api.ruleAtCallOf", "api.deniedStep", "api.inputRefusedStep", "api.atCallStep", "api.unreadableTargetStep"}

// carrying is the carry rule's state for one run: the census table's part it reads, each
// function's keeping and each call's runs, read once, and what the judges' walks found.
type carrying struct {
	helpers      map[string]string
	translations map[SiteKey]string
	later        map[SiteKey]string
	joins        map[SiteKey]string
	results      map[SiteKey]string
	contexts     map[string]string
	rewrites     map[SiteKey]string
	// rewritten is each entry of rewrites a judge's walk met, and promised each entry of later
	// whose function a judge's walk reached.
	rewritten map[SiteKey]bool
	promised  map[SiteKey]bool
	keepings  map[*node]*keeping
	runs      map[*call]*callRuns
	faults    []finding
	record    map[string]bool
}

func newCarrying(table Census) *carrying {
	return &carrying{
		helpers: table.CarryHelpers, translations: table.Translations, later: table.Later, joins: table.Joins, results: table.Results, contexts: table.Contexts,
		rewrites: table.Rewrites, rewritten: map[SiteKey]bool{}, promised: map[SiteKey]bool{}, keepings: map[*node]*keeping{}, runs: map[*call]*callRuns{},
		record: map[string]bool{},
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
	reached, uncarried := s.from(w.origins, passed)
	reach.reached = reached
	reach.names, reach.atCalls = s.names(reached)
	walked := map[string]*node{}
	for n := range reached {
		walked[n.name] = n
	}
	for _, each := range uncarried {
		line := r.uncarried(each.n, each.c, each.ran, r.runsOf(each.n, each.c).params, each.why)
		brought, _ := s.names(s.brings(each, passed))
		for name := range brought {
			if !slices.Contains(reach.dropped[name], line) {
				reach.dropped[name] = append(reach.dropped[name], line)
			}
		}
	}
	for name := range reach.dropped {
		delete(reach.names, name)
	}
	r.laterFaults(w, reach, walked)
	r.carryFaultsOf(w, reach, passed)
	return reach
}

// from is what seeds reach along edges that carry, with passed, the functions each parameter is
// passed by a call that carries, which it grows; and each call of a function it reaches that does
// not carry, once.
func (s carrySpread) from(seeds []*node, passed map[paramKey][]*node) (map[*node]bool, []uncarriedCall) {
	r := s.w.run
	reached := map[*node]bool{}
	met := map[*call]bool{}
	var uncarried []uncarriedCall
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
					uncarried = append(uncarried, uncarriedCall{n: n, c: c, ran: ran, why: why})
				}
				continue
			}
			targets := s.targets(n, c, runs, passed)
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
	return reached, uncarried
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

// brings is what each, a call that does not carry, would reach along edges that carry if it
// carried: what it would run (targets), with what it passes them, read off passed.
func (s carrySpread) brings(each uncarriedCall, passed map[paramKey][]*node) map[*node]bool {
	runs := s.w.run.runsOf(each.n, each.c)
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
	reached, _ := s.from(seeds, handed)
	return reached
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

// laterFaults keeps the fault of each entry of Census.Later whose function w reaches along edges
// that carry (walked, by name) while it carries no call of the function the entry names; an entry
// that names no translated clause or no function of the program is carryFaults' fault alone.
func (r *run) laterFaults(w *walk, reach *carryReach, walked map[string]*node) {
	var origins []string
	for _, origin := range w.origins {
		if origin != nil {
			origins = append(origins, origin.name)
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.later), compareSites) {
		n := walked[key.Function]
		if n == nil {
			continue
		}
		r.carry.promised[key] = true
		promised := r.carry.later[key]
		if _, translated := r.carry.translations[key]; !translated || len(r.c.named[promised]) == 0 || reach.names[promised] {
			continue
		}
		r.carry.faults = append(r.carry.faults, r.c.findingAt(n, checkCarry, fmt.Sprintf("Census.Later says a later call of %s answers the error its clause %q #%d drops "+
			"(Census.Translations), and the judge's walk from %s carries no call of %s: carry that call's result, or answer the error at the clause",
			promised, key.Form, key.Ordinal, strings.Join(origins, ", "), promised)))
	}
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

// carryFaults is every fault the judges' walks kept (carryFaultsOf), the faults of each carry
// helper's returns, and of each entry of the census table's carry part that names nothing; and it
// writes the answers record where CAPABILITY_CENSUS_CARRY_OUT names a file.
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
		sites map[SiteKey]string
	}{{program.TranslationSite, r.carry.translations}, {program.JoinSite, r.carry.joins}, {program.ResultSite, r.carry.results}} {
		for _, key := range slices.SortedFunc(maps.Keys(table.sites), compareSites) {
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
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.later), compareSites) {
		promised := r.carry.later[key]
		var message string
		_, translated := r.carry.translations[key]
		switch {
		case !translated:
			message = fmt.Sprintf("Census.Later names its site %q #%d, which Census.Translations does not name: point the entry at a clause Translations names, or take it out", key.Form, key.Ordinal)
		case len(r.c.named[promised]) == 0:
			message = fmt.Sprintf("Census.Later names %s as the later call that answers the error its clause %q #%d drops, and the program holds no such function: "+
				"point the entry at the function the judge calls next, or take it out", promised, key.Form, key.Ordinal)
		case !r.carry.promised[key]:
			message = fmt.Sprintf("Census.Later names its clause %q #%d, and no judge's walk reaches the function along edges that carry: take the entry out", key.Form, key.Ordinal)
		default:
			continue
		}
		if named := r.c.named[key.Function]; len(named) > 0 {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, message))
			continue
		}
		faults = append(faults, r.c.staleAt(key.Function, checkCarry, message))
	}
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

// carryHelpers are the carry helpers of the judges' walks (Census.CarryHelpers).
var carryHelpers = map[string]string{
	"api.server.judgeStep.refused":      "it answers an error of 500 or more as it stands, and any other as the step's denial with the code and message the call answers (deniedStep)",
	"api.askOwnerAtCall":                "it names a closed issue's refusal or a deleted document's at-call with its own code, and answers any other error as it stands",
	"api.heldUnlessNotFound":            "it answers a read's 404 as a row no one holds, which readStepTargets answers at-call TARGET_NOT_READABLE, and any other error as it stands",
	"api.missingRowAtCall":              "it answers a read's pgx.ErrNoRows as the at-call it is handed, since the call reads the row again on its own transaction, and any other error as it stands",
	"api.missingTargetUnreadable":       "it answers a read's pgx.ErrNoRows as errStepTargetUnreadable, which judgeStep answers at-call TARGET_NOT_READABLE, and any other error as it stands",
	"api.refuseMissingArtifact":         "it answers a read's pgx.ErrNoRows as the write's ARTIFACT_NOT_FOUND (a clause Translations names), and any other error as it stands",
	"api.refuseBoardRank":               "it answers each boardrank error as the write's RANK_INPUT or RANK_CONTENDED refusal (clauses Translations names), and any other error as it stands",
	"api.carriedBlocksRefusal":          "it answers itemblocks' carried-blocks error as the write's INVALID_COMMENT (a clause Translations names), and any other error as it stands",
	"api.claimAtCall":                   "it names the claim at-call where a session holds it and only its liveness decides, and answers any other error as it stands",
	"api.server.judgeIssueWrite.atCall": "it answers the document work's pending at-call where one is held, which comes first in the write's order, and otherwise the at-call it is handed",
}

// carryTranslations are the clauses and the call sites of the judges' walks that answer an error
// as something else, or keep it on purpose, each with its reason (Census.Translations).
var carryTranslations = map[SiteKey]string{
	{Function: "api.server.judgeStep", Form: "errors.Is(err, errStepTargetUnreadable)", Ordinal: 1}: "a layer that cannot read the step's target answers it at-call " +
		"TARGET_NOT_READABLE (unreadableTargetStep), as the call answers such a target before any rule of its route",
	{Function: "api.server.judgeStep", Form: "errors.Is(err, errStepTargetUnreadable)", Ordinal: 2}: "a judge that cannot read the step's target answers it at-call " +
		"TARGET_NOT_READABLE (unreadableTargetStep), as the call answers such a target before any rule it would refuse with",
	{Function: "api.server.judgeStep", Form: "atCall != nil && err != nil", Ordinal: 1}: "a judge that answers both a rule at call and an error is the check's own " +
		"failure, which answers the error wrapped (%w), never allowed",
	{Function: "api.server.judgeStep", Form: "unread", Ordinal: 1}: "a target the call reads only inside its handler answers at-call TARGET_NOT_READABLE once the " +
		"judge refuses nothing before it, whatever rule the judge names at-call after it",
	{Function: "api.server.judgeStep", Form: "atCall != nil", Ordinal: 1}: "a judge's at-call is the step's at-call RULE_AT_CALL with the rule's own code (atCallStep)",
	{Function: "api.missingTargetUnreadable", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}: "a read's pgx.ErrNoRows is a target the call cannot " +
		"find, which judgeStep answers at-call TARGET_NOT_READABLE, as readStepTargets answers one",
	{Function: "the function literal #1 in api.server.judgeIssueWrite", Form: "documents != nil", Ordinal: 1}: "the " +
		"document work's pending at-call comes first in the write's order, so it is the step's at-call where it is held, before any found later",
	{Function: "api.server.judgeIssueWrite", Form: "api.issueAskStatesAtCall", Ordinal: 1}: "the document work's at-call is held until the rules after it in the " +
		"write's order are judged, and every later return answers it, an earlier refusal, or another at-call through atCall, which answers it first",
	{Function: "api.patchLabelsOf", Form: "api.labelsMergeRefusal", Ordinal: 1}: "the cap only decides here whether the merge is written; the judge " +
		"and the write each refuse it later, after the rules the write runs before it, through patchLabelsMergeRefusal, in the write's order",
	{Function: "api.server.judgeIssueStatusChange", Form: "api.issueAskStatesAtCall", Ordinal: 1}: "each step's document work at-call is held and returned once " +
		"the step's own refusals are judged, in the write's order",
	{Function: "api.readCreateParent", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                            "a missing parent is the write's own refusal (parentNotFound), which the write answers through this same function",
	{Function: "api.readRetractedResult", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                         "a missing result is the write's own refusal (retractedResultMissing), which the write answers through this same function",
	{Function: "api.requireIssueForAdvances", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                     "a missing advances issue is the write's own ADVANCES_INPUT refusal, which the write answers through this same function",
	{Function: "api.scanArtifactOrNotFound", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                      "a missing artifact row is the write's own 404 (artifactNotFound), which the write answers through this same function",
	{Function: "api.server.describeAsk", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                          "a missing ask is the write's own INVALID_COMMENT refusal, which the write answers through this same function",
	{Function: "api.server.loadOwnedComment", Form: "errors.Is(err, pgx.ErrNoRows) || (err == nil && !commentHasOwner(comment, owner))", Ordinal: 1}: "a missing reply_to comment, or one on another owner, is the write's own INVALID_COMMENT refusal, which the write answers through this same function",
	{Function: "api.heldOwnRepoLabel", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                            "an issue with no own repo label answers \"\", which its callers decide on; the write reads it through this same function",
	{Function: "api.heldRole", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                                    "a person with no role row holds no role (\"\"), which its callers decide on; the write reads it through this same function",
	{Function: "api.newestFileVersion", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                           "a document with no file version answers the zero version, which its callers decide on; the write reads it through this same function",
	{Function: "api.projectVisibility", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                           "a project with no row answers found false, which its callers refuse as not found; the write reads it through this same function",
	{Function: "api.queryProjectControllerMatch", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                 "a project whose controller binding names no such session answers false, which its callers decide on; the write reads it through this same function",
	{Function: "api.server.unauthorizedCloseRefusal", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                             "an issue no row holds refuses nothing here and is left to the lock step's own answer; the write runs this same function",
	{Function: "api.readIssuePriorityStanding", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                   "an issue with no priority row answers found false, which its callers decide on; the write reads it through this same function",
	{Function: "api.refuseDeletedStandingDocument", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               "a standing document with no row is no deleted one, so the rule refuses nothing; the write runs this same function",
	{Function: "api.server.verificationDocument", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                 "a result with no verification document answers found false, which its callers decide on; the write reads it through this same function",
	{Function: "api.storedGone", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                                  "a node with no stored row answers gone false, which its callers decide on; the write reads it through this same function",
	{Function: "prioritystore.Read", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                              "a node with no priority row answers found false, which its callers decide on; the write reads it through this same function",
	{Function: "refs.CurrentItemBlock", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                           "an item with no block row answers found false, which its callers decide on; the write reads it through this same function",
	{Function: "refs.CurrentItemBlockText", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                       "an item with no block row answers \"\", which its callers decide on; the write reads it through this same function",
	{Function: "refs.interactionFrames", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                          "an interaction with no frames row answers none, which its callers decide on; the write reads it through this same function",
	{Function: "api.carriedBlocksRefusal", Form: "errors.As(err, &carriedErr)", Ordinal: 1}:                                                          "itemblocks' carried-blocks error is the write's own INVALID_COMMENT refusal, mapped by this same helper",
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrMissingNeighbour)", Ordinal: 1}:                                             "boardrank's missing-neighbour error is the write's own RANK_INPUT refusal, mapped by this same helper",
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrOlderRelease)", Ordinal: 1}:                                                 "boardrank's older-release error is the write's own RANK_CONTENDED refusal, mapped by this same helper",
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrSelfNeighbour)", Ordinal: 1}:                                                "boardrank's self-neighbour error is the write's own RANK_INPUT refusal, mapped by this same helper",
	{Function: "api.refuseBoardRank", Form: "errors.Is(err, boardrank.ErrUnordered)", Ordinal: 1}:                                                    "boardrank's unordered-neighbours error is the write's own RANK_INPUT refusal, mapped by this same helper",
	{Function: "api.refuseMissingArtifact", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                       "a missing artifact row is the write's own ARTIFACT_NOT_FOUND, which the write maps through this same helper",
	{Function: "api.editCommentRefusal", Form: "itemblocks.Check", Ordinal: 1}:                                                                       "blockBoundError answers the decision-block check's error as DECISION_BLOCK_IN_BODY or CAP_EXCEEDED, as the write does through the same function",
	{Function: "api.loadLiveArtifactRowByID", Form: "api.loadArtifactRowByID", Ordinal: 1}:                                                           "liveArtifact answers a deleted document as artifactDeletedError, the write's own refusal, and any read error as it stands; the write runs this same read",
	{Function: "api.messageBody", Form: "itemblocks.Check", Ordinal: 1}:                                                                              "blockBoundError answers the decision-block check's error as DECISION_BLOCK_IN_BODY or CAP_EXCEEDED, as the write does through the same function",
	{Function: "api.server.judgeComment", Form: "itemblocks.Check", Ordinal: 1}:                                                                      "blockBoundError answers the decision-block check's error as DECISION_BLOCK_IN_BODY or CAP_EXCEEDED, as the write does through the same function",
	{Function: "api.server.loadAnchorArtifact", Form: "api.server.readAnchorArtifact", Ordinal: 1}:                                                   "liveArtifact answers a deleted document as artifactDeletedError, the write's own refusal, and any read error as it stands; the write runs this same read",
	{Function: "api.server.loadDocumentOfStep", Form: "api.server.loadDocumentOfPath", Ordinal: 1}:                                                   "liveArtifact answers a deleted document as artifactDeletedError, the write's own refusal, and any read error as it stands; the write runs this same read",
	{Function: "api.heldUnlessNotFound", Form: "errors.As(err, &refusal) && refusal.code.Status() == http.StatusNotFound", Ordinal: 1}: "a read's 404 is a row no one " +
		"holds, which readStepTargets answers at-call TARGET_NOT_READABLE, as the call answers a target it cannot find",
	{Function: "api.parseSourceRepo", Form: "err != nil", Ordinal: 1}:                                                                 "the repository's parse error is answered as the write's own 400 SOURCE_INPUT for the same text",
	{Function: "api.parseIssueRepo", Form: "err != nil", Ordinal: 2}:                                                                  "the repository's parse error is answered as the field's own 400 with its code, for the same text",
	{Function: "api.server.refuseUploadBeforeItsObject", Form: "api.lookupArtifactByNameOrSlug", Ordinal: 1}:                          "a name no document holds is the upload's create path, which the function goes on to judge (newArtifactNameRefusal and after); any other error is returned (case !errors.Is(err, pgx.ErrNoRows))",
	{Function: "api.server.refuseUploadBeforeItsObject", Form: "api.server.nextArtifactSlug", Ordinal: 1}:                             "its error is returned (if err != nil); err is the local lookupArtifactByNameOrSlug's call binds, whose site is named",
	{Function: "api.server.uploadDestinationOf", Form: "api.server.findArtifactByNameOrSlug", Ordinal: 1}:                             "a name no document holds is the upload's create path, which the function goes on to judge (newArtifactNameRefusal and after); any other error is returned (case err != nil)",
	{Function: "api.server.stepTargetsReadable", Form: "err == nil && read != targetsRead", Ordinal: 1}:                               "a read that reaches not every target answers errStepTargetUnreadable, which judgeStep answers at-call TARGET_NOT_READABLE; the read's error is returned after it",
	{Function: "api.server.judgeAskSetterAtCall", Form: "api.askStateRefusal", Ordinal: 1}:                                            "a resolved ask's refusal is answered at-call ASK_RESOLVED naming askStateRefusal; any other refusal is returned",
	{Function: "api.server.judgeAskFollower", Form: "api.sessionActorOf", Ordinal: 1}:                                                 "a caller that holds the person scope acts as the person (stepActingPerson, actSessionOf), so the session read does not decide for it; any other caller's error is handed to followerRefusal, which the function returns",
	{Function: "api.server.judgeMessageReply", Form: "api.server.planReplyBlock", Ordinal: 1}:                                         "its error is handed to deferredRefusal, which splits it into the reply's refusal, held in planned and returned after the message's other rules, and any other failure, returned at once",
	{Function: "api.server.judgeMessageReply", Form: "api.deferredRefusal", Ordinal: 1}:                                               "planned is the reply block's refusal, held and returned after the message's other rules, in the write's order; the failure is returned at once (err != nil)",
	{Function: "api.server.judgeResultRetraction", Form: "err != nil && setter", Ordinal: 1}:                                          "where the caller set the standing retraction and sends no reason, the refusal is answered at-call 409 RESULT_RETRACTED naming resultRetractionRefusal; any other error is returned",
	{Function: "api.server.judgeUpload", Form: "api.blankUploadRefusal", Ordinal: 1}:                                                  "a blank upload's refusal is answered at-call where the call sends no content (blankUploadAtCall) and returned where it sends a blank one; content that is not blank makes no blank upload",
	{Function: "api.server.resolveStepPrefixes", Form: "api.server.resolveShortIDs", Ordinal: 1}:                                      "missing is the 404 of a prefix nothing carries, answered as a target the call cannot read (readable false), which judgeIDPrefixes answers in layerJudgement.unreadable; the error is returned",
	{Function: "api.server.readIssueCreate", Form: "api.resolveIssueRef", Ordinal: 1}:                                                 "an external link no issue holds is a new import, which the function goes on to judge; any other error is returned (if !errors.Is(err, pgx.ErrNoRows))",
	{Function: "api.refuseIssueCreateWithoutScope", Form: "api.missingScopeError", Ordinal: 1}:                                        "the scope refusal is returned with issue create's own code, ISSUE_CREATE_SCOPE_REQUIRED, set on it first",
	{Function: "api.probeEqualMove", Form: "err != nil || !plan.Equal", Ordinal: 1}:                                                   "a plan the probe cannot make leaves its answer to planBoardMove, which the judge runs next and which answers that error (refuseBoardRank); a move that is not between equal neighbours has no rollout refusal",
	{Function: "api.resolveIssueWaits", Form: "api.issueWaitsInput.code", Ordinal: 1}:                                                 "the field's refusal code, which boundedIssueKeys gives the refusal of a list past its bound",
	{Function: "api.issueWaitsInput.notFound", Form: "api.issueWaitsInput.code", Ordinal: 1}:                                          "the field's refusal code, which the function's own refusal takes (errorf)",
	{Function: "api.issueWaitsInput.selfRefused", Form: "api.issueWaitsInput.code", Ordinal: 1}:                                       "the field's refusal code, which the function's own refusal takes (errorf)",
	{Function: "api.issueWaitsInput.selfRefused", Form: "api.issueWaitsInput.code", Ordinal: 2}:                                       "the field's refusal code, which the function's own refusal takes (errorf)",
	{Function: "api.server.deliveredMessage", Form: "err != nil", Ordinal: 1}:                                                         "a read that finds no message, or fails, is answered as the reply's own 404 MESSAGE_NOT_FOUND",
	{Function: "api.deliveryAttemptOf", Form: "api.errorf", Ordinal: 1}:                                                               "missing is the function's own 404 MESSAGE_NOT_FOUND, made first and answered for an attempt number no column holds and for a read that finds none or fails",
	{Function: "api.deliveryAttemptOf", Form: "err != nil", Ordinal: 1}:                                                               "a read that finds no attempt, or fails, is answered as the function's own 404 (missing)",
	{Function: "api.validateMessageRouting", Form: "err != nil", Ordinal: 1}:                                                          "the target's or the delivery's error is answered as 400 MESSAGE_INPUT with its text",
	{Function: "api.loadMessageReplyParent", Form: "api.errorf", Ordinal: 1}:                                                          "invalid is the reply's own 400 MESSAGE_INPUT for an issue's message, answered for a blank or unparseable id and a parent the read does not find",
	{Function: "api.loadMessageReplyParent", Form: "api.errorf", Ordinal: 2}:                                                          "invalid is the reply's own 400 MESSAGE_INPUT for a conversation's message, answered for a blank or unparseable id, a missing target and a parent the read does not find",
	{Function: "api.loadMessageReplyParent", Form: "pgx.Row.Scan", Ordinal: 1}:                                                        "each branch makes the function's one read; its error is tested after both (if err != nil): a parent not found is answered as invalid, and any other error is returned",
	{Function: "api.loadMessageReplyParent", Form: "pgx.Row.Scan", Ordinal: 2}:                                                        "each branch makes the function's one read; its error is tested after both (if err != nil): a parent not found is answered as invalid, and any other error is returned",
	{Function: "api.blockIndexOwed", Form: "api.errorf", Ordinal: 1}:                                                                  "the refusal is returned with its Retry-After set on it first",
	{Function: "api.findWrittenNode", Form: "api.findEndUnderIssue", Ordinal: 1}:                                                      "its error is returned as it stands unless it is a 404 refusal; that 404 is returned again, or answered as the node's own gone refusal (nodeGone) where the read finds the node gone under the issue",
	{Function: "api.server.loadProject", Form: "pgx.Row.Scan", Ordinal: 1}:                                                            "a key no project holds is answered 404 PROJECT_NOT_FOUND; any other error is returned",
	{Function: "api.scanProjectKey", Form: "pgx.Row.Scan", Ordinal: 1}:                                                                "a target no row holds, or an id Postgres will not read (unaddressed), resolves to no project, which withinProjectScope refuses to a project-scoped caller; any other error is returned",
	{Function: "api.namedBlock.setQuote", Form: "pmdoc.Parse", Ordinal: 1}:                                                            "its error is wrapped with %w and returned; err is reused by FindPlain's call after it",
	{Function: "api.namedBlock.setQuote", Form: "pmdoc.QuoteFinder.FindPlain", Ordinal: 1}:                                            "a quote with several matches, or none, is the reply's own 409 TARGET_AMBIGUOUS or 404 TARGET_NOT_FOUND; any other error is wrapped with %w and returned",
	{Function: "api.server.judgeDelegatedWrite", Form: "decodeErr != nil", Ordinal: 1}:                                                "the body's decode refusal is the layer's input refusal (layerJudgement.inputRefusal), which judgeStep answers at-call INPUT_REFUSED",
	{Function: "api.specFormJudge.read", Form: "api.specFormMarkdown", Ordinal: 1}:                                                    "its error is returned (if err != nil); err is reused by ExtractStoredDocument's call after it",
	{Function: "api.specFormJudge.read", Form: "specform.ExtractStoredDocument", Ordinal: 1}:                                          "a version the parser refuses, or whose declared schema version this build does not read (specform.UnreadableError), is kept as its document's unreadable finding, which the judgment refuses; any other error is returned",
	{Function: "api.SpecForm.approvedSpecTexts", Form: "specform.ExtractStoredDocument", Ordinal: 1}:                                  "a version the parser refuses, or whose declared schema version this build does not read (specform.UnreadableError), is kept in approved.unread, which the list answers (Unread); any other error is returned",
	{Function: "api.definitionJoins", Form: "specform.ExtractStoredDocument", Ordinal: 1}:                                             "a version the parser refuses, or whose declared schema version this build does not read (specform.UnreadableError), is kept in unread as an unread approved version; any other error is wrapped with %w and returned",
	{Function: "docs.openApprovalAskAmong", Form: "docs.ScanAsk", Ordinal: 1}:                                                         "no open approval ask is answered nil; any other error is wrapped with %w and returned",
	{Function: "docs.newestReview", Form: "err == nil", Ordinal: 1}:                                                                   "a review the read finds is answered, none is answered nil (no review), and any other error is wrapped with %w and returned",
	{Function: "itemblocks.ReadCarried", Form: "err != nil", Ordinal: 1}:                                                              "an offset the body cannot give is the edit's own CarriedError, naming the span's field, with the error's text",
	{Function: "itemblocks.split", Form: "pmdoc.ParseWithSourceStarts", Ordinal: 1}:                                                   "a body the parser cannot read is split at blank lines instead (byBlankLines), so the split answers no error",
	{Function: "refs.scanItemState", Form: "pgx.Row.Scan", Ordinal: 1}:                                                                "each branch makes the function's one read; its error is tested after both: no row is an item with no state yet, and any other error is wrapped with %w and returned",
	{Function: "refs.scanItemState", Form: "pgx.Row.Scan", Ordinal: 2}:                                                                "each branch makes the function's one read; its error is tested after both: no row is an item with no state yet, and any other error is wrapped with %w and returned",
	{Function: "refs.ParseItemBlockNode", Form: "err != nil", Ordinal: 1}:                                                             "a kind with no tables is no item kind, so the id names no item block (false)",
	{Function: "refs.issueOfSQL", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                           "item is one of itemKinds, each of which tables knows, so it answers no error",
	{Function: "refs.pinnedParentSQL", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                      "item is one of itemKinds, each of which tables knows, so it answers no error",
	{Function: "refs.revisedItemKinds", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                     "item is one of itemKinds, each of which tables knows, so it answers no error",
	{Function: "refs.Reader.Mentions", Form: "mentions.Mentions", Ordinal: 1}:                                                         "r answers every failure as nothing resolved, so Mentions answers none; where one comes, the text is indexed as the grammar alone reads it (text.ExtractAt)",
	{Function: "store.endRead", Form: "pgx.Tx.Rollback", Ordinal: 1}:                                                                  "the rollback ends a read-only transaction: a rollback that fails closes its connection (pgx), and what the statement read stands",
	{Function: "store.cutBatchResults.Close", Form: "store.cutBatchResults.Exec", Ordinal: 1}:                                         "as pgx's own BatchResults.Close does, a statement queued with no callback is run and its result dropped",
	{Function: "store.Pool.queryAtCut", Form: "asof.Bind", Ordinal: 1}:                                                                "Bind's refusal is returned before the transaction begins; err is reused by BeginTx's call after it",
	{Function: "store.batchRow.Scan", Form: "err != nil", Ordinal: 2}:                                                                 "Queued.failed wraps the scan's error with %w under the statement's name, or answers it as it stands",
	{Function: "store.trackedRows.Scan", Form: "pgx.Rows.Scan", Ordinal: 1}:                                                           "the scan's error is returned as it stands, after the rows' hold on the pool is released",
	{Function: "api.server.approveOnlyAskAnswerRefusal", Form: "errors.Is(err, pgx.ErrNoRows) && route.Version == apiV2", Ordinal: 1}: "an ask no row holds is the /api/v2 route's own 404 (askNotFoundV2), as the handler answers it; on /api/v1 the error is returned, and writeHandlerError answers it as the handler does",
	{Function: "api.server.closedOwnerRefusal", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                    "an issue no row holds is answered readable false, as an issue of a project the caller does not read is, which the caller answers as a target it cannot read; any other error is returned",
	{Function: "api.server.delegatedCommentRefusal", Form: "api.server.readAnchorArtifact", Ordinal: 1}:                               "an anchor that does not resolve (unaddressed, or 400 INVALID_ANCHOR) is the delegation's own refusal (delegationRefusal); any other error is returned (if err != nil)",
	{Function: "api.server.delegatedReplyRefusal", Form: "unaddressed(err)", Ordinal: 1}:                                              "a message no row holds, or an id Postgres will not read, is the delegation's own refusal (delegationRefusal); any other error is returned",
	{Function: "api.server.delegatedReplyRefusal", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                 "a delivery no row holds is the delegation's own refusal (delegationRefusal); any other error is returned",
	{Function: "api.server.wholeID", Form: "err == nil", Ordinal: 1}:                                                                  "a candidate the prefix names answers its id; the other clauses answer a prefix no candidate carries and return any other error",
	{Function: "api.server.documentOfPath", Form: "bySlug", Ordinal: 1}:                                                               "a slug no document of target holds (ARTIFACT_NOT_FOUND) goes on to the filename match (resolveDocumentReferenceMatch), which answers its own refusals; any other answer of the read, the document or an error, is returned as it stands",
	{Function: "api.server.wholeID", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               "a prefix no candidate carries answers \"\", which its caller answers as the item not found; any other error is returned after the switch",
	{Function: "api.server.approveOnlyAskAnswerRefusal", Form: "err == nil", Ordinal: 1}:                                              "the ask's kind decides its refusal (approveOnlyAnswerRefusal); any other error is returned after the switch",
	{Function: "api.server.resolveShortIDs", Form: "api.server.resolvePathValue", Ordinal: 1}:                                         "missing, the route's 404 of a prefix nothing carries, and the resolution's error are both returned (if err != nil || missing != nil)",
	{Function: "api.askKind", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                      "no ask by that id returns pgx.ErrNoRows as it stands, which approveOnlyAskAnswerRefusal answers as the /api/v2 route's 404; any other error is wrapped with %w and returned",
	{Function: "api.server.loadDocumentReferences", Form: "api.queryer.Query", Ordinal: 1}:                                            "each branch makes the function's one query; its error is tested after both (if err != nil) and returned",
	{Function: "api.server.loadDocumentReferences", Form: "api.queryer.Query", Ordinal: 2}:                                            "each branch makes the function's one query; its error is tested after both (if err != nil) and returned",
	{Function: "api.queueAskDetails", Form: "api.queueAskCountsAndParts", Ordinal: 1}:                                                 "the count's refusal is held in countsErr and answered first by the apply the function returns, once the batch is closed",
	{Function: "api.documentRefKey", Form: "pgx.Row.Scan", Ordinal: 1}:                                                                "a document no row holds answers \"\", naming no document a block prefix is matched within, as an id that is no uuid does; any other error is wrapped with %w and returned",
	{Function: "api.issueRefKeys", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                 "an issue key no issue holds answers no keys, as a reference that names none does; any other error is returned",
	{Function: "api.findWrittenNode", Form: "errors.Is(readErr, pgx.ErrNoRows)", Ordinal: 1}:                                          "a node the gone read does not find under the issue answers err, FindNodeUnderIssue's own 404, again",
	{Function: "api.resultIsRetracted", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                            "no retraction row answers false, a result not retracted; any other error is wrapped with %w and returned",
	{Function: "api.specFormMarkdown", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                             "a version no row holds is the function's own 404 VERSION_NOT_FOUND; any other error is wrapped with %w and returned",
	{Function: "boardrank.neighbour", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                              "a neighbour no issue holds, or one the writer may not see, is ErrMissingNeighbour, which refuseBoardRank answers as the move's RANK_INPUT; any other error is returned",
	{Function: "boardrank.adjacent", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               "no issue next to from answers nil, an end of the order; any other error is wrapped with %w and returned",
	{Function: "docs.newestReview", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                "no review the query selects answers nil; any other error is wrapped with %w and returned",
	{Function: "itemblocks.Check", Form: "pmdoc.Parse", Ordinal: 1}:                                                                   "a body the parser refuses is read for the decision card without a tree (decisionCard with a nil document), as the browser reader draws the card whether the server could parse the body or not",
	{Function: "pmdoc.FindDecisionCard", Form: "err != nil", Ordinal: 1}:                                                              "the read's one error is a panic in it, this package's bug and no shape of the body, so the body keeps the verdict its own parse gave it: no card",
	{Function: "pmdoc.renderedMarkdownQuote", Form: "err != nil", Ordinal: 1}:                                                         "a quote that does not parse as markdown, or makes more elements than a write may, reads as no markdown (false)",
	{Function: "pmdoc.QuoteFinder.choose", Form: "pmdoc.quoteNotFound", Ordinal: 2}:                                                   "the miss is returned with the count of matches set on it first",
	{Function: "pmdoc.QuoteFinder.prepare", Form: "pmdoc.Node.Validate", Ordinal: 1}:                                                  "the validation's error is kept in f.err, which prepare returns on this call and on every later one",
	{Function: "pmdoc.validateTypedBlock", Form: "err != nil", Ordinal: 3}:                                                            "the attribute's error is wrapped with ErrSchema and returned (fmt.Errorf with a %w for each)",
	{Function: "pmdoc.parseMarkdown", Form: "pmdoc.parseMarkdownSource", Ordinal: 2}:                                                  "a parse that succeeds is answered; where the legacy read refuses the source too, the function returns this first parse's error (return nil, err)",
	{Function: "pmdoc.parseMarkdown", Form: "pmdoc.parseMarkdownSource", Ordinal: 3}:                                                  "the legacy read is a second try: its success is answered, and its error gives way to the first parse's, which the function returns",
	{Function: "pmdoc.parseMarkdownSource", Form: "pmdoc.markdownReader.parse", Ordinal: 1}:                                           "a nesting error is returned with its line moved to the source's; any other error is returned (if err != nil); err is reused by convert's call after it",
	{Function: "pmdoc.parseMarkdownSource", Form: "pmdoc.convert", Ordinal: 1}:                                                        "its error is returned (if err != nil); err is the named result the deferred literal sets where the parse panics",
	{Function: "pmdoc.newLineMachine", Form: "ast.Walk", Ordinal: 1}:                                                                  "every return of the function the walk is given answers a nil error, so ast.Walk answers none",
	{Function: "refs.OwedBlockNode", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                               "a document whose block index is not owed answers owed false, with nothing else; any other error is wrapped with %w and returned",
	{Function: "refs.blockPrefixCandidates", Form: "store.Queryer.Query", Ordinal: 1}:                                                 "each branch makes the function's one query; its error is tested after both (if err != nil), wrapped with %w and returned",
	{Function: "refs.blockPrefixCandidates", Form: "store.Queryer.Query", Ordinal: 2}:                                                 "each branch makes the function's one query; its error is tested after both (if err != nil), wrapped with %w and returned",
	{Function: "refs.Reader.Issues", Form: "refs.resolveIssueTargets", Ordinal: 1}:                                                    "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)",
	{Function: "refs.Reader.Questions", Form: "refs.Reader.scope", Ordinal: 1}:                                                        "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)",
	{Function: "refs.Reader.Questions", Form: "refs.questionMap", Ordinal: 1}:                                                         "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)",
	{Function: "refs.Reader.Items", Form: "refs.Reader.resolveItem", Ordinal: 1}:                                                      "a read that fails is logged and the text indexed as it is written (Reader.failed); a query that fails inside the write's own transaction aborts it, so the write fails at its next statement (the Reader's doc)",
	{Function: "store.cutBatchResults.Exec", Form: "store.cutBatchResults.statement", Ordinal: 1}:                                     "its error is returned (if err != nil); err is reused by the statement's Exec after it",
	{Function: "pmdoc.ParseTypedDirectiveOpen", Form: "err != nil", Ordinal: 1}:                                                       "an opening line whose attributes do not parse is no typed directive opener (false)",
	{Function: "pmdoc.nestingRefusal", Form: "pmdoc.inlineNesting", Ordinal: 1}:                                                       "found says whether inlineNesting's refusal holds: it is returned where one does, and the function answers none otherwise",
	{Function: "pmdoc.unescapeTablePipes", Form: "ast.Walk", Ordinal: 1}:                                                              "every return of the function the walk is given answers a nil error, so ast.Walk answers none",
	{Function: "the function literal #1 in pmdoc.unescapeTablePipes", Form: "ast.Walk", Ordinal: 1}:                                   "every return of the function the walk is given answers a nil error, so ast.Walk answers none",
	{Function: "refs.scopeOf", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                     "a source the read finds no row of has no scope (the zero ScopeMeta); any other error is wrapped with %w and returned",
	{Function: "refs.commentScope", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                "a source the read finds no row of has no scope (the zero ScopeMeta); any other error is wrapped with %w and returned",
	{Function: "refs.PendingDocument.Scope", Form: "refs.pendingScope", Ordinal: 1}:                                                   "the read's document and error are kept in d and answered on this call and on every later one (the method's doc)",
	{Function: "pmdoc.inlineNesting", Form: "ast.Walk", Ordinal: 1}:                                                                   "every return of the function the walk is given answers a nil error; the nesting refusal it finds is kept in refusal, which the function returns with found",
	{Function: "refs.backlinkCountSQL", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                     "item is one of itemKinds (slices.Contains tests it first), each of which tables knows, so it answers no error",
	{Function: "refs.heldByABlock", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                         "item ranges over itemKinds, each of which tables knows, so it answers no error",
	{Function: "refs.heldIssueMentionsArm", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                 "item ranges over itemKinds, each of which tables knows, so it answers no error",
	{Function: "refs.itemBlockLinks", Form: "refs.ItemKind.tables", Ordinal: 1}:                                                       "each caller passes a kind of itemKinds (ItemAsk, one ranged over itemKinds, or itemRead's, which it checks against them), each of which tables knows, so it answers no error",
	{Function: "refs.scopeRow", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                                                    "a source the read finds no row of has no scope (\"\"); any other error is wrapped with %w and returned",
	{Function: "pmdoc.parseTypedAttributeValue", Form: "err != nil", Ordinal: 5}:                                                      "the pointer value's parse error is wrapped with ErrBlockPointer and returned (fmt.Errorf with a %w for each)",
	{Function: "pmdoc.parseTypedAttributeValue", Form: "err != nil", Ordinal: 6}:                                                      "the parent count's refusal is wrapped with ErrBlockPointer and returned (fmt.Errorf with a %w for each)",
	{Function: "api.server.lensBodyTargetsHeld", Form: "api.findWrittenNode", Ordinal: 1}:                                             "its error is handed to bodyNodeHeld, which answers a 404 refusal as a node the step does not read (held false), any other refusal as one it reads, which the judge answers elsewhere (the function's doc), and any other error as the read's failure, which the function returns",
	{Function: "api.server.lensBodyTargetsHeld", Form: "api.findEndUnderIssue", Ordinal: 1}:                                           "its error is handed to bodyNodeHeld, which answers a 404 refusal as a node the step does not read (held false), any other refusal as one it reads, which the judge answers elsewhere (the function's doc), and any other error as the read's failure, which the function returns",
	{Function: "api.SpecForm.refuseSpecForm", Form: "api.SpecForm.specFormUnder", Ordinal: 1}:                                         "its result and error are handed to refusedSpecForm, which returns the error as it stands, the result's form refusal where it holds one, and the result otherwise",
	{Function: "store.cutBatchResults.Close", Form: "fn", Ordinal: 1}:                                                                 "a callback's error is kept in b.err, which ends the loop and which Close returns",
	{Function: "the function literal #6 in api.server.writeComment", Form: "api.scanCommentDelivery", Ordinal: 1}:                     "the scan's error is returned by the callback once the attempt is kept (attempts[index])",
	{Function: "the function literal #1 in api.queueStatusChangeStep", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:             "no row is a key another request took over, the function's own errRequestKeyTakenOver; any other error is returned",
	{Function: "the function literal #1 in docs.Service.sendEditNotice", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:           "no row is a notice the claim no longer holds, errEditNoticeUnclaimed, the function's own answer that nothing is sent; any other error is wrapped with %w and returned",
	{Function: "the function literal #5 in graphstore.queueNodes", Form: "errors.Is(err, pgx.ErrNoRows)", Ordinal: 1}:                 "no row is a node no other project holds, so nothing is refused; a row is the write's own ErrProjectMoved, and any other error is returned",
	{Function: "the function literal #1 in refs.BlockIndexing.queueStand", Form: "pgx.Row.Scan", Ordinal: 1}:                          "any error but no row is returned; no row is the revision fence's refusal, which the callback answers as its own error",
	{Function: "the function literal #1 in store.Queued.Exec", Form: "err != nil", Ordinal: 1}:                                        "Queued.failed wraps the statement's error with %w under its name, or answers it as it stands",
	{Function: "the function literal #1 in store.Queued.Query", Form: "err != nil", Ordinal: 1}:                                       "Queued.failed wraps the statement's error with %w under its name, or answers it as it stands",
}

// carryLater are the entries of carryTranslations whose reason leaves the error the clause drops
// to a later call of the judge, each with the function that call names (Census.Later).
var carryLater = map[SiteKey]string{
	{Function: "api.probeEqualMove", Form: "err != nil || !plan.Equal", Ordinal: 1}: "api.planBoardMove",
}

// carryResults are the calls on the judges' walks whose result's part can hold a refusal, each
// with how the judge carries it (Census.Results).
var carryResults = map[SiteKey]string{
	{Function: "api.server.closedOwnerRefusal", Form: "api.pooledOwnerRead", Ordinal: 1}:                  "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper",
	{Function: "api.server.correctedComment", Form: "api.pooledOwnerRead", Ordinal: 1}:                    "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper",
	{Function: "api.server.judgeCommentState", Form: "api.pooledOwnerRead", Ordinal: 1}:                   "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper",
	{Function: "api.server.judgeDocumentRemoval", Form: "api.pooledOwnerRead", Ordinal: 1}:                "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper",
	{Function: "api.openOwnerRefusal", Form: "api.pooledOwnerRead", Ordinal: 1}:                           "ownerRead is a func whose error is the owner row's read; ownerStatus calls it and answers that error through refuseMissingArtifact, a carry helper",
	{Function: "api.server.projectScopeRefusal", Form: "api.server.resolverOf", Ordinal: 1}:               "projectResolver is a func whose error is the read of the row's project; the function calls it and returns its error before any other use of the result",
	{Function: "api.server.projectScopeRefusal", Form: "api.server.secondProjectResolverFor", Ordinal: 1}: "projectResolver is a func whose error is the read of the row's project; the function calls it and returns its error before any other use of the result",
	{Function: "refs.planAskParts", Form: "refs.askPartsSource", Ordinal: 1}:                              "the block source is handed to planItemBlocks, whose error the function returns, after the source's own error",
	{Function: "refs.PlanItemIndex", Form: "refs.itemBodySource", Ordinal: 1}:                             "the block source is handed to planItemBlocks, whose error and plan the function returns as they stand",
	{Function: "refs.PlanNewItemIndex", Form: "refs.itemBodySource", Ordinal: 1}:                          "the block source is handed to planItemBlocks, whose error and plan the function returns as they stand",
	{Function: "api.server.judgeIssueStatusChange", Form: "api.server.planStatusChangeOn", Ordinal: 1}: "statusChangePlan's conflict is the parent-status " +
		"refusal, which the judge answers per step (parentStatusConflictOf) where the write would, after the plan's error",
	{Function: "api.server.judgeStep", Form: "layer.judge", Ordinal: 1}: "judgeStep tests the layer's error first; then it answers layerJudgement's refusal through " +
		"refused (a carry helper), its inputRefusal at-call INPUT_REFUSED through inputRefused, and its atCall through atCallStep, each in its own case",
	{Function: "api.unaddressed", Form: "store.ReadSQLState", Ordinal: 1}:                                                     "the state's Postgres error is err's own, which the function only tests for SQLSTATE 22P02 (InvalidTextRepresentation); it answers a bool",
	{Function: "store.Pool.sendBatchAtCut", Form: "store.bindBatch", Ordinal: 1}:                                              "each bound statement keeps its queued callback (fn), which cutBatchResults runs as the batch is read and answers through its reads and Close; Bind's refusal is the batch's error (errBatchResults)",
	{Function: "store.cutTx.SendBatch", Form: "store.bindBatch", Ordinal: 1}:                                                  "each bound statement keeps its queued callback (fn), which cutBatchResults runs as the batch is read and answers through its reads and Close; Bind's refusal is the batch's error (errBatchResults)",
	{Function: "api.sendAskDetails", Form: "queue", Ordinal: 1}:                                                               "the apply queue answers is called once the batch is sent and closed, and its error returned",
	{Function: "api.queueAskReadDetails", Form: "api.queueAskDetails", Ordinal: 1}:                                            "the apply it answers is answered as it stands at a cut, and otherwise called first by the apply this function answers, which returns its error",
	{Function: "docs.QueuedVersionMarkdown", Form: "docs.queueFor", Ordinal: 1}:                                               "the ledger is read only for a queued version's markdown (PendingVersionMarkdown), which answers a string and whether it holds one; nothing of an error the ledger holds is answered",
	{Function: "store.cutBatchResults.Exec", Form: "store.cutBatchResults.statement", Ordinal: 1}:                             "Exec reads the statement's SQL and arguments alone; the statement's callback (fn) is what reads its result, and Close runs it and answers its error (b.err)",
	{Function: "docs.queueFor", Form: "docs.ledgerFrom", Ordinal: 1}:                                                          "the ledger is answered as it stands, or nil where it queues no write of tx, and QueuedVersionMarkdown, its caller on a judge's walk, reads only a queued version's markdown of it",
	{Function: "pmdoc.defaultAttributes", Form: "pmdoc.writtenDefault", Ordinal: 1}:                                           "the value is the attribute's declared default in the schema, stored in the block's values; it holds no error",
	{Function: "pmdoc.parseStoredTypedAttributeValue", Form: "pmdoc.parseTypedAttributeValue", Ordinal: 1}:                    "the parsed attribute value is returned as it stands with the parse's error, for typedDirectiveRefusal, which stores the value in the block's values and wraps the error with ErrSchema",
	{Function: "the function literal #1 in events.Broker.QueueAppendWithLogins", Form: "events.withThreadLogins", Ordinal: 1}: "the payload with its thread logins set becomes the event's payload; withThreadLogins answers the payload's own type, which holds no error, and its error is returned",
}

// carryRewrites are the defer statements on the judges' walks that change a result after a return
// statement and change no answer (Census.Rewrites).
var carryRewrites = map[SiteKey]string{
	{Function: "pmdoc.parseMarkdownSource", Form: "(func() literal)", Ordinal: 1}: "the deferred literal sets the results only where the parse panicked, to the zero document and the ErrPanic error panicked returns (pmdoc/panic.go), so it changes no answer a return statement gives",
	{Function: "pmdoc.findDecisionCard", Form: "(func() literal)", Ordinal: 1}:    "the deferred literal sets the results only where the read panicked, to the zero card and the ErrPanic error panicked returns (pmdoc/panic.go), so it changes no answer a return statement gives",
}

// carryContexts are the functions on the judges' walks that return a context.Context they derive
// with a cause or a value, each with why that context carries no refusal (Census.Contexts).
var carryContexts = map[string]string{
	"api.withHidden": "the value it derives the context with is hiddenNames, the ids and the issue keys a request names that its caller " +
		"does not see: two lists of strings, which hold no error, no code and no at-call",
}
