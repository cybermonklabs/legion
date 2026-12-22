package capabilitycensus

import (
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What memory a later call reads can be, by type, and what a call between a translation's call and
// its later call can write of it (Translation.Later). The memory the later call reads is what its
// operands reach through fields, elements, pointees and map keys and values, and the interfaces
// they reach; a write changes the value its pointer, slice, map or channel designates, of its
// written type, so a call with no entry can change that memory only where a type of value it can
// write is one that memory holds, or where both reach a value of one interface (laterShares). A
// value of an interface open to types outside the module can be of a type that any other such
// interface, or a value of a type outside the module with the interface's methods, can share
// (outsideMeets). Only the methods an entry's callee runs widen an interface, to each type of the
// module that a conversion gives it (laterRunTypes). An interface Census.LaterInterfaces names
// widens to none: a value of it changes nothing a later call reads through it.

// laterReach is what a value holds, as the census reads its Holding (program.Holding) through the
// record of each named type (typeRecord): objects, the type of each value it reaches, which a write
// through it changes; closed, those and each type their storage holds; types, each named type of the
// module it holds, in its own storage or beyond, whose methods a callee can run on it; markers,
// each interface it reaches a value of (program.MarkerOf), and returns each one a method of its
// types hands back; runs, what laterRunTypes reads of it, once; wide and funcs as Holding sets
// them, and unknown, where it is wide, the named types whose records the read took to the first
// value it cannot tell, outermost first.
type laterReach struct {
	objects, closed, types, markers, returns map[string]bool
	runs                                     map[string]bool
	wide, funcs                              bool
	unknown                                  string
}

// reachOf is what ref's Holding holds (laterReach), read once.
func (r *run) reachOf(ref program.HeldRef) *laterReach {
	if reach, ok := r.carry.reaches[ref]; ok {
		return reach
	}
	reach := &laterReach{objects: map[string]bool{}, closed: map[string]bool{}, types: map[string]bool{}, markers: map[string]bool{}, returns: map[string]bool{}}
	b := reachBuild{r: r, reach: reach, read: map[reachStep]bool{}}
	b.held(ref.Read(), false)
	r.carry.reaches[ref] = reach
	return reach
}

// laterRunTypes is each named type of the module whose methods a callee that runs the methods of a
// value of reach can run: each reach holds, and, through each interface it reaches a value of or a
// method of those types hands back, each type of the module a conversion gives the interface
// (laterImplementers) and the types that one holds in turn, read once.
func (r *run) laterRunTypes(reach *laterReach) map[string]bool {
	if reach.runs != nil {
		return reach.runs
	}
	runs := maps.Clone(reach.types)
	var markers []string
	for _, set := range []map[string]bool{reach.markers, reach.returns} {
		markers = append(markers, slices.Sorted(maps.Keys(set))...)
	}
	widened := map[string]bool{}
	for len(markers) > 0 {
		marker := markers[0]
		markers = markers[1:]
		if widened[marker] {
			continue
		}
		widened[marker] = true
		for _, key := range r.laterImplementers(marker) {
			held := r.typeReach(key)
			for each := range held.types {
				runs[each] = true
			}
			markers = append(markers, slices.Sorted(maps.Keys(held.markers))...)
			markers = append(markers, slices.Sorted(maps.Keys(held.returns))...)
		}
	}
	reach.runs = runs
	return runs
}

// typeReach is what a value of the named type of the module key reaches as a receiver: the value
// itself, which a method that takes its pointer writes, and what it holds.
func (r *run) typeReach(key string) *laterReach {
	held, ok := r.carry.typeHelds[key]
	if !ok {
		held = &program.Holding{Objects: []string{key}}
		r.carry.typeHelds[key] = held
	}
	return r.reachOf(program.HeldRef{Held: held})
}

// laterMemory is the memory the later call reads through vars (laterReach), each of a type no
// entry of Census.LaterInterfaces names.
func (r *run) laterMemory(vars []*types.Var) *laterReach {
	helds := make([]*program.Holding, 0, len(vars))
	for _, variable := range vars {
		helds = append(helds, r.carry.describe.Of(variable.Type()))
	}
	return r.reachOf(program.HeldRef{Held: r.carry.describe.Merge(helds)})
}

// reachBuild is one reading of a laterReach: each named type's record it read, as a part of the
// value's own storage or of a value beyond it (reachStep), and path, the named types whose records
// it is reading, outermost first.
type reachBuild struct {
	r     *run
	reach *laterReach
	read  map[reachStep]bool
	path  []string
}

// reachStep is a named type of the module whose record a reachBuild read, as a part of a value
// beyond the value read (object) or of its own storage.
type reachStep struct {
	key    string
	object bool
}

// held adds what held holds, held being the storage of a value beyond the value read (object) or
// of its own.
func (b *reachBuild) held(held *program.Holding, object bool) {
	for _, key := range held.Root {
		if object {
			b.reach.closed[key] = true
		}
		b.named(key, object)
	}
	for _, key := range held.Objects {
		b.reach.objects[key] = true
		b.reach.closed[key] = true
		b.named(key, true)
	}
	for _, key := range held.Contents {
		b.reach.closed[key] = true
		b.named(key, true)
	}
	for _, marker := range held.Interfaces {
		b.reach.markers[marker] = true
	}
	for _, marker := range held.Returns {
		b.reach.returns[marker] = true
	}
	for _, key := range held.Instances {
		b.reach.types[key] = true
	}
	if held.Wide {
		b.unknown("a type parameter's or an unsafe.Pointer's value")
	}
	b.reach.funcs = b.reach.funcs || held.Funcs
}

// named adds what the named type key holds, as its record reads it: a type of the module it does
// not record holds itself alone, and a type outside the module that no record or read holds can
// hold anything.
func (b *reachBuild) named(key string, object bool) {
	module := moduleTypeKey(key)
	if !module && !outsideTypeKey(key) {
		return
	}
	if module {
		b.reach.types[key] = true
	}
	if b.read[reachStep{key, true}] || b.read[reachStep{key, object}] {
		return
	}
	b.read[reachStep{key, object}] = true
	record, ok := b.r.typeRecord(key)
	switch {
	case ok:
		b.path = append(b.path, key)
		b.held(record.Value, object)
		b.path = b.path[:len(b.path)-1]
	case !module:
		b.unknown(key + ", which no record reads")
	}
}

// unknown marks the reach wide, where it holds a value whose type the read cannot tell, what, and
// keeps the path to the first such value.
func (b *reachBuild) unknown(what string) {
	if !b.reach.wide {
		b.reach.wide = true
		b.reach.unknown = strings.Join(append(slices.Clone(b.path), what), " > ")
	}
}

// laterImplementers is each type of the module of the production closure that a conversion gives
// an interface (program.Converted) whose method set holds each method of marker's interface, read
// once; none for an interface Census.LaterInterfaces names, which it marks read.
func (r *run) laterImplementers(marker string) []string {
	if held, ok := r.carry.implementers[marker]; ok {
		return held
	}
	name, methods, _ := program.MarkerOf(marker)
	var held []string
	if name == "" || !r.laterInterface(name) {
		if r.carry.converted == nil {
			r.carry.converted = r.c.convertedTypes()
		}
		for _, key := range r.carry.converted {
			record, _ := r.typeRecord(key)
			if !slices.ContainsFunc(methods, func(method string) bool { return !slices.Contains(record.Names, method) }) {
				held = append(held, key)
			}
		}
	}
	r.carry.implementers[marker] = held
	return held
}

// typeRecord is the record of the named type key, read once: a type of the module's own
// (program.Program.ThroughType), and a type outside the module's in the package of the closure that
// records it (program.Package.ThroughOutside) or, for one only package api's syntax holds, as the
// census's own read of types holds it (program.Describer.OutsideRead).
func (r *run) typeRecord(key string) (program.TypeRead, bool) {
	if held, ok := r.carry.types[key]; ok {
		return held, held.Value != nil
	}
	var held program.TypeRead
	var ok bool
	if moduleTypeKey(key) {
		held, ok = r.c.prog.ThroughType(key)
	} else {
		if r.carry.outside == nil {
			r.carry.outside = map[string]outsideRecord{}
			for _, pkg := range r.c.prog.Packages {
				for index, record := range pkg.ThroughOutside {
					if _, found := r.carry.outside[record.Name]; !found {
						r.carry.outside[record.Name] = outsideRecord{pkg, index}
					}
				}
			}
		}
		if at, found := r.carry.outside[key]; found {
			held, ok = at.pkg.TypeRead(at.pkg.ThroughOutside[at.index]), true
		} else {
			held, ok = r.carry.describe.OutsideRead(key)
		}
	}
	if !ok {
		held = program.TypeRead{}
	}
	r.carry.types[key] = held
	return held, ok
}

// outsideRecord is a record of Package.ThroughOutside: the package's, by its index.
type outsideRecord struct {
	pkg   *program.Package
	index int
}

// moduleTypeKey reports whether key, a type's key in a Holding, names a named type of the module
// with no type arguments: "<path>.<name>", which no other type's key reads as.
func moduleTypeKey(key string) bool {
	dot := strings.LastIndex(key, ".")
	return dot > 0 && !strings.ContainsAny(key, "[]*(){} ,") && report.InModule(key[:dot])
}

// outsideTypeKey reports whether key, a type's key in a Holding, names a named type outside the
// module with no type arguments.
func outsideTypeKey(key string) bool {
	dot := strings.LastIndex(key, ".")
	return dot > 0 && !strings.ContainsAny(key, "[]*(){} ,") && !report.InModule(key[:dot])
}

// laterShares is a type of value x can write (its objects) that memory holds (its closed types),
// the least by name; or an interface both reach a value of, whose value can be the same, the
// interface not one Census.LaterInterfaces names; or, where x or memory reaches a value of a type
// outside the module that the other can share (outsideMeets), the marker of that interface; or "a
// value whose type the summary cannot tell", with the path to it (laterReach.unknown), where either
// is wide. False where none is.
func (r *run) laterShares(x, memory *laterReach) (string, bool) {
	if x.wide {
		return "a value whose type the summary cannot tell, at " + x.unknown, true
	}
	if memory.wide {
		return "a value whose type the summary cannot tell, at " + memory.unknown, true
	}
	var met []string
	for key := range x.objects {
		if memory.closed[key] {
			met = append(met, key)
		}
	}
	if len(met) > 0 {
		return slices.Min(met), true
	}
	for _, marker := range slices.Sorted(maps.Keys(x.markers)) {
		if name, _, _ := program.MarkerOf(marker); memory.markers[marker] && (name == "" || !r.laterInterface(name)) {
			return marker, true
		}
	}
	for _, marker := range slices.Sorted(maps.Keys(x.markers)) {
		if r.outsideMeets(marker, memory.closed, memory.markers) {
			return marker, true
		}
	}
	for _, marker := range slices.Sorted(maps.Keys(memory.markers)) {
		if r.outsideMeets(marker, x.objects, x.markers) {
			return marker, true
		}
	}
	return "", false
}

// outsideMeets reports whether a value of a type outside the module that marker's interface can
// hold can be one of keys, or a value another interface of markers holds: where the interface is
// open to such types (no unexported method of the module's, and no interface Census.LaterInterfaces
// names), and markers holds an interface open to them too, or keys a named type outside the module
// whose pointer's method set holds the interface's methods.
func (r *run) outsideMeets(marker string, keys, markers map[string]bool) bool {
	if !r.outsideOpen(marker) {
		return false
	}
	for other := range markers {
		if r.outsideOpen(other) {
			return true
		}
	}
	_, methods, _ := program.MarkerOf(marker)
	for key := range keys {
		if outsideTypeKey(key) && r.outsideHolds(key, methods) {
			return true
		}
	}
	return false
}

// outsideOpen reports whether a value of a type outside the module can be a value of marker's
// interface: it holds no unexported method of a package of the module, and Census.LaterInterfaces
// does not name it.
func (r *run) outsideOpen(marker string) bool {
	name, _, closed := program.MarkerOf(marker)
	return !closed && (name == "" || !r.laterInterface(name))
}

// outsideHolds reports whether the pointer's method set of the named type outside the module key
// holds each of methods, as its record reads it (typeRecord); true where none does, whose methods
// the census cannot tell.
func (r *run) outsideHolds(key string, methods []string) bool {
	record, ok := r.typeRecord(key)
	return !ok || !slices.ContainsFunc(methods, func(method string) bool { return !slices.Contains(record.Names, method) })
}
