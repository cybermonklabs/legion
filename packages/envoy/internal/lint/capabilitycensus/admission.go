package capabilitycensus

import (
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

const controllerRuleName = "controllerRule"

func (r *run) installers() []*node {
	if r.layers == nil {
		return nil
	}
	var held []*node
	for key, stores := range r.c.readParamStores() {
		if !slices.ContainsFunc(stores, r.c.scopedContextKey) {
			continue
		}
		for _, each := range r.c.callersOf(key.fn) {
			if r.layers.visited[each.fn] && !slices.Contains(held, each.fn) {
				held = append(held, each.fn)
			}
		}
	}
	slices.SortFunc(held, func(x, y *node) int { return strings.Compare(x.name, y.name) })
	return held
}

func (c *checker) admittingRoutes() map[string]bool {
	rule := c.controllerRule()
	every := rule == nil || program.ZeroConstant(rule.Val())
	assigned := map[string]bool{}
	for _, pkg := range c.prog.Packages {
		for _, name := range pkg.AssignedVars {
			assigned[name] = true
		}
	}
	declared := map[*routes.Declaration]routes.Alternatives{}
	for _, each := range c.read.Declared {
		declared[each.Declaration] = each.Alternatives
	}
	admitting := map[string]bool{}
	for _, route := range c.read.Table.Routes() {
		read := declared[route.Declaration]
		admitting[route.Name()] = admitting[route.Name()] || every || read.Unread != "" ||
			slices.ContainsFunc(read.Through, func(variable *types.Var) bool { return assigned[variable.Pkg().Path()+"."+variable.Name()] }) ||
			slices.ContainsFunc(read.Values, func(value constant.Value) bool {
				return value.Kind() == rule.Val().Kind() && constant.Compare(value, token.EQL, rule.Val())
			})
	}
	return admitting
}

func (c *checker) controllerRule() *types.Const {
	rule, _ := c.pass.Pkg.Scope().Lookup(controllerRuleName).(*types.Const)
	return rule
}

func (r *run) uninstalledLayers(layers *node, admission Admission) *walk {
	var pinned []*node
	for _, n := range r.installers() {
		if _, ok := admission.Code[n.name]; ok {
			pinned = append(pinned, n)
		}
	}
	if len(pinned) == 0 {
		return nil
	}
	w := &walk{run: r, visited: map[*node]bool{}, dropped: map[*node]bool{}, typeGate: newTypeGate[edge](r), values: map[*node][]fieldValue{},
		origins: []*node{layers}, storedFor: map[*node][]edge{}}
	for _, n := range pinned {
		w.visited[n] = true
	}
	w.walk(layers)
	for _, n := range pinned {
		delete(w.visited, n)
	}
	w.answers = true
	return w
}

func (r *run) admissionFaults(admission Admission) []finding {
	if admission.Reason == "" && len(admission.Code) == 0 {
		return nil
	}
	c := r.c
	unpinned := map[*node]string{}
	for _, installer := range r.installers() {
		if _, ok := admission.Code[installer.name]; !ok {
			unpinned[installer] = "it calls a setter whose parameter a key of Census.RequestScoped stores, so the walk that answers a covered route " +
				"that names no controller rule leaves it out only where Census.Admission pins its code"
		}
		for _, each := range c.callersOf(installer) {
			caller := each.fn
			if !r.layers.visited[caller] {
				continue
			}
			if declaring := c.declaringOf(caller); len(declaring) > 0 {
				caller = declaring[len(declaring)-1]
			}
			if _, ok := admission.Code[caller.name]; !ok && unpinned[caller] == "" {
				unpinned[caller] = "it calls the installer " + installer.name + ", whose install Census.Admission holds to the routes that name a " +
					"controller rule"
			}
		}
	}
	var faults []finding
	if rule := c.controllerRule(); rule != nil && program.ZeroConstant(rule.Val()) {
		faults = append(faults, finding{at: rule.Pos(), check: checkInput, subject: "api." + controllerRuleName, message: "it holds its type's zero value, " +
			"so a declaration that leaves out OAuthAlternative, or an authority that leaves out Alternative, names it where the census reads no value, " +
			"and the walk of Census.Admission counts every route as naming it: give controllerRule a value other than its type's zero value"})
	}
	for _, n := range slices.SortedFunc(maps.Keys(unpinned), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		faults = append(faults, c.findingAt(n, checkStop, "routeLayers' walk enters it, and "+unpinned[n]+", and the entry pins no code of it: read the "+
			"entry's reason against its code, and pin its hash there (capabilitycensus.Stops) where the reason holds for it"))
	}
	if c.code == nil {
		c.code = newBuiltCodeWithBoundaries(c.prog, c.collectionBoundaries)
	}
	for _, name := range slices.Sorted(maps.Keys(admission.Code)) {
		named := c.named[name]
		if len(named) == 0 {
			faults = append(faults, c.staleAt(name, checkStop, "Census.Admission pins its code, and the program holds no such function: point the pin "+
				"at the function the entry's reason reads, or take it out"))
			continue
		}
		if fault, stale := r.pinFault(c.code, checkStop, "Admission", name, named, admission.Code[name]); stale {
			faults = append(faults, fault)
		}
	}
	return faults
}
