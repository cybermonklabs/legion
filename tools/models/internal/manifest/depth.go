package manifest

import (
	"cmp"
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

// DefaultSimulateTimeout bounds each simulation command of a depth whose simulate stage names no
// timeout.
const DefaultSimulateTimeout = 10 * time.Minute

// deepMinutes caps a deep run that cannot run in build Jobs: a Lean model's, and a Quint model's
// that runs a family, which run in the CI deep leg.
const deepMinutes = 350

// JobSetup is a build Job's allowance for what comes before its checks: the Job's start, the
// packages, the commit, Go and the command's build (buildjob).
const JobSetup = 1800 * time.Second

// JobLimit is the longest a build Job may run: the largest activeDeadlineSeconds the build classes
// admit.
const JobLimit = 86400 * time.Second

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

// tlcRun is one exhaustive run, with the bound it names for itself, if any: a TLC run, or an
// Apalache check, which always names its bound. A run of the `transpile` kind is not a check but
// the one `quint compile --target=tlaplus` of an entry, which the TLC checks of that entry share.
type tlcRun struct {
	kind, timeout string
	// apalache marks an Apalache check, which check names; it runs whole or not at all.
	apalache bool
	check    string
}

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
	// One transpile for each entry, initializer and step that the unpatched TLC checks read, and
	// one for each TLC fault, which patches a tree of its own. An Apalache check transpiles nothing.
	var entries, holds []QuintEntry
	transpiles := 0
	// The selector pairs each fault's patched tree transpiles for its TLC checks.
	patched := map[string][]QuintEntry{}
	reads := func(p property) {
		e := d.Exhaustive.Entry(cfg, "exhaustive", p.routing())
		if !slices.ContainsFunc(entries, e.Same) {
			entries = append(entries, e)
		}
	}
	for _, p := range props {
		if !p.routing().ChecksStage("exhaustive") {
			continue
		}
		decided := SimulationBacked(cfg, d, stages, p.routing()) && p.stage == "" && !p.temporal
		bounded := p.call.Bounded()
		switch {
		case bounded:
			runs = append(runs, tlcRun{kind: p.kind, timeout: p.timeout, apalache: true, check: p.name})
		case p.temporal:
			runs = append(runs, tlcRun{kind: "temporal", timeout: p.timeout})
			reads(p)
		case p.induction != nil:
			// A hold with induction runs no TLC search of its own: its proofs, each an Apalache
			// check counted where the loop reaches it, give its row (runner/search.go, induction).
		case p.kind == "hold":
			// The non-temporal holds of one selector group share one run at their kind's bound, and
			// the reruns after its combined violation share what that run left of it
			// (runner/search_batch.go).
			if e := d.Exhaustive.Entry(cfg, "exhaustive", p.routing()); !slices.ContainsFunc(holds, e.Same) {
				holds = append(holds, e)
				runs = append(runs, tlcRun{kind: "hold"})
				reads(p)
			}
		case !decided:
			runs = append(runs, tlcRun{kind: p.kind, timeout: p.timeout})
			reads(p)
		}
		for _, f := range faults {
			if f.violates != p.name || f.stage == "simulate" || decided && f.stage != "exhaustive" && p.kind != "witness" {
				continue
			}
			if bounded {
				// A fault of an Apalache check runs at its own timeout, else its property's.
				runs = append(runs, tlcRun{kind: "fault", timeout: cmp.Or(f.timeout, p.timeout), apalache: true, check: p.name + " under fault " + f.name})
				continue
			}
			runs = append(runs, tlcRun{kind: "fault", timeout: f.timeout})
			transpiles++
			patched[f.name] = append(patched[f.name], d.Exhaustive.Entry(cfg, "exhaustive", p.routing()))
		}
	}
	// A fault's additional exhaustive observations run in its patched tree, each at the fault's
	// bound, an Apalache one at the fault's timeout or else its property's, and each selector pair
	// that tree has not transpiled yet adds a transpile (runner/search.go, observation).
	for _, f := range faults {
		i := slices.IndexFunc(props, func(p property) bool { return p.name == f.violates })
		if i < 0 || len(f.checks) == 0 {
			continue
		}
		if stage := cmp.Or(f.stage, props[i].stage); stage != "" && !slices.Contains(stages, stage) {
			continue
		}
		for _, c := range f.checks {
			j := slices.IndexFunc(props, func(p property) bool { return p.name == c.Property })
			if c.Stage != "exhaustive" || j < 0 || !props[j].routing().ChecksStage("exhaustive") {
				continue // The runner reports such an observation NORESULT, running nothing.
			}
			o := props[j]
			if o.call.Bounded() {
				runs = append(runs, tlcRun{kind: "fault", timeout: cmp.Or(f.timeout, o.timeout), apalache: true, check: o.name + " under fault " + f.name})
				continue
			}
			runs = append(runs, tlcRun{kind: "fault", timeout: f.timeout})
			if e := d.Exhaustive.Entry(cfg, "exhaustive", o.routing()); !slices.ContainsFunc(patched[f.name], e.Same) {
				patched[f.name] = append(patched[f.name], e)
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
	return runsBudget(depth, tlcRuns(config, depth, props, faults, stages))
}

// runsBudget sums the bounds of runs, each at its own timeout where it names one and at its kind's
// bound otherwise.
func runsBudget(depth object, runs []tlcRun) *big.Int {
	bounds, total := depth.obj("exhaustive"), new(big.Int)
	for _, run := range runs {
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
		props := array(model, "properties", rawProperty)
		props = slices.DeleteFunc(props, func(p property) bool { return !p.routing().ChecksAt(depth) })
		return tlcBudget(model.obj("quint"), model.obj("depths").obj(depth), props, array(model, "faults", rawFault), []string{"exhaustive"})
	}
	return new(big.Int)
}

// budget holds the deep depth's checks to the Jobs that run them. A Quint model's exhaustive stage
// runs one build Job per row (Row), so each row's own bound, with the Job's setup, must fit in one
// Job, or the row must continue: TLC checks resume from checkpoints, and other checks fit whole
// in one Job each. A Lean model's deep run, and a Quint model's that runs a family, run in the CI
// deep leg, whose 350-minute cap binds their sum.
// A depth in legs counts as it does without them: the stages that decide a property share a leg
// (legs.go), so the leg that runs exhaustive runs every TLC check of the depth.
func (v validator) budget(depth object, facts *modelFacts) error {
	if facts.kind == "lean" {
		return v.withinBudget("depths.deep", new(big.Int).Mul(big.NewInt(int64(facts.deepFuzz)), big.NewInt(int64(duration(depth.get("fuzz"))))))
	}
	props := slices.DeleteFunc(slices.Clone(facts.props), func(p property) bool { return !p.routing().ChecksAt("deep") })
	if facts.familyTimeout.Sign() > 0 && slices.ContainsFunc(props, func(p property) bool {
		return p.routing().ChecksStage("exhaustive") && p.kind == "hold" && !p.temporal && p.call == (Invocation{})
	}) {
		total := tlcBudget(facts.config, depth, props, facts.faults, searchStages)
		return v.withinBudget("depths.deep", total.Add(total, &facts.familyTimeout))
	}
	for _, r := range rows(facts.config, depth, props, facts.faults) {
		need := new(big.Int).Add(r.Bound, big.NewInt(int64(JobSetup)))
		if need.Cmp(big.NewInt(int64(JobLimit))) <= 0 || r.Continues {
			continue
		}
		return v.error("depths.deep", fmt.Sprintf("row %s needs %ss, with the %ds Job setup %ss, past the %ds a build Job may run, and it cannot continue in another Job: %s",
			r.Name, seconds(r.Bound), int64(JobSetup/time.Second), seconds(need), int64(JobLimit/time.Second), r.stays))
	}
	return nil
}

// seconds renders a sum of nanoseconds as seconds, with as many decimals as it needs.
func seconds(total *big.Int) string {
	whole, ns := new(big.Int), new(big.Int)
	whole.QuoRem(total, big.NewInt(int64(time.Second)), ns)
	s := whole.String()
	if ns.Sign() != 0 {
		s += strings.TrimRight(fmt.Sprintf(".%09d", ns.Int64()), "0")
	}
	return s
}

func (v validator) withinBudget(field string, total *big.Int) error {
	if total.Cmp(big.NewInt(int64(deepMinutes*time.Minute))) <= 0 {
		return nil
	}
	return v.error(field, fmt.Sprintf("check bounds total %ss, exceeding the %d-minute job limit (%ds)", seconds(total), deepMinutes, deepMinutes*60))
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
	inTLC := make(set) // The properties a depth that checks them runs in TLC.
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
			optional += " simulate exhaustive"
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
				if f.violates != p.name {
					continue
				}
				if f.stage != "" && !d.has(f.stage) {
					return v.error(fmt.Sprintf("faults[%d].stage", j), field+" has no "+f.stage+" bounds, so this check would not run at that depth")
				}
				if (p.temporal || p.kind == "witness") && f.stage != "simulate" {
					requiredBy = append(requiredBy, fmt.Sprintf("faults[%d].violates", j))
				}
				// The fault's observations run wherever the fault runs, each in the stage it names.
				for k, c := range f.checks {
					at := fmt.Sprintf("faults[%d].checks[%d]", j, k)
					if !slices.ContainsFunc(facts.props, func(o property) bool { return o.name == c.Property && o.routing().ChecksAt(name) }) {
						return v.error(at+".property", fmt.Sprintf("fault %s runs at %s, which does not check %s", f.name, name, c.Property))
					}
					if !d.has(c.Stage) {
						return v.error(at+".stage", fmt.Sprintf("fault %s's observation of %s runs at %s, which has no %s bounds", f.name, c.Property, name, c.Stage))
					}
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
		if f.timeout != "" && !inTLC[f.violates] {
			return v.error(fmt.Sprintf("faults[%d].timeout", j), "no depth that checks this fault runs it in TLC")
		}
	}
	for i, p := range facts.props {
		if p.induction != nil && !inTLC[p.name] {
			return v.error(fmt.Sprintf("properties[%d].induction", i), "no depth that checks this property runs it in TLC, so its induction proofs replace no search")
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
		if !p.ChecksAt(depth) || !SimulatesFault(p, Fault{Name: f.name, Violates: f.violates, Stage: f.stage}) {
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
			if !prop.ChecksAt(depth) || !prop.ChecksStage(stage) || p.call != (Invocation{}) || b.Entry(config, stage, prop).ModuleField != entry.ModuleField {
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
	for i, p := range facts.props {
		if p.call == (Invocation{}) || !p.routing().ChecksAt(depth) || !p.routing().ChecksStage(stage) {
			continue
		}
		if err := v.callEntry(fmt.Sprintf("properties[%d]", i), p, b.Entry(config, stage, p.routing()), config, facts.dir); err != nil {
			return err
		}
	}
	if stage == "exhaustive" {
		if err := v.inductionEntries(facts, depth, b, config); err != nil {
			return err
		}
		return v.groupHeaps(facts, depth, b, config)
	}
	return nil
}

// groupHeaps holds each selector group of the non-temporal holds that TLC checks at depth to one
// heap: the group shares one TLC run, so its holds name the same heap, or none does.
func (v validator) groupHeaps(facts modelFacts, depth string, b Search, config Quint) error {
	var groups []QuintEntry
	var first []property
	for i, p := range facts.props {
		prop := p.routing()
		if !prop.ChecksAt(depth) || !prop.ChecksStage("exhaustive") || p.kind != "hold" || p.temporal || p.call.Bounded() {
			continue
		}
		e := b.Entry(config, "exhaustive", prop)
		j := slices.IndexFunc(groups, e.Same)
		if j < 0 {
			groups, first = append(groups, e), append(first, p)
			continue
		}
		if other := first[j]; other.heap != p.heap {
			return v.error(fmt.Sprintf("properties[%d].heap", i), fmt.Sprintf("the holds of one selector group share one TLC run at %s, so they name one heap or none: %s names %s, %s names %s",
				depth, other.name, cmp.Or(other.heap, "none"), p.name, cmp.Or(p.heap, "none")))
		}
	}
	return nil
}

// inductionEntries holds each hold's induction at depth to the hold's own instance: at a depth that
// checks the hold in exhaustive, the depth checks each proof, each proof reads the hold's main file
// and module, the init proof starts from the hold's initializer, the step proofs start from one
// initializer, which the implication starts from too, and no two step proofs take one step action.
func (v validator) inductionEntries(facts modelFacts, depth string, b Search, config Quint) error {
	for i, p := range facts.props {
		if p.induction == nil || !p.routing().ChecksAt(depth) || !p.routing().ChecksStage("exhaustive") {
			continue
		}
		hold := b.Entry(config, "exhaustive", p.routing())
		var start, first string      // The first step proof's initializer, and its name.
		steps := map[string]string{} // The step proof that takes each step action.
		for _, part := range inductionParts(p.induction) {
			field := fmt.Sprintf("properties[%d].induction%s", i, part.field)
			o := facts.props[slices.IndexFunc(facts.props, func(o property) bool { return o.name == part.name })]
			if !o.routing().ChecksAt(depth) {
				return v.error(field, fmt.Sprintf("%s checks %s in exhaustive but not its proof %s", depth, p.name, o.name))
			}
			e := b.Entry(config, "exhaustive", o.routing())
			if !SameQuintEntry(e.Main, e.Module, hold.Main, hold.Module) {
				return v.error(field, fmt.Sprintf("%s reads %s module %s at %s, but %s reads %s module %s: a proof is of the hold's own instance",
					o.name, e.Main, e.Module, depth, p.name, hold.Main, hold.Module))
			}
			switch part.role {
			case "init":
				if e.Init != hold.Init {
					return v.error(field, fmt.Sprintf("the init proof %s starts from %s at %s, but %s starts from %s", o.name, e.Init, depth, p.name, hold.Init))
				}
			case "step":
				if first == "" {
					start, first = e.Init, o.name
				} else if e.Init != start {
					return v.error(field, fmt.Sprintf("the step proofs %s and %s start from %s and %s at %s: the steps preserve one invariant from one initializer",
						first, o.name, start, e.Init, depth))
				}
				if other, ok := steps[e.Step]; ok {
					return v.error(field, fmt.Sprintf("the step proofs %s and %s both take the step %s at %s", other, o.name, e.Step, depth))
				}
				steps[e.Step] = o.name
			case "implies":
				if e.Init != start {
					return v.error(field, fmt.Sprintf("the implication %s starts from %s at %s, but the step proofs start from %s", o.name, e.Init, depth, start))
				}
			}
		}
	}
	return nil
}

// callEntry checks a property with a Quint call of its own in the entry that a depth's exhaustive
// stage gives it, as the runner runs it there: the entry declares the property, with its temporal
// flag, and the initializer and step the call names as actions.
func (v validator) callEntry(field string, p property, entry QuintEntry, config Quint, dir string) error {
	// The call names the module where it names one; otherwise the stage's module is read in the
	// call's file, and quint.module is what would change it.
	entry.ModuleField = "module"
	defs, err := v.quintMain(entry, field+".quint", dir)
	if err != nil {
		return err
	}
	where := filepath.Base(entry.Main) + " module " + entry.Module
	if main := (Search{}).Entry(config, "", Property{}); SameQuintEntry(entry.Main, entry.Module, main.Main, main.Module) {
		where = "the main module"
	}
	if declared(defs, p.name) == "" {
		return v.error(field+".name", "no such definition in "+where)
	}
	if temporal := defs[p.name] == "temporal"; temporal != p.temporal {
		if temporal {
			return v.error(field+".temporal", "must be true for a temporal declaration")
		}
		return v.error(field+".temporal", "must not be true for a non-temporal declaration")
	}
	if p.call.Init != "" && defs[p.call.Init] != "action" {
		return v.error(field+".quint.init", "expected an action of "+where)
	}
	if p.call.Step != "" && defs[p.call.Step] != "action" {
		return v.error(field+".quint.step", "expected an action of "+where)
	}
	return nil
}
