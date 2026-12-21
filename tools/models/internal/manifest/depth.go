package manifest

import (
	"fmt"
	"math/big"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var searchStages = []string{"simulate", "exhaustive"}

// SeedPattern is the syntax accepted for nonnegative integer seed strings.
const SeedPattern = `[0-9]+|0[xX][0-9a-fA-F]+|0[bB][01]+|0[oO][0-7]+`

func IsSeed(s string) bool { return seedPattern.matches(s) }

// ParseSeed converts a seed matching SeedPattern to a Go test's uint64 seed.
func ParseSeed(seed string) (uint64, error) {
	base := 10
	if len(seed) > 2 && seed[0] == '0' && strings.ContainsRune("xXbBoO", rune(seed[1])) {
		base = 0
	}
	return strconv.ParseUint(seed, base, 64)
}

// tlcKinds are the bounds an exhaustive depth can override. `transpile` bounds the one
// `quint compile --target=tlaplus` of an entry; the others bound one TLC run each.
var tlcKinds = []string{"hold", "violate", "temporal", "witness", "fault", "transpile"}
var heapPattern = fullMatch(`[1-9][0-9]*[kKmMgG]`)

// DefaultTLCTimeout applies when neither an override nor a timeout is set.
const DefaultTLCTimeout = "1800s"

const deepMinutes = 350

type modelFacts struct {
	dir, kind      string
	config         object
	fuzz, deepFuzz int
	props          []property
	faults         []fault
	familyTimeout  big.Int
}

func duration(value any) time.Duration {
	s, _ := value.(string)
	d, _ := time.ParseDuration(s)
	return d
}

func tlcDefault(bounds object) string {
	if bounds.has("timeout") {
		return bounds.text("timeout")
	}
	return DefaultTLCTimeout
}

func tlcTimeout(bounds object, kind string) string {
	overrides := bounds.obj("timeouts")
	if overrides.has(kind) {
		return overrides.text(kind)
	}
	return tlcDefault(bounds)
}

// tlcRun is one TLC run, with the bound it names for itself, if any. A run of the `transpile`
// kind is not a check but the one `quint compile --target=tlaplus` of an entry, which the checks
// of that entry share.
type tlcRun struct{ kind, timeout string }

func tlcRuns(config, depth object, props []property, faults []fault, stages []string) []tlcRun {
	if !depth.has("exhaustive") || !slices.Contains(stages, "exhaustive") {
		return nil
	}
	d := Depth{}
	if depth.has("simulate") {
		b := entryBounds(depth.obj("simulate"))
		d.Simulate = &b
	}
	if depth.has("exhaustive") {
		b := entryBounds(depth.obj("exhaustive"))
		d.Exhaustive = &b
	}
	cfg := entryConfig(config)
	var runs []tlcRun
	// One transpile for each entry the unpatched checks read, and one for each fault, which
	// patches a tree of its own.
	var entries []QuintEntry
	transpiles := 0
	reads := func(p property) {
		e := d.Exhaustive.Entry(cfg, "exhaustive", p.routing())
		if !slices.ContainsFunc(entries, func(o QuintEntry) bool { return SameQuintEntry(e.Main, e.Module, o.Main, o.Module) }) {
			entries = append(entries, e)
		}
	}
	holds := false
	for _, p := range props {
		if p.stage == "inductive" {
			// A sampled catch may end an inductive hold's fault before its TLC search; the count
			// takes the miss.
			for _, f := range faults {
				if f.violates == p.name && SearchesFault(p.routing(), f.routing(), "exhaustive") {
					runs = append(runs, tlcRun{"fault", f.timeout})
					transpiles++
				}
			}
			continue
		}
		if !p.routing().ChecksStage("exhaustive") {
			continue
		}
		decided := SimulationBacked(cfg, d, stages, p.routing()) && p.stage == "" && !p.temporal
		switch {
		case p.temporal:
			runs = append(runs, tlcRun{"temporal", p.timeout})
			reads(p)
		case p.kind == "hold":
			// Every non-temporal hold shares one run at its kind's bound, and the reruns after a
			// combined violation share what that run left of it (runner/search_batch.go).
			if !holds {
				holds = true
				runs = append(runs, tlcRun{kind: "hold"})
				reads(p)
			}
		case !decided:
			runs = append(runs, tlcRun{p.kind, p.timeout})
			reads(p)
		}
		for _, f := range faults {
			if f.violates == p.name && len(f.tests) == 0 && f.stage != "simulate" &&
				(!decided || f.stage == "exhaustive" || p.kind == "witness") {
				runs = append(runs, tlcRun{"fault", f.timeout})
				transpiles++
			}
		}
	}
	for range len(entries) + transpiles {
		runs = append(runs, tlcRun{kind: "transpile"})
	}
	return runs
}

// SameQuintEntry compares the cleaned main paths and the Quint module names.
func SameQuintEntry(main, module, otherMain, otherModule string) bool {
	return filepath.Clean(main) == filepath.Clean(otherMain) && module == otherModule
}

func tlcBudget(config, depth object, props []property, faults []fault, stages []string) *big.Int {
	bounds, total := depth.obj("exhaustive"), new(big.Int)
	for _, run := range tlcRuns(config, depth, props, faults, stages) {
		timeout := run.timeout
		if timeout == "" {
			timeout = tlcTimeout(bounds, run.kind)
		}
		total.Add(total, big.NewInt(int64(duration(timeout))))
	}
	return total
}

// ExhaustiveBudget returns the selected model's TLC-only budget, without simulation.
// The model must have been loaded and validated by Load.
func (m Manifest) ExhaustiveBudget(id, depth string) *big.Int {
	for _, value := range m.models {
		model := value.(object)
		if model.text("id") != id {
			continue
		}
		props := array(model, "properties", func(p object) property {
			return property{name: p.text("name"), kind: p.text("kind"), temporal: p.get("temporal") == true, goTest: p.has("go_test"), stage: p.text("stage"), timeout: p.text("timeout"), depths: texts(p, "depths")}
		})
		props = slices.DeleteFunc(props, func(p property) bool { return !p.routing().ChecksAt(depth) })
		faults := array(model, "faults", func(f object) fault {
			return fault{violates: f.text("violates"), stage: f.text("stage"), timeout: f.text("timeout"), tests: texts(f, "tests")}
		})
		return tlcBudget(model.obj("quint"), model.obj("depths").obj(depth), props, faults, []string{"exhaustive"})
	}
	return new(big.Int)
}

// budget holds the deep depth's check bounds to the job's limit. A depth in legs counts as it does
// without them: the stages that decide a property share a leg (legs.go), so the leg that runs
// exhaustive runs every TLC check of the depth, and the other legs run none.
func (v validator) budget(depth object, facts *modelFacts) error {
	if facts.kind == "lean" {
		return v.withinBudget("depths.deep", new(big.Int).Mul(big.NewInt(int64(facts.deepFuzz)), big.NewInt(int64(duration(depth.get("fuzz"))))))
	}
	props := slices.DeleteFunc(slices.Clone(facts.props), func(p property) bool { return !p.routing().ChecksAt("deep") })
	total := tlcBudget(facts.config, depth, props, facts.faults, searchStages)
	if slices.ContainsFunc(props, func(p property) bool {
		return p.routing().ChecksStage("exhaustive") && p.kind == "hold" && !p.temporal
	}) {
		total.Add(total, &facts.familyTimeout)
	}
	return v.withinBudget("depths.deep", total)
}

func (v validator) withinBudget(field string, total *big.Int) error {
	if total.Cmp(big.NewInt(int64(deepMinutes*time.Minute))) <= 0 {
		return nil
	}
	whole, ns := new(big.Int), new(big.Int)
	whole.QuoRem(total, big.NewInt(int64(time.Second)), ns)
	seconds := whole.String()
	if ns.Sign() != 0 {
		seconds += strings.TrimRight(fmt.Sprintf(".%09d", ns.Int64()), "0")
	}
	return v.error(field, fmt.Sprintf("check bounds total %ss, exceeding the %d-minute job limit (%ds)", seconds, deepMinutes, deepMinutes*60))
}

func (v validator) depths(value any, facts modelFacts) error {
	optionalDepth := ""
	if facts.kind == "quint" {
		optionalDepth = "sim"
	}
	depths, err := v.fields(value, "depths", "ci deep", optionalDepth)
	if err != nil {
		return err
	}
	inTLC := make(set)      // The properties a depth that checks them runs in TLC.
	faultInTLC := make(set) // The faults a depth that checks their property searches in TLC.
	for _, name := range depths.keys {
		field := "depths." + name
		if name == "sim" {
			d, err := v.fields(depths.get(name), field, "limit", "")
			if err != nil {
				return err
			}
			if err := v.depthSettings(d, name, field); err != nil {
				return err
			}
			continue
		}
		var required string
		optional := "seeds cases faults legs"
		if name == "ci" {
			required = "limit"
		} else {
			optional += " limit"
		}
		if facts.fuzz > 0 {
			required += " fuzz"
		}
		if facts.kind == "quint" {
			optional += " simulate exhaustive inductive"
		}
		d, err := v.fields(depths.get(name), field, required, optional)
		if err != nil {
			return err
		}
		if err := v.depthSettings(d, name, field); err != nil {
			return err
		}
		if facts.kind == "lean" {
			if d.has("faults") {
				return v.error(field+".faults", "only a Quint model runs a fault module")
			}
			if facts.fuzz > 0 && duration(d.get("fuzz")) <= 0 {
				return v.error(field+".fuzz", "expected a positive Go duration")
			}
			continue
		}
		if d.has("faults") && name == "deep" {
			return v.error(field+".faults", "each fault keeps its patch, which runs at deep, so deep takes no fault module")
		}
		if d.has("faults") && d.has("exhaustive") {
			return v.error(field+".faults", "a depth with exhaustive runs each fault as a patch, so it takes no fault module")
		}
		if d.has("faults") && !d.has("simulate") {
			return v.error(field+".faults", "a fault module runs with the depth's simulate seed and bounds, and this depth has no simulate")
		}
		if !d.has("simulate") && !d.has("exhaustive") {
			return v.error(field, "a Quint depth needs simulate or exhaustive")
		}
		var requiredBy []string
		for i, p := range facts.props {
			if !p.routing().ChecksAt(name) {
				continue
			}
			if d.has("exhaustive") && p.routing().ChecksStage("exhaustive") {
				inTLC[p.name] = true
			}
			if p.stage != "" && !d.has(p.stage) {
				return v.error(fmt.Sprintf("properties[%d].stage", i), field+" has no "+p.stage+" bounds, so this check would not run at that depth")
			}
			if p.temporal {
				requiredBy = append(requiredBy, fmt.Sprintf("properties[%d].temporal", i))
			}
			for j, f := range facts.faults {
				if f.violates != p.name || len(f.tests) != 0 {
					continue
				}
				if f.stage != "" && !d.has(f.stage) {
					return v.error(fmt.Sprintf("faults[%d].stage", j), field+" has no "+f.stage+" bounds, so this check would not run at that depth")
				}
				if d.has("exhaustive") && SearchesFault(p.routing(), f.routing(), "exhaustive") {
					faultInTLC[f.name] = true
				}
				if (p.temporal || p.kind == "witness") && f.stage != "simulate" {
					requiredBy = append(requiredBy, fmt.Sprintf("faults[%d].violates", j))
				}
			}
		}
		if !d.has("exhaustive") && len(requiredBy) > 0 {
			return v.error(field+".exhaustive", "required by: "+strings.Join(requiredBy, ", "))
		}
		for _, stage := range searchStages {
			if !d.has(stage) {
				continue
			}
			if err := v.stage(d.get(stage), facts, name, stage, field+"."+stage); err != nil {
				return err
			}
		}
		if d.has("inductive") {
			if err := v.inductive(d.get("inductive"), facts, name, field+".inductive"); err != nil {
				return err
			}
		}
		if d.has("faults") {
			if err := v.faultModule(d.get("faults"), facts, name, field+".faults"); err != nil {
				return err
			}
		}
	}
	for i, p := range facts.props {
		if p.timeout != "" && !inTLC[p.name] {
			return v.error(fmt.Sprintf("properties[%d].timeout", i), "no depth that checks this property runs it in TLC")
		}
	}
	for j, f := range facts.faults {
		if f.timeout != "" && !faultInTLC[f.name] {
			return v.error(fmt.Sprintf("faults[%d].timeout", j), "no depth that checks this fault runs it in TLC")
		}
	}
	return nil
}

// faultModule checks decision 25's fault module: a Quint module that declares the witness
// FaultWitness(f) of each planted fault f that this depth checks, so one simulator call decides them.
// A fault of a Go property keeps its patch, since a Quint module cannot plant a change to Go code.
// A fault the module decides keeps its patch, which deep runs, so deep must check that fault's property.
func (v validator) faultModule(value any, facts modelFacts, depth, field string) error {
	module, err := v.fields(value, field, "main module", "samples steps")
	if err != nil {
		return err
	}
	for _, key := range []string{"samples", "steps"} {
		if module.has(key) && !positive(module.get(key)) {
			return v.error(field+"."+key, "expected a positive integer")
		}
	}
	var witnesses []string
	faultOf := map[string]string{}
	for j, f := range facts.faults {
		p := facts.props[slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates })].routing()
		if !p.ChecksAt(depth) || !FaultModuleDecides(p, f.routing()) {
			continue
		}
		if !p.ChecksAt("deep") {
			return v.error(fmt.Sprintf("faults[%d]", j), fmt.Sprintf("%s would decide fault %s, so its patch would run at no scheduled depth, since deep does not check its property %s", field, f.name, f.violates))
		}
		witness := FaultWitness(f.name)
		if other, ok := faultOf[witness]; ok {
			return v.error(field, fmt.Sprintf("faults %s and %s share the witness %s", other, f.name, witness))
		}
		faultOf[witness] = f.name
		witnesses = append(witnesses, witness)
	}
	if len(witnesses) == 0 {
		return v.error(field, "no planted fault that the simulate stage runs at this depth, so the module has nothing to catch")
	}
	entry := QuintEntry{Main: module.text("main"), Module: module.text("module"), ModuleField: "module"}
	defs, err := v.quintMain(entry, field, facts.dir)
	if err != nil {
		return err
	}
	var missing []string
	for _, witness := range witnesses {
		switch defs[witness] {
		case "":
			missing = append(missing, witness)
		case "temporal":
			return v.error(field+".module", witness+" is temporal, but a witness is a state observation")
		}
	}
	if len(missing) > 0 {
		return v.error(field+".module", entry.Module+" declares no witness "+strings.Join(missing, ", "))
	}
	return nil
}

func (v validator) depthSettings(d object, name, field string) error {
	if d.has("limit") {
		limit := duration(d.get("limit"))
		if limit <= 0 {
			return v.error(field+".limit", "expected a positive Go duration")
		}
		if name == "ci" && limit > 5*time.Minute {
			return v.error(field+".limit", "must be at most 5 minutes")
		}
	}
	if d.has("seeds") {
		seeds, err := v.array(d, "seeds", field+".seeds")
		if err != nil {
			return err
		}
		if len(seeds) == 0 {
			return v.error(field+".seeds", "expected a non-empty array")
		}
		for i, s := range seeds {
			key := fmt.Sprintf("%s.seeds[%d]", field, i)
			if !seedPattern.matches(s) {
				return v.error(key, "expected a nonnegative integer string")
			}
			if _, err := ParseSeed(s.(string)); err != nil {
				return v.error(key, "must fit in an unsigned 64-bit integer")
			}
		}
	}
	if d.has("cases") && !positive(d.get("cases")) {
		return v.error(field+".cases", "expected a positive integer")
	}
	return nil
}

func (v validator) stage(value any, facts modelFacts, depth, stage, field string) error {
	var bounds object
	var err error
	var ints []string
	if stage == "simulate" {
		required := "samples steps"
		if depth == "ci" {
			required = "seed " + required
		}
		bounds, err = v.fields(value, field, required, "main module trace_module timeout")
		if err != nil {
			return err
		}
		if depth == "ci" && !seedPattern.matches(bounds.get("seed")) {
			return v.error(field+".seed", "expected a nonnegative integer string")
		}
		if bounds.has("timeout") && duration(bounds.get("timeout")) <= 0 {
			return v.error(field+".timeout", "expected a positive Go duration")
		}
		ints = []string{"samples", "steps"}
	} else {
		bounds, err = v.fields(value, field, "workers heap", "main module temporal_module timeout timeouts")
		if err != nil {
			return err
		}
		if duration(tlcDefault(bounds)) <= 0 {
			return v.error(field+".timeout", "expected a positive Go duration")
		}
		if bounds.has("timeouts") {
			overrides, err := v.fields(bounds.get("timeouts"), field+".timeouts", "", strings.Join(tlcKinds, " "))
			if err != nil {
				return err
			}
			for _, kind := range overrides.keys {
				if duration(overrides.get(kind)) <= 0 {
					return v.error(field+".timeouts."+kind, "expected a positive Go duration")
				}
			}
		}
		if !heapPattern.matches(bounds.get("heap")) {
			return v.error(field+".heap", "expected a JVM heap size such as 2G")
		}
		ints = []string{"workers"}
	}
	for _, name := range ints {
		if !positive(bounds.get(name)) {
			return v.error(field+"."+name, "expected a positive integer")
		}
	}
	if bounds.has("main") {
		if _, err := v.path(bounds.get("main"), field+".main", facts.dir, "file"); err != nil {
			return err
		}
	}
	for _, key := range []string{"module", "trace_module", "temporal_module"} {
		if bounds.has(key) && !identPattern.matches(bounds.get(key)) {
			return v.error(field+"."+key, "expected a Quint module name")
		}
	}
	b := entryBounds(bounds)
	config := entryConfig(facts.config)
	// The stage reads an inductive hold where it searches the hold's faults, and simulation where
	// its witness run checks the hold again.
	inductiveReads := make(set)
	for _, j := range facts.inductiveFaults(depth, stage) {
		inductiveReads[facts.faults[j].violates] = true
	}
	witnessRun := stage == "simulate" && slices.ContainsFunc(facts.props, func(p property) bool {
		return p.kind == "witness" && p.routing().ChecksAt(depth) && p.routing().ChecksStage(stage)
	})
	reads := func(p property) bool {
		if p.stage == "inductive" {
			return witnessRun || inductiveReads[p.name]
		}
		return p.routing().ChecksStage(stage)
	}
	entries := []QuintEntry{b.Entry(config, stage, Property{Kind: "hold"})}
	if bounds.has("trace_module") {
		entries = append(entries, b.Entry(config, stage, Property{Kind: "witness"}))
	}
	if bounds.has("temporal_module") {
		entries = append(entries, b.Entry(config, stage, Property{Temporal: true}))
	}
	for _, entry := range entries {
		defs, err := v.quintMain(entry, field, facts.dir)
		if err != nil {
			return err
		}
		var missing, mismatched []string
		for _, p := range facts.props {
			prop := p.routing()
			if !prop.ChecksAt(depth) || !reads(p) || b.Entry(config, stage, prop).ModuleField != entry.ModuleField {
				continue
			}
			if defs[p.name] == "" {
				missing = append(missing, p.name)
			} else if (defs[p.name] == "temporal") != p.temporal {
				mismatched = append(mismatched, p.name)
			}
		}
		if len(missing) > 0 {
			slices.Sort(missing)
			return v.error(field+"."+entry.ModuleField, "missing definitions: "+strings.Join(missing, ", "))
		}
		if len(mismatched) > 0 {
			slices.Sort(mismatched)
			return v.error(field+"."+entry.ModuleField, mismatched[0]+" does not match its temporal flag")
		}
	}
	return nil
}

// inductive checks a depth's inductive bounds, and that the inductive module declares the
// invariant and each hold the stage decides at the depth.
func (v validator) inductive(value any, facts modelFacts, depth, field string) error {
	bounds, err := v.fields(value, field, "invariant", "main module timeout heap faults")
	if err != nil {
		return err
	}
	if !identPattern.matches(bounds.get("invariant")) {
		return v.error(field+".invariant", "expected a Quint definition name")
	}
	if bounds.has("timeout") && duration(bounds.get("timeout")) <= 0 {
		return v.error(field+".timeout", "expected a positive Go duration")
	}
	if bounds.has("heap") && !heapPattern.matches(bounds.get("heap")) {
		return v.error(field+".heap", "expected a JVM heap size such as "+DefaultInductiveHeap)
	}
	if _, ok := bounds.get("faults").(bool); bounds.has("faults") && !ok {
		return v.error(field+".faults", "expected a boolean")
	}
	if bounds.has("main") {
		if _, err := v.path(bounds.get("main"), field+".main", facts.dir, "file"); err != nil {
			return err
		}
	}
	if bounds.has("module") && !identPattern.matches(bounds.get("module")) {
		return v.error(field+".module", "expected a Quint module name")
	}
	entry := Inductive{Main: bounds.text("main"), Module: bounds.text("module")}.Entry(entryConfig(facts.config))
	defs, err := v.quintMain(entry, field, facts.dir)
	if err != nil {
		return err
	}
	invariant := bounds.text("invariant")
	if defs[invariant] == "temporal" {
		return v.error(field+".invariant", invariant+" is temporal, but an inductive invariant is a state predicate")
	}
	var missing []string
	if defs[invariant] == "" {
		missing = append(missing, invariant)
	}
	for _, p := range facts.props {
		if p.routing().ChecksAt(depth) && p.stage == "inductive" && defs[p.name] == "" {
			missing = append(missing, p.name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return v.error(field+"."+entry.ModuleField, "missing definitions: "+strings.Join(missing, ", "))
	}
	return nil
}

// inductiveFaults are the indices of the planted faults of the inductive holds checked at depth
// that the search stage stage searches.
func (facts modelFacts) inductiveFaults(depth, stage string) []int {
	var found []int
	for j, f := range facts.faults {
		p := facts.props[slices.IndexFunc(facts.props, func(p property) bool { return p.name == f.violates })].routing()
		if p.Stage == "inductive" && p.ChecksAt(depth) && SearchesFault(p, f.routing(), stage) {
			found = append(found, j)
		}
	}
	return found
}
