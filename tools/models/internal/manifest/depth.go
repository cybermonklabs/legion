package manifest

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var searchStages = []string{"simulate", "exhaustive"}

const SeedPattern = `[0-9]+|0[xX][0-9a-fA-F]+|0[bB][01]+|0[oO][0-7]+`

func IsSeed(s string) bool { return seedPattern.matches(s) }

func ParseSeed(seed string) (uint64, error) {
	base := 10
	if len(seed) > 2 && seed[0] == '0' && strings.ContainsRune("xXbBoO", rune(seed[1])) {
		base = 0
	}
	return strconv.ParseUint(seed, base, 64)
}

var tlcKinds = []string{"hold", "violate", "temporal", "witness", "fault", "transpile"}
var heapPattern = fullMatch(`[1-9][0-9]*[kKmMgG]`)

const DefaultTLCTimeout = "1800s"

type modelFacts struct {
	dir, kind string
	config    object
	fuzz      int
	props     []property
	faults    []fault
}

func (facts modelFacts) atDepth(name string, d object) modelFacts {
	bounds := d.obj("exhaustive")
	if name != "ci" || !bounds.has("properties") {
		return facts
	}
	depth := Depth{Exhaustive: &Search{Properties: texts(bounds, "properties")}}
	facts.props = slices.Clone(facts.props)
	for i, p := range facts.props {
		facts.props[i].stage = p.routing().AtDepth(name, depth).Stage
	}
	return facts
}

func (v validator) exhaustiveProperties(depths object, facts modelFacts) error {
	ci, deep := depths.obj("ci"), depths.obj("deep")
	bounds := ci.obj("exhaustive")
	if !bounds.has("properties") {
		return nil
	}
	field := "depths.ci.exhaustive.properties"
	items, err := v.array(bounds, "properties", field)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return v.error(field, "expected a non-empty array")
	}
	selected := make(set)
	for i, item := range items {
		entry := fmt.Sprintf("%s[%d]", field, i)
		if err := v.unique(item, selected, entry, identPattern); err != nil {
			return err
		}
		name := item.(string)
		if !slices.ContainsFunc(facts.props, func(p property) bool {
			prop := p.routing()
			return prop.Name == name && prop.ChecksAt("ci") && prop.ChecksStage("exhaustive")
		}) {
			return v.error(entry, name+" is not a CI-active Quint property that runs in exhaustive")
		}
	}
	for _, p := range facts.props {
		prop := p.routing()
		if !prop.ChecksAt("ci") || !prop.ChecksStage("exhaustive") || selected[p.name] {
			continue
		}
		if prop.Temporal || prop.Stage == "exhaustive" {
			return v.error(field, "cannot omit exhaustive obligation "+p.name)
		}
		if !ci.has("simulate") {
			return v.error(field, "omitted property "+p.name+" requires CI simulation")
		}
		if !prop.ChecksAt("deep") || !deep.has("exhaustive") {
			return v.error(field, "omitted property "+p.name+" requires DEEP exhaustive coverage")
		}
		for _, f := range facts.faults {
			if f.violates == p.name && !f.routing().InTest() && (f.stage == "exhaustive" || p.kind == "witness") {
				return v.error(field, "cannot omit "+p.name+": fault "+f.name+" requires exhaustive at CI")
			}
		}
	}
	return nil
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

func SameQuintEntry(main, module, otherMain, otherModule string) bool {
	return filepath.Clean(main) == filepath.Clean(otherMain) && module == otherModule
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
	if err := v.exhaustiveProperties(depths, facts); err != nil {
		return err
	}
	inTLC := make(set)
	faultInTLC := make(set)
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
		items, _ := d.get("legs").([]any)
		if d.obj("simulate").has("sharded_samples") && !slices.ContainsFunc(items, func(item any) bool {
			leg, _ := item.(object)
			return Part(leg.text("part")).sharded()
		}) {
			return v.error(field+".simulate.sharded_samples", "no part shards the samples")
		}
		if d.has("faults") && !d.has("simulate") {
			return v.error(field+".faults", "a fault module runs with the depth's simulate seed and bounds, and this depth has no simulate")
		}
		if !d.has("simulate") && !d.has("exhaustive") {
			return v.error(field, "a Quint depth needs simulate or exhaustive")
		}
		facts := facts.atDepth(name, d)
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
		required, optional := "samples steps", "main module trace_module timeout"
		if depth == "ci" {
			required, optional = "seed "+required, optional+" sharded_samples"
		}
		bounds, err = v.fields(value, field, required, optional)
		if err != nil {
			return err
		}
		if bounds.has("timeout") && duration(bounds.get("timeout")) <= 0 {
			return v.error(field+".timeout", "expected a positive Go duration")
		}
		if depth == "ci" && !seedPattern.matches(bounds.get("seed")) {
			return v.error(field+".seed", "expected a nonnegative integer string")
		}
		ints = []string{"samples", "steps"}
		if bounds.has("sharded_samples") {
			ints = append(ints, "sharded_samples")
		}
	} else {
		optional := "main module temporal_module timeout timeouts view"
		if depth == "ci" {
			optional += " properties"
		}
		bounds, err = v.fields(value, field, "workers heap", optional)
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
		if bounds.has("view") {
			if !identPattern.matches(bounds.get("view")) {
				return v.error(field+".view", "expected a Quint definition name")
			}
			for i, p := range facts.props {
				if p.temporal && p.routing().ChecksAt(depth) && p.routing().ChecksStage(stage) {
					return v.error(field+".view", fmt.Sprintf("properties[%d] (%s) is temporal, and a view applies only to the stage's invariant runs", i, p.name))
				}
			}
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
		if view := bounds.text("view"); view != "" && entry.ModuleField == "module" {
			switch defs[view] {
			case "":
				return v.error(field+".view", entry.Module+" declares no "+view)
			case "temporal":
				return v.error(field+".view", view+" is temporal, but TLC reads a view as a function of one state")
			}
		}
	}
	return nil
}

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
