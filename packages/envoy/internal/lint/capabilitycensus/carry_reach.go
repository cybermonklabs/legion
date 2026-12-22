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
// operands reach through fields, elements, pointees, map keys and values, and interfaces; a write
// changes the value its pointer, slice, map or channel designates, of its written type, so a call
// can change that memory only where a type of value it can write is one that memory holds
// (laterShares). A value of an interface can be of each type of the module that a conversion gives
// that interface (laterImplementers), and of a type outside the module, which the census reads as
// memory of an unknown type that any other such interface, or a value of a type outside the module
// with the interface's methods, can share (outsideMeets). An interface Census.LaterInterfaces names
// widens to none: a value of it changes nothing a later call reads through it.

// laterReach is what a value holds, as the census reads its Holding (program.Holding) through the record
// of each named type of the module (program.Program.ThroughType) and through each interface to its
// implementers: objects, the type of each value it reaches, which a write through it changes;
// closed, those and each type their storage holds; types, each named type of the module it holds,
// in its own storage or beyond, whose methods a callee can run on it; markers, each interface it
// reaches a value of (program.MarkerOf), and returns each one a method of its types hands back;
// and wide and funcs as Holding sets them.
type laterReach struct {
	objects, closed, types, markers, returns map[string]bool
	wide, funcs                              bool
}

// reachOf is what ref's Holding holds (laterReach), read once.
func (r *run) reachOf(ref program.HeldRef) *laterReach {
	if reach, ok := r.carry.reaches[ref]; ok {
		return reach
	}
	reach := &laterReach{objects: map[string]bool{}, closed: map[string]bool{}, types: map[string]bool{}, markers: map[string]bool{}, returns: map[string]bool{}}
	b := reachBuild{r: r, reach: reach, read: map[reachStep]bool{}, widened: map[string]bool{}}
	b.held(ref.Read(), false)
	b.widen()
	r.carry.reaches[ref] = reach
	return reach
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
// value's own storage or of a value beyond it (reachStep), and each marker it widened.
type reachBuild struct {
	r       *run
	reach   *laterReach
	read    map[reachStep]bool
	widened map[string]bool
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
	b.reach.wide = b.reach.wide || held.Wide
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
		b.held(record.Value, object)
	case !module:
		b.reach.wide = true
	}
}

// widen adds, for each interface the value reaches a value of, each implementer and what it
// holds, and for each one a method hands back, each implementer's methods (types), until it meets
// none it has not widened.
func (b *reachBuild) widen() {
	for {
		var fresh []string
		for _, set := range []map[string]bool{b.reach.markers, b.reach.returns} {
			for marker := range set {
				if !b.widened[marker] {
					fresh = append(fresh, marker)
				}
			}
		}
		if len(fresh) == 0 {
			return
		}
		for _, marker := range fresh {
			b.widened[marker] = true
			returned := !b.reach.markers[marker]
			for _, key := range b.r.laterImplementers(marker) {
				b.reach.types[key] = true
				if returned {
					if record, ok := b.r.typeRecord(key); ok {
						for _, each := range record.Value.Returns {
							b.reach.returns[each] = true
						}
					}
					continue
				}
				b.reach.objects[key] = true
				b.reach.closed[key] = true
				b.named(key, true)
			}
		}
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
// the least by name; or, where x or memory reaches a value of a type outside the module that the
// other can share (outsideMeets), the marker of that interface; or "a value whose type the summary
// cannot tell" where either is wide. False where none is.
func (r *run) laterShares(x, memory *laterReach) (string, bool) {
	if x.wide || memory.wide {
		return "a value whose type the summary cannot tell", true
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
