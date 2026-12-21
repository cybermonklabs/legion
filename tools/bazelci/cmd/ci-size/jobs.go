package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/syntax"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
	actionlint "github.com/sjawhar/legion/tools/bazelci/internal/actionlintexpr"
)

// R5's count: for each event of ci.yaml's on:, the jobs of ci.yaml and of the workflows it calls
// whose condition can be true on that event, each matrix leg at its largest count, and on a
// dispatch the largest over the combinations of inputs it can carry and of its ref. A computed
// matrix counts at the count that ci.yaml's workflow-level CI_LARGEST_LEGS declares for its job;
// CI_EXEMPT_RIG_JOB names the one job whose legs do not count on a group-route run or the daily
// run.

// statusFunction says whether a condition runs a job whose needed job was skipped.
func statusFunction(raw string) bool {
	return strings.Contains(raw, "always()") || strings.Contains(raw, "failure()") || strings.Contains(raw, "cancelled()")
}

type jobCounter struct {
	g        *ciruns.Graph
	declared map[string]any
	exempt   string
	refused  []string
}

type jobsLine struct {
	event      string
	n          int
	unresolved []string
}

// A dispatch's ref is main or a force-march/ ref, the train's: ci-route.sh refuses a dispatch of
// another ref that names neither a job nor two-builds-previous.
var dispatchRefs = []string{"refs/heads/main", "refs/heads/force-march/train"}

// dispatchCombos gives each combination of the dispatch's boolean and choice inputs, with each
// string input "" or some other text, on each of dispatchRefs.
func dispatchCombos(g *ciruns.Graph) []map[string]any {
	var combos []map[string]any
	for _, ref := range dispatchRefs {
		combos = append(combos, map[string]any{refKey: ref})
	}
	declared := ciruns.Map(ciruns.Map(ciruns.Map(g.Doc(ciYAML)["on"])["workflow_dispatch"])["inputs"])
	for _, name := range sortedMap(declared) {
		in := ciruns.Map(declared[name])
		var values []any
		switch ciruns.Str(in["type"]) {
		case "boolean":
			values = []any{true, false}
		case "choice":
			for _, o := range ciruns.List(in["options"]) {
				values = append(values, ciruns.Str(o))
			}
		case "", "string":
			values = []any{"", someString{}}
		}
		if len(values) == 0 || len(combos)*len(values) > 4096 {
			continue
		}
		var next []map[string]any
		for _, c := range combos {
			for _, v := range values {
				n := maps.Clone(c)
				n[strings.ToLower(name)] = v
				next = append(next, n)
			}
		}
		combos = next
	}
	return combos
}

// groupRoute says whether a run tests a group or is the daily run, where the named rig job's legs
// do not count: a merge group, the merge bot's staging push, the schedule, and a dispatch of a
// force-march/ ref that names neither a job nor two-builds-previous.
func groupRoute(event string, combo map[string]any) bool {
	switch event {
	case "merge_group", "push", "schedule":
		return true
	case "workflow_dispatch":
		ref, _ := combo[refKey].(string)
		job, jobKnown := combo["job"].(string)
		previous, previousKnown := combo["two-builds-previous"].(string)
		return strings.HasPrefix(ref, "refs/heads/force-march/") && jobKnown && job == "" && previousKnown && previous == ""
	}
	return false
}

// countJobs gives each event's line; each declaration of CI_LARGEST_LEGS or CI_EXEMPT_RIG_JOB that
// it refuses; and the reads of the named rig job and of continue-on-error.
func countJobs(g *ciruns.Graph) ([]jobsLine, []string, []traced) {
	c := &jobCounter{g: g}
	if !g.Tracked[ciYAML] {
		return nil, nil, nil
	}
	doc := g.Doc(ciYAML)
	wenv := ciruns.Map(doc["env"])
	if raw, ok := wenv["CI_LARGEST_LEGS"]; ok {
		if err := json.Unmarshal([]byte(ciruns.Str(raw)), &c.declared); err != nil {
			c.refused = append(c.refused, "ci.yaml's CI_LARGEST_LEGS is not a JSON object: "+err.Error())
		}
	}
	c.exempt = ciruns.Str(wenv["CI_EXEMPT_RIG_JOB"])
	c.checkLargest()
	var lines []jobsLine
	for _, event := range eventsOf(g) {
		combos := []map[string]any{{}}
		if event == "workflow_dispatch" {
			combos = dispatchCombos(g)
		}
		best := jobsLine{event: event, n: -1}
		for _, combo := range combos {
			n, unresolved := c.workflow(ciYAML, nil, event, combo, nil)
			if len(unresolved) > 0 {
				best.unresolved = dedupe(append(best.unresolved, unresolved...))
			}
			if n > best.n {
				best.n = n
			}
		}
		lines = append(lines, best)
	}
	c.checkExempt()
	return lines, c.refused, append(c.checkRig(), c.checkContinueOnError()...)
}

// workflow counts a workflow's jobs on an event; outer is the calling job's condition, which must
// be able to hold too.
func (c *jobCounter) workflow(file string, inputs map[string]string, event string, combo map[string]any, outer []actionlint.ExprNode) (int, []string) {
	doc := c.g.Doc(file)
	if inputs != nil {
		declared := ciruns.Map(ciruns.Map(ciruns.Map(doc["on"])["workflow_call"])["inputs"])
		full := map[string]string{}
		for k, v := range declared {
			full[strings.ToLower(k)] = bare(ciruns.Map(v)["default"])
		}
		for k, v := range inputs {
			full[k] = v
		}
		inputs = full
	}
	wenv := ciruns.Map(doc["env"])
	jobs := ciruns.Map(doc["jobs"])
	var unresolved []string
	runs := map[string]bool{}
	var can func(id string, stack map[string]bool) bool
	can = func(id string, stack map[string]bool) bool {
		if v, ok := runs[id]; ok {
			return v
		}
		job := ciruns.Map(jobs[id])
		if job == nil || stack[id] {
			return false
		}
		stack[id] = true
		sc := scope{inputs: inputs, envs: []map[string]any{ciruns.Map(job["env"]), wenv}}
		ok := true
		raw := "true"
		if v, has := job["if"]; has {
			raw = condition(v)
		}
		if n, _, err := sc.trace(raw); err == nil {
			r := eval(n, event, combo)
			ok = r.truth != 0
			// A matrix reference here is a calling leg's value that no file fixes: whether the job
			// runs can differ from leg to leg, which the declared count cannot say.
			if r.truth < 0 && readsMatrix(n) {
				unresolved = append(unresolved, id)
			}
		}
		for _, o := range outer {
			ok = ok && eval(o, event, combo).truth != 0
		}
		if ok && !statusFunction(raw) {
			for _, need := range needsOf(job) {
				if !can(need, stack) {
					ok = false
				}
			}
		}
		runs[id] = ok
		return ok
	}
	total := 0
	for _, id := range sortedMap(jobs) {
		job := ciruns.Map(jobs[id])
		if job == nil || !can(id, map[string]bool{}) {
			continue
		}
		called := ""
		if u := ciruns.Str(job["uses"]); strings.HasPrefix(u, "./.github/workflows/") {
			called = strings.SplitN(u[2:], "@", 2)[0]
		} else if file == ciYAML && id == c.exempt && groupRoute(event, combo) {
			continue
		}
		sc := scope{inputs: inputs, envs: []map[string]any{ciruns.Map(job["env"]), wenv}}
		values, fixed := matrixLegs(job, sc, event, combo)
		n, computed := len(values), false
		switch {
		case !fixed:
			n, computed = c.declaredLegs(id, event)
		case n == 0:
			// R5's count is an upper bound, and whether GitHub lists a job for a matrix with no
			// leg is not known: it counts as one leg whose values are unknown.
			n = 1
		}
		switch {
		case called == "":
			total += n
		case len(values) == 0:
			// No leg's values are known, so matrix.<key> stays a reference: a called job whose
			// condition reads it is unresolved.
			k, u := c.call(called, job, sc, event, combo, outer)
			unresolved = append(unresolved, u...)
			total += n * k
		default:
			// Each leg runs the called workflow with its own values as the inputs it passes.
			for _, leg := range values {
				lsc := sc
				// A value that JSON cannot hold (.inf, .nan) leaves matrix.<key> a reference.
				if b, err := json.Marshal(leg); err == nil {
					lsc.matrix = map[string]string{"*": "fromJSON('" + strings.ReplaceAll(string(b), "'", "''") + "')"}
				}
				k, u := c.call(called, job, lsc, event, combo, outer)
				unresolved = append(unresolved, u...)
				total += k
			}
		}
		if computed {
			unresolved = append(unresolved, id)
		}
	}
	return total, unresolved
}

// call counts the jobs of the workflow that job calls, with the inputs and the condition that job
// gives it in scope sc.
func (c *jobCounter) call(file string, job map[string]any, sc scope, event string, combo map[string]any, outer []actionlint.ExprNode) (int, []string) {
	passed := map[string]string{}
	for k, v := range ciruns.Map(job["with"]) {
		if n, _, err := sc.trace(bare(v)); err == nil {
			passed[strings.ToLower(k)] = exprString(n)
		}
	}
	cond := outer
	if v, has := job["if"]; has {
		if n, _, err := sc.trace(condition(v)); err == nil {
			cond = append(append([]actionlint.ExprNode(nil), outer...), n)
		}
	}
	return c.workflow(file, passed, event, combo, cond)
}

// readsMatrix says whether an expression reads the matrix context.
func readsMatrix(n actionlint.ExprNode) bool {
	found := false
	actionlint.VisitExprNode(n, func(node, _ actionlint.ExprNode, _ bool) {
		if v, ok := node.(*actionlint.VariableNode); ok && v.Name == "matrix" {
			found = true
		}
	})
	return found
}

func needsOf(job map[string]any) []string {
	switch n := job["needs"].(type) {
	case string:
		return []string{n}
	case []any:
		var out []string
		for _, x := range n {
			out = append(out, ciruns.Str(x))
		}
		return out
	}
	return nil
}

// matrixLegs gives the legs of a job's matrix on an event, each as its values. fixed is false
// where a position of the matrix is not a literal once its expressions are evaluated, or the
// matrix is not of the form GitHub expands; the count is then CI_LARGEST_LEGS's.
func matrixLegs(job map[string]any, sc scope, event string, combo map[string]any) (legs []map[string]any, fixed bool) {
	m := ciruns.Map(job["strategy"])["matrix"]
	if m == nil {
		return []map[string]any{{}}, true
	}
	v, ok := literal(m, sc, event, combo)
	axes, isMap := v.(map[string]any)
	// A ${{ still in the matrix is an expression that no pattern took, or the text of one that an
	// expression gave. Neither is a value the files fix, so a form the patterns miss fails safe.
	if !ok || !isMap || holdsExpr(v) {
		return nil, false
	}
	entries := func(key string) ([]map[string]any, bool) {
		v, has := axes[key]
		if !has {
			return nil, true
		}
		list, ok := v.([]any)
		if !ok {
			return nil, false
		}
		out := make([]map[string]any, len(list))
		for i, e := range list {
			if out[i], ok = e.(map[string]any); !ok {
				return nil, false
			}
		}
		return out, true
	}
	include, okInclude := entries("include")
	exclude, okExclude := entries("exclude")
	if !okInclude || !okExclude {
		return nil, false
	}
	combos := []map[string]any{{}}
	axisKeys := 0
	for _, key := range sortedMap(axes) {
		if key == "include" || key == "exclude" {
			continue
		}
		axisKeys++
		list, isList := axes[key].([]any)
		if !isList {
			list = []any{axes[key]}
		}
		var next []map[string]any
		for _, base := range combos {
			for _, x := range list {
				n := map[string]any{key: x}
				for k, y := range base {
					n[k] = y
				}
				next = append(next, n)
			}
		}
		combos = next
	}
	if axisKeys == 0 {
		combos = nil
	}
	matches := func(entry, combo map[string]any) bool {
		for k, v := range entry {
			if have, ok := combo[k]; ok && fmt.Sprint(have) != fmt.Sprint(v) {
				return false
			}
		}
		return true
	}
	var kept []map[string]any
	for _, combo := range combos {
		out := false
		for _, e := range exclude {
			if matches(e, combo) {
				out = true
			}
		}
		if !out {
			kept = append(kept, combo)
		}
	}
	// An include entry adds its values to each leg whose axis values it leaves as they are, and
	// is a leg of its own where it adds to none; a later entry matches the axis values alone.
	for _, combo := range kept {
		legs = append(legs, maps.Clone(combo))
	}
	for _, entry := range include {
		extends := false
		for i, combo := range kept {
			if matches(entry, combo) {
				extends = true
				maps.Copy(legs[i], entry)
			}
		}
		if !extends {
			legs = append(legs, entry)
		}
	}
	return legs, true
}

// literal is a matrix value with each expression in it evaluated for the event and the dispatch
// inputs, as a condition is: a whole ${{ }} gives its value, and a string with ${{ }} inside gives
// the text it makes. ok is false where an expression's value is not known. A value that an
// expression gives is not read for expressions again, as GitHub does not.
func literal(v any, sc scope, event string, combo map[string]any) (any, bool) {
	value := func(src string) (any, bool) {
		n, _, err := sc.trace(src)
		if err != nil {
			return nil, false
		}
		r := eval(n, event, combo)
		return r.v, r.known
	}
	switch x := v.(type) {
	case string:
		if !strings.Contains(x, "${{") {
			return x, true
		}
		if m := wholeExpr.FindStringSubmatch(x); m != nil && !strings.Contains(m[1], "}}") {
			return value(m[1])
		}
		ok := true
		text := someExpr.ReplaceAllStringFunc(x, func(e string) string {
			v, known := value(someExpr.FindStringSubmatch(e)[1])
			ok = ok && known
			return str(v)
		})
		return text, ok
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			var ok bool
			if out[i], ok = literal(e, sc, event, combo); !ok {
				return nil, false
			}
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			var ok bool
			if out[k], ok = literal(e, sc, event, combo); !ok {
				return nil, false
			}
		}
		return out, true
	}
	return v, true
}

// declaredLegs is a computed matrix's declared largest count on an event.
func (c *jobCounter) declaredLegs(id, event string) (int, bool) {
	d, ok := c.declared[id]
	if !ok {
		return 0, true
	}
	switch x := d.(type) {
	case float64:
		if !wholeLegs(x) {
			c.refused = dedupe(append(c.refused, fmt.Sprintf("CI_LARGEST_LEGS gives %s %v legs, which is no whole count of at least 1", id, x)))
		}
		return int(x), false
	case map[string]any:
		if v, ok := x[event].(float64); ok {
			if !wholeLegs(v) {
				c.refused = dedupe(append(c.refused, fmt.Sprintf("CI_LARGEST_LEGS gives %s %v legs on %s, which is no whole count of at least 1", id, v, event)))
			}
			return int(v), false
		}
		c.refused = dedupe(append(c.refused, fmt.Sprintf("CI_LARGEST_LEGS gives %s no count for %s, an event on which it can run", id, event)))
		return 0, false
	}
	c.refused = dedupe(append(c.refused, fmt.Sprintf("CI_LARGEST_LEGS's value for %s is neither an integer nor an object of event to integer", id)))
	return 0, false
}

func wholeLegs(v float64) bool {
	return v >= 1 && v == math.Trunc(v)
}

var largestArg = map[string]bool{`"$CI_LARGEST_LEGS"`: true, `"${CI_LARGEST_LEGS}"`: true}

// largestWords gives each --largest argument of a step's run text, as the text writes it.
func largestWords(run string) []string {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(ghHole(run)), "")
	if err != nil {
		return nil
	}
	src := ghHole(run)
	var out []string
	syntax.Walk(file, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		for i, w := range call.Args {
			text := src[w.Pos().Offset():w.End().Offset()]
			switch {
			case text == "--largest" && i+1 < len(call.Args):
				next := call.Args[i+1]
				out = append(out, src[next.Pos().Offset():next.End().Offset()])
			case strings.HasPrefix(text, "--largest="):
				out = append(out, strings.TrimPrefix(text, "--largest="))
			}
		}
		return true
	})
	return out
}

func ghHole(t string) string {
	return someExpr.ReplaceAllString(t, ciruns.Hole)
}

// checkLargest refuses a job-level or step-level CI_LARGEST_LEGS, any --largest argument but
// "$CI_LARGEST_LEGS", and, where ci.yaml declares it, a planning step that writes a computed
// matrix without it.
func (c *jobCounter) checkLargest() {
	files := []string{ciYAML}
	for _, f := range c.g.Workflows {
		if f != ciYAML {
			files = append(files, f)
		}
	}
	planning := map[string]bool{}
	doc := c.g.Doc(ciYAML)
	jobs := ciruns.Map(doc["jobs"])
	if c.declared != nil {
		for _, id := range sortedMap(jobs) {
			job := ciruns.Map(jobs[id])
			for _, e := range matrixScope(job) {
				n, err := parseExpr(e)
				if err != nil {
					continue
				}
				actionlint.VisitExprNode(n, func(node, _ actionlint.ExprNode, entering bool) {
					root, props, ok := chain(node)
					if entering && ok && root == "needs" && len(props) == 3 && props[1] == "outputs" {
						out := ciruns.Str(ciruns.Map(ciruns.Map(jobs[props[0]])["outputs"])[props[2]])
						if m := wholeExpr.FindStringSubmatch(out); m != nil {
							if on, err := parseExpr(m[1]); err == nil {
								if r, p, ok := chain(on); ok && r == "steps" && len(p) >= 2 {
									planning[props[0]+"\x00"+p[0]] = true
								}
							}
						}
					}
				})
			}
		}
	}
	for _, file := range files {
		if file != ciYAML && !strings.Contains(c.g.Text(ciYAML), file[len(".github/workflows/"):]) {
			continue
		}
		fjobs := ciruns.Map(c.g.Doc(file)["jobs"])
		for _, id := range sortedMap(fjobs) {
			job := ciruns.Map(fjobs[id])
			if _, set := ciruns.Map(job["env"])["CI_LARGEST_LEGS"]; set {
				c.refused = append(c.refused, fmt.Sprintf("%s:%s sets CI_LARGEST_LEGS in its job env:; only ci.yaml's workflow-level env: declares it", file, id))
			}
			for i, s := range ciruns.List(job["steps"]) {
				step := ciruns.Map(s)
				place := fmt.Sprintf("%s:%s step %d", file, id, i+1)
				if _, set := ciruns.Map(step["env"])["CI_LARGEST_LEGS"]; set {
					c.refused = append(c.refused, place+" sets CI_LARGEST_LEGS in its step env:; only ci.yaml's workflow-level env: declares it")
				}
				run := ciruns.Str(step["run"])
				words := largestWords(run)
				for _, w := range words {
					if !largestArg[w] {
						c.refused = append(c.refused, fmt.Sprintf("%s passes --largest %s; only \"$CI_LARGEST_LEGS\" may give the planning job's writer its largest leg count", place, w))
					}
				}
				if file == ciYAML && planning[id+"\x00"+ciruns.Str(step["id"])] && len(words) == 0 {
					c.refused = append(c.refused, fmt.Sprintf("%s writes a computed matrix without --largest \"$CI_LARGEST_LEGS\", so its writer could exceed the declared largest leg count", place))
				}
			}
		}
	}
}

// checkExempt refuses a CI_EXEMPT_RIG_JOB that names more than one job or no job of ci.yaml, a job
// with a name: key, a job whose legs lack a timeout of at most 23 minutes, and a job with no needs
// on a job that counts.
func (c *jobCounter) checkExempt() {
	if c.exempt == "" {
		return
	}
	if names := strings.FieldsFunc(c.exempt, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }); len(names) > 1 {
		c.refused = append(c.refused, fmt.Sprintf("CI_EXEMPT_RIG_JOB names %d jobs (%s); at most one job is exempt", len(names), strings.Join(names, " ")))
		return
	}
	jobs := ciruns.Map(c.g.Doc(ciYAML)["jobs"])
	job := ciruns.Map(jobs[c.exempt])
	switch {
	case job == nil:
		c.refused = append(c.refused, "CI_EXEMPT_RIG_JOB names "+c.exempt+", which is no job of ci.yaml")
		return
	case job["name"] != nil:
		c.refused = append(c.refused, "CI_EXEMPT_RIG_JOB names "+c.exempt+", which has a name: key: the jobs API reports a job by its name")
	}
	if t, ok := job["timeout-minutes"].(int); !ok || t > 23 {
		c.refused = append(c.refused, "CI_EXEMPT_RIG_JOB names "+c.exempt+", whose legs lack a timeout-minutes of at most 23")
	}
	counted := false
	for _, need := range needsOf(job) {
		if need != c.exempt && jobs[need] != nil {
			counted = true
		}
	}
	if !counted {
		c.refused = append(c.refused, "CI_EXEMPT_RIG_JOB names "+c.exempt+", which needs no job that counts")
	}
}

// rigImageJobs are the jobs that the named rig job needs, but the gate and the planning job: the
// jobs that build what its legs fetch.
func rigImageJobs(jobs map[string]any, exempt string) map[string]bool {
	out := map[string]bool{}
	for _, need := range needsOf(ciruns.Map(jobs[exempt])) {
		if need != "gate" && need != "targets" && need != exempt && jobs[need] != nil {
			out[need] = true
		}
	}
	return out
}

// checkRig reads the job that CI_EXEMPT_RIG_JOB names and its image jobs: the named job holds one
// literal leg for each rig; each Bazel command of its steps runs its own leg's rig; and the
// condition of each of them reads no job output but the rig class's reach output, is false on
// pull_request and on a dispatch that names another job, and can be true on schedule and on a
// group-route run.
func (c *jobCounter) checkRig() []traced {
	doc := c.g.Doc(ciYAML)
	jobs := ciruns.Map(doc["jobs"])
	job := ciruns.Map(jobs[c.exempt])
	if job == nil {
		return nil
	}
	var out []traced
	where := "ci.yaml:" + c.exempt
	matrix := ciruns.Map(job["strategy"])["matrix"]
	if holdsExpr(matrix) {
		out = append(out, traced{"FAIL", where, compactJSON(matrix), "the named rig job's matrix holds an expression: it holds one literal leg for each rig, and no leg that the planning job computes"})
	}
	var axes []string
	for _, k := range sortedMap(ciruns.Map(matrix)) {
		if k != "include" && k != "exclude" {
			axes = append(axes, k)
		}
	}
	for i, s := range ciruns.List(job["steps"]) {
		step := ciruns.Map(s)
		if run := ciruns.Str(step["run"]); run != "" {
			for _, f := range rigRun(run, axes) {
				out = append(out, traced{"FAIL", where + "/" + stepName(step, i), f.word, f.reason})
			}
		}
	}
	rig := rigImageJobs(jobs, c.exempt)
	rig[c.exempt] = true
	for _, id := range sortedMap(rig) {
		out = append(out, c.rigCondition(jobs, id, ciruns.Map(doc["env"]))...)
	}
	return out
}

// rigCondition reads the condition of a rig job of ci.yaml.
func (c *jobCounter) rigCondition(jobs map[string]any, id string, wenv map[string]any) []traced {
	job := ciruns.Map(jobs[id])
	raw := "true"
	if v, has := job["if"]; has {
		raw = condition(v)
	}
	sc := scope{envs: []map[string]any{ciruns.Map(job["env"]), wenv}}
	n, _, err := sc.trace(raw)
	if err != nil {
		// --conditions prints the condition that does not parse as a FAIL.
		return nil
	}
	var out []traced
	fail := func(reason string) {
		out = append(out, traced{"FAIL", "ci.yaml:" + id, exprString(n), reason})
	}
	reach := "reach-" + strings.ToLower(c.exempt)
	var reads []string
	actionlint.VisitExprNode(n, func(node, _ actionlint.ExprNode, entering bool) {
		root, props, ok := chain(node)
		if entering && ok && root == "needs" && len(props) == 3 && props[1] == "outputs" && (props[0] != "targets" || props[2] != reach) {
			reads = append(reads, "needs."+strings.Join(props, "."))
		}
	})
	for _, r := range dedupe(reads) {
		fail("a rig job's condition reads " + r + ": it reads no job output but needs.targets.outputs." + reach)
	}
	if eval(n, "pull_request", nil).truth != 0 {
		fail("a rig job's condition can be true on pull_request")
	}
	if other := c.namedOther(n, jobs); other != "" {
		fail("a rig job's condition can be true on a dispatch that names " + other)
	}
	if eval(n, "schedule", nil).truth == 0 {
		fail("a rig job's condition is false on schedule")
	}
	noJob := map[string]any{refKey: dispatchRefs[1], "job": "", "two-builds-previous": ""}
	if eval(n, "merge_group", nil).truth == 0 && eval(n, "push", nil).truth == 0 && eval(n, "workflow_dispatch", noJob).truth == 0 {
		fail("a rig job's condition is false on every group-route run")
	}
	return out
}

// namedOther gives the first job of ci.yaml but the named rig job whose named-job dispatch, on
// either ref, can make n true.
func (c *jobCounter) namedOther(n actionlint.ExprNode, jobs map[string]any) string {
	for _, other := range sortedMap(jobs) {
		if other == c.exempt {
			continue
		}
		for _, ref := range dispatchRefs {
			if eval(n, "workflow_dispatch", map[string]any{refKey: ref, "job": other, "two-builds-previous": ""}).truth != 0 {
				return other
			}
		}
	}
	return ""
}

type rigFinding struct{ word, reason string }

var ghMark = regexp.MustCompile(`__GH([0-9]+)__`)

// rigShells are the programs whose first operand is a program of the tree, which the rig read does
// not follow.
var rigShells = map[string]bool{"bash": true, "sh": true, "zsh": true, "python": true, "python3": true, "node": true}

// rigRun reads a rig leg's run text: each target of a Bazel build, test, run or coverage names the
// leg's rig by its matrix value (${{ matrix.<axis> }}); a target that the text does not fix, and a
// program of the tree that the run starts, cannot be resolved. Any other command is setup.
func rigRun(run string, axes []string) []rigFinding {
	var exprs []string
	src := someExpr.ReplaceAllStringFunc(run, func(e string) string {
		exprs = append(exprs, someExpr.FindStringSubmatch(e)[1])
		return fmt.Sprintf("__GH%d__", len(exprs)-1)
	})
	restore := func(s string) string {
		return ghMark.ReplaceAllStringFunc(s, func(m string) string {
			i, _ := strconv.Atoi(ghMark.FindStringSubmatch(m)[1])
			return "${{ " + exprs[i] + " }}"
		})
	}
	namesRig := func(word string) bool {
		for _, m := range ghMark.FindAllStringSubmatch(word, -1) {
			i, _ := strconv.Atoi(m[1])
			for _, a := range axes {
				if strings.EqualFold(exprs[i], "matrix."+a) {
					return true
				}
			}
		}
		return false
	}
	rigValue := "a value of its matrix"
	if len(axes) > 0 {
		rigValue = "${{ matrix." + axes[0] + " }}"
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(src), "")
	if err != nil {
		return []rigFinding{{strings.Join(strings.Fields(run), " "), "a run that the read cannot parse"}}
	}
	var out []rigFinding
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		words := make([]string, len(call.Args))
		for i, w := range call.Args {
			words[i] = src[w.Pos().Offset():w.End().Offset()]
		}
		if cmd := words[0]; cmd != "bazel" && cmd != "bazelisk" {
			if !fixedWord(call.Args[0]) || strings.Contains(cmd, "/") || rigShells[cmd] {
				out = append(out, rigFinding{restore(cmd), "starts a program that the read does not follow"})
			}
			return true
		}
		sub := 1
		for sub < len(words) && strings.HasPrefix(words[sub], "-") {
			sub++
		}
		if sub == len(words) || words[sub] != "build" && words[sub] != "test" && words[sub] != "run" && words[sub] != "coverage" {
			return true
		}
		for i := sub + 1; i < len(words); i++ {
			w := words[i]
			switch {
			case w == "--":
				continue
			case strings.HasPrefix(w, "--target_pattern_file"):
				out = append(out, rigFinding{restore(w), "runs Bazel on targets that the read cannot resolve"})
				if !strings.Contains(w, "=") {
					i++
				}
				continue
			case strings.HasPrefix(w, "-"):
				continue
			case !fixedWord(call.Args[i]):
				out = append(out, rigFinding{restore(w), "runs Bazel on targets that the read cannot resolve"})
			case !namesRig(w):
				out = append(out, rigFinding{restore(w), "runs Bazel on a target outside this leg's rig: each target names " + rigValue})
			}
			if words[sub] == "run" {
				// The words after bazel run's target are its program's.
				break
			}
		}
		return true
	})
	return out
}

// fixedWord says whether a shell word's text is fixed: no expansion in it.
func fixedWord(w *syntax.Word) bool {
	fixed := true
	syntax.Walk(w, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ArithmExp, *syntax.ProcSubst, *syntax.ExtGlob:
			fixed = false
		}
		return fixed
	})
	return fixed
}

// compactJSON writes a YAML value as JSON, its text as written.
func compactJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// checkContinueOnError reads continue-on-error in the jobs that ci-ok needs and in the workflows
// they call. A job-level one fails, since ci-ok would read the job's failure as a success. A
// step's passes where a later step of its job fails the job on its outcome, prints as REVIEW
// where an advisorySteps entry names it, and fails otherwise. An entry whose job the read reached
// and that names no such step fails.
func (c *jobCounter) checkContinueOnError() []traced {
	ciOK := ciruns.Map(ciruns.Map(c.g.Doc(ciYAML)["jobs"])["ci-ok"])
	if ciOK == nil {
		return nil
	}
	var out []traced
	matched := map[int]bool{}
	reached := map[string]string{}
	var read func(file, place string, ids []string, seen map[string]bool)
	read = func(file, place string, ids []string, seen map[string]bool) {
		jobs := ciruns.Map(c.g.Doc(file)["jobs"])
		for _, id := range ids {
			job := ciruns.Map(jobs[id])
			if job == nil {
				continue
			}
			where := place + path.Base(file) + ":" + id
			if v := job["continue-on-error"]; setsContinueOnError(v) {
				out = append(out, traced{"FAIL", where, "continue-on-error: " + ciruns.Str(v), "ci-ok needs this job, and continue-on-error passes its failure"})
			}
			if u := ciruns.Str(job["uses"]); strings.HasPrefix(u, "./.github/workflows/") {
				called := strings.SplitN(u[2:], "@", 2)[0]
				if c.g.Tracked[called] && !seen[called] {
					read(called, where+">", sortedMap(ciruns.Map(c.g.Doc(called)["jobs"])), copySet(seen, called))
				}
				continue
			}
			reached[path.Base(file)+"\x00"+id] = where
			steps := ciruns.List(job["steps"])
			for i, s := range steps {
				step := ciruns.Map(s)
				v := step["continue-on-error"]
				if !setsContinueOnError(v) {
					continue
				}
				name := stepName(step, i)
				t := traced{place: where + "/" + name, text: "continue-on-error: " + ciruns.Str(v)}
				if reader := failingReader(steps[i+1:], i+1, ciruns.Str(step["id"])); reader != "" {
					t.tag, t.reason = "PASS", "the later step "+reader+" fails the job on its outcome"
				} else if k := advisoryEntry(path.Base(file), id, name); k >= 0 {
					matched[k] = true
					t.tag, t.reason = "REVIEW", "advisory: "+advisorySteps[k].reason
				} else {
					t.tag, t.reason = "FAIL", "no later step fails the job on its outcome, and no advisorySteps entry names it"
				}
				out = append(out, t)
			}
		}
	}
	needed := needsOf(ciOK)
	sort.Strings(needed)
	read(ciYAML, "", needed, map[string]bool{ciYAML: true})
	for k, e := range advisorySteps {
		if where, ok := reached[e.workflow+"\x00"+e.job]; ok && !matched[k] {
			out = append(out, traced{"FAIL", where + "/" + e.step, "-", "an advisorySteps entry names this step, and no step of the job by that name sets continue-on-error"})
		}
	}
	return out
}

// setsContinueOnError says whether a continue-on-error value can be true: true, or an expression.
func setsContinueOnError(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != "" && x != "false"
	}
	return false
}

func advisoryEntry(workflow, job, step string) int {
	for k, e := range advisorySteps {
		if e.workflow == workflow && e.job == job && e.step == step {
			return k
		}
	}
	return -1
}

// failingReader names the first of later, which start at step index from, that reads the outcome
// or conclusion of the step whose id is id and fails the job: its run exits with a status other
// than 0.
func failingReader(later []any, from int, id string) string {
	if id == "" {
		return ""
	}
	reads := regexp.MustCompile(`(?i)\bsteps\.` + regexp.QuoteMeta(id) + `\.(outcome|conclusion)\b`)
	for j, s := range later {
		step := ciruns.Map(s)
		run := ciruns.Str(step["run"])
		text := ciruns.Str(step["if"]) + "\n" + run
		for _, v := range ciruns.Map(step["env"]) {
			text += "\n" + ciruns.Str(v)
		}
		if reads.MatchString(text) && exitsNonzero(run) {
			return stepName(step, from+j)
		}
	}
	return ""
}

// exitsNonzero says whether a run text holds an exit with a literal status other than 0.
func exitsNonzero(run string) bool {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(ghHole(run)), "")
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(file, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok && len(call.Args) == 2 && call.Args[0].Lit() == "exit" {
			if code, err := strconv.Atoi(call.Args[1].Lit()); err == nil && code != 0 {
				found = true
			}
		}
		return !found
	})
	return found
}
