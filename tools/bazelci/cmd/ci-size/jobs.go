package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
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
func groupRoute(g *ciruns.Graph, event string, combo map[string]any) bool {
	switch event {
	case "merge_group", "schedule":
		return true
	case "push":
		return stagingPush(g)
	case "workflow_dispatch":
		ref, _ := combo[refKey].(string)
		job, jobKnown := combo["job"].(string)
		previous, previousKnown := combo["two-builds-previous"].(string)
		return strings.HasPrefix(ref, "refs/heads/force-march/") && jobKnown && job == "" && previousKnown && previous == ""
	}
	return false
}

// stagingPush says whether ci.yaml's push runs are the merge bot's staging pushes alone: its
// on.push names automation/merge-bot/ branches and nothing else.
func stagingPush(g *ciruns.Graph) bool {
	push, ok := ciruns.Map(g.Doc(ciYAML)["on"])["push"].(map[string]any)
	if !ok || push["tags"] != nil || push["branches-ignore"] != nil || push["tags-ignore"] != nil {
		return false
	}
	branches := ciruns.List(push["branches"])
	for _, b := range branches {
		if !strings.HasPrefix(ciruns.Str(b), "automation/merge-bot/") {
			return false
		}
	}
	return len(branches) > 0
}

// countJobs gives each event's line, and each declaration of CI_LARGEST_LEGS or CI_EXEMPT_RIG_JOB
// that it refuses.
func countJobs(g *ciruns.Graph) ([]jobsLine, []string) {
	c := &jobCounter{g: g}
	if !g.Tracked[ciYAML] {
		return nil, nil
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
			n, unresolved := c.workflow(call{file: ciYAML}, event, combo, nil)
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
	return lines, c.refused
}

// workflow counts the jobs of the workflow that cl calls on an event; outer is the calling job's
// condition, which must be able to hold too.
func (c *jobCounter) workflow(cl call, event string, combo map[string]any, outer []actionlint.ExprNode) (int, []string) {
	doc := c.g.Doc(cl.file)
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
		sc := scope{inputs: cl.inputs, envs: []map[string]any{ciruns.Map(job["env"]), wenv}}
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
		called := calledFile(job) != ""
		if !called && cl.file == ciYAML && id == c.exempt && groupRoute(c.g, event, combo) {
			continue
		}
		sc := scope{inputs: cl.inputs, envs: []map[string]any{ciruns.Map(job["env"]), wenv}}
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
		case !called:
			total += n
		case len(values) == 0:
			// No leg's values are known, so matrix.<key> stays a reference: a called job whose
			// condition reads it is unresolved.
			k, u := c.call(job, sc, event, combo, outer)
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
				k, u := c.call(job, lsc, event, combo, outer)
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
func (c *jobCounter) call(job map[string]any, sc scope, event string, combo map[string]any, outer []actionlint.ExprNode) (int, []string) {
	cl, _ := callOf(c.g, job, sc)
	cond := outer
	if v, has := job["if"]; has {
		if n, _, err := sc.trace(condition(v)); err == nil {
			cond = append(append([]actionlint.ExprNode(nil), outer...), n)
		}
	}
	return c.workflow(cl, event, combo, cond)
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
	if !ok || !isMap || ciruns.HoldsExpr(v) {
		return nil, false
	}
	return ciruns.MatrixLegs(axes)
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
