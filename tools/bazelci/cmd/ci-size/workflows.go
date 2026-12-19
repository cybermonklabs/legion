package main

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
	actionlint "github.com/sjawhar/legion/tools/bazelci/internal/actionlintexpr"
)

// R5's count: for each event of ci.yaml's on:, the jobs of ci.yaml and of the workflows it calls
// whose condition can be true on that event, each matrix leg at its largest count, and on a
// dispatch the largest over the combinations of inputs it can carry. A computed matrix counts at
// the count that ci.yaml's workflow-level CI_LARGEST_LEGS declares for its job; CI_EXEMPT_RIG_JOB
// names the one job whose legs do not count.

const ciYAML = ".github/workflows/ci.yaml"

// val is an expression's value where the text fixes it; truth is its truthiness, which an
// unknown value can still fix (1 true, 0 false, -1 unknown).
type val struct {
	known bool
	v     any
	truth int
}

func known(v any) val { return val{known: true, v: v, truth: truthy(v)} }

var unknown = val{truth: -1}

func truthy(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		if x == 0 || math.IsNaN(x) {
			return 0
		}
	case string:
		if x == "" {
			return 0
		}
	}
	return 1
}

func number(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		if strings.TrimSpace(x) == "" {
			return 0
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	}
	return math.NaN()
}

func equal(a, b any) bool {
	sa, aok := a.(string)
	sb, bok := b.(string)
	if aok && bok {
		return strings.EqualFold(sa, sb)
	}
	ba, aok := a.(bool)
	bb, bok := b.(bool)
	if aok && bok {
		return ba == bb
	}
	if a == nil && b == nil {
		return true
	}
	return number(a) == number(b)
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	out, _ := json.Marshal(v)
	return string(out)
}

// eval reads an expression for one event and one combination of a dispatch's inputs.
func eval(n actionlint.ExprNode, event string, inputs map[string]any) val {
	if root, props, ok := chain(n); ok && root != "" {
		switch {
		case root == "github" && len(props) == 1 && props[0] == "event_name":
			return known(event)
		case root == "inputs" && len(props) == 1, root == "github" && len(props) == 3 && props[0] == "event" && props[1] == "inputs":
			name := props[len(props)-1]
			if event != "workflow_dispatch" {
				return known(nil)
			}
			if v, ok := inputs[name]; ok {
				if root == "github" {
					return known(str(v))
				}
				return known(v)
			}
			return unknown
		case root == "github" || root == "inputs" || root == "needs" || root == "steps" || root == "env" || root == "matrix" || root == "vars" || root == "secrets" || root == "job" || root == "runner" || root == "strategy":
			return unknown
		}
	}
	switch x := n.(type) {
	case *actionlint.NullNode:
		return known(nil)
	case *actionlint.BoolNode:
		return known(x.Value)
	case *actionlint.IntNode:
		return known(float64(x.Value))
	case *actionlint.FloatNode:
		return known(x.Value)
	case *actionlint.StringNode:
		return known(x.Value)
	case *actionlint.NotOpNode:
		v := eval(x.Operand, event, inputs)
		if v.truth < 0 {
			return unknown
		}
		return known(v.truth == 0)
	case *actionlint.LogicalOpNode:
		l := eval(x.Left, event, inputs)
		and := x.Kind == actionlint.LogicalOpNodeKindAnd
		switch {
		case and && l.truth == 0, !and && l.truth == 1:
			return l
		case l.truth >= 0:
			return eval(x.Right, event, inputs)
		}
		r := eval(x.Right, event, inputs)
		if and && r.truth == 0 || !and && r.truth == 1 {
			return val{truth: r.truth}
		}
		return unknown
	case *actionlint.CompareOpNode:
		l, r := eval(x.Left, event, inputs), eval(x.Right, event, inputs)
		if !l.known || !r.known {
			return unknown
		}
		switch x.Kind {
		case actionlint.CompareOpNodeKindEq:
			return known(equal(l.v, r.v))
		case actionlint.CompareOpNodeKindNotEq:
			return known(!equal(l.v, r.v))
		case actionlint.CompareOpNodeKindLess:
			return known(number(l.v) < number(r.v))
		case actionlint.CompareOpNodeKindLessEq:
			return known(number(l.v) <= number(r.v))
		case actionlint.CompareOpNodeKindGreater:
			return known(number(l.v) > number(r.v))
		case actionlint.CompareOpNodeKindGreaterEq:
			return known(number(l.v) >= number(r.v))
		}
	case *actionlint.IndexAccessNode:
		o, i := eval(x.Operand, event, inputs), eval(x.Index, event, inputs)
		if !o.known || !i.known {
			return unknown
		}
		switch c := o.v.(type) {
		case map[string]any:
			for k, v := range c {
				if strings.EqualFold(k, str(i.v)) {
					return known(v)
				}
			}
			return known(nil)
		case []any:
			if k := int(number(i.v)); k >= 0 && k < len(c) {
				return known(c[k])
			}
			return known(nil)
		}
	case *actionlint.ObjectDerefNode:
		o := eval(x.Receiver, event, inputs)
		if !o.known {
			return unknown
		}
		if c, ok := o.v.(map[string]any); ok {
			for k, v := range c {
				if strings.EqualFold(k, x.Property) {
					return known(v)
				}
			}
		}
		return known(nil)
	case *actionlint.FuncCallNode:
		args := make([]val, len(x.Args))
		all := true
		for i, a := range x.Args {
			args[i] = eval(a, event, inputs)
			all = all && args[i].known
		}
		name := strings.ToLower(x.Callee)
		if name == "always" {
			return known(true)
		}
		if !all {
			return unknown
		}
		switch name {
		case "fromjson":
			if len(args) == 1 {
				var v any
				if json.Unmarshal([]byte(str(args[0].v)), &v) == nil {
					return known(v)
				}
			}
		case "tojson":
			if len(args) == 1 {
				return known(str(args[0].v))
			}
		case "contains":
			if len(args) == 2 {
				if list, ok := args[0].v.([]any); ok {
					for _, e := range list {
						if equal(e, args[1].v) {
							return known(true)
						}
					}
					return known(false)
				}
				return known(strings.Contains(strings.ToLower(str(args[0].v)), strings.ToLower(str(args[1].v))))
			}
		case "startswith":
			if len(args) == 2 {
				return known(strings.HasPrefix(strings.ToLower(str(args[0].v)), strings.ToLower(str(args[1].v))))
			}
		case "endswith":
			if len(args) == 2 {
				return known(strings.HasSuffix(strings.ToLower(str(args[0].v)), strings.ToLower(str(args[1].v))))
			}
		case "format":
			if len(args) >= 1 {
				out := str(args[0].v)
				for i, a := range args[1:] {
					out = strings.ReplaceAll(out, "{"+strconv.Itoa(i)+"}", str(a.v))
				}
				return known(out)
			}
		}
	}
	return unknown
}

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

// eventsOf gives ci.yaml's events, in its on:'s order.
func eventsOf(g *ciruns.Graph) []string {
	if !g.Tracked[ciYAML] {
		return nil
	}
	return g.Events(ciYAML)
}

// dispatchCombos gives each combination of the dispatch's boolean and choice inputs; a string
// input stays unknown.
func dispatchCombos(g *ciruns.Graph) []map[string]any {
	combos := []map[string]any{{}}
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
		}
		if len(values) == 0 || len(combos)*len(values) > 4096 {
			continue
		}
		var next []map[string]any
		for _, c := range combos {
			for _, v := range values {
				n := map[string]any{strings.ToLower(name): v}
				for k, x := range c {
					n[k] = x
				}
				next = append(next, n)
			}
		}
		combos = next
	}
	return combos
}

// countJobs gives each event's line.
func countJobs(g *ciruns.Graph) ([]jobsLine, *jobCounter) {
	c := &jobCounter{g: g}
	if !g.Tracked[ciYAML] {
		return nil, c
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
	return lines, c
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
			ok = eval(n, event, combo).truth != 0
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
	var unresolved []string
	for _, id := range sortedMap(jobs) {
		job := ciruns.Map(jobs[id])
		if job == nil || !can(id, map[string]bool{}) {
			continue
		}
		sc := scope{inputs: inputs, envs: []map[string]any{ciruns.Map(job["env"]), wenv}}
		if u := ciruns.Str(job["uses"]); strings.HasPrefix(u, "./.github/workflows/") {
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
			n, u := c.workflow(strings.SplitN(u[2:], "@", 2)[0], passed, event, combo, cond)
			total += n
			unresolved = append(unresolved, u...)
			continue
		}
		if file == ciYAML && id == c.exempt {
			continue
		}
		n, computed := c.legs(id, job, sc, event, combo)
		if computed {
			unresolved = append(unresolved, id)
			continue
		}
		total += n
	}
	return total, unresolved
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

// legs counts a job's matrix legs on an event: computed says the matrix has no count the files
// fix or declare.
func (c *jobCounter) legs(id string, job map[string]any, sc scope, event string, combo map[string]any) (int, bool) {
	m := ciruns.Map(job["strategy"])["matrix"]
	if m == nil {
		return 1, false
	}
	evalValue := func(v any) (any, bool) {
		s, isStr := v.(string)
		if !isStr || !strings.Contains(s, "${{") {
			return v, true
		}
		n, _, err := sc.trace(bare(s))
		if err != nil {
			return nil, false
		}
		r := eval(n, event, combo)
		return r.v, r.known
	}
	whole, ok := evalValue(m)
	if !ok {
		return c.declaredLegs(id, event)
	}
	axes := ciruns.Map(whole)
	combos := []map[string]string{{}}
	for _, key := range sortedMap(axes) {
		if key == "include" || key == "exclude" {
			continue
		}
		v, ok := evalValue(axes[key])
		if !ok {
			return c.declaredLegs(id, event)
		}
		list, isList := v.([]any)
		if !isList {
			list = []any{v}
		}
		var next []map[string]string
		for _, base := range combos {
			for _, x := range list {
				n := map[string]string{key: fmt.Sprint(x)}
				for k, y := range base {
					n[k] = y
				}
				next = append(next, n)
			}
		}
		combos = next
	}
	matches := func(entry map[string]any, combo map[string]string) bool {
		for k, v := range entry {
			if have, ok := combo[k]; ok && have != fmt.Sprint(v) {
				return false
			}
		}
		return true
	}
	var kept []map[string]string
	for _, combo := range combos {
		out := false
		for _, e := range ciruns.List(axes["exclude"]) {
			if matches(ciruns.Map(e), combo) {
				out = true
			}
		}
		if !out {
			kept = append(kept, combo)
		}
	}
	n := len(kept)
	if len(axes) == 0 || len(kept) == 1 && len(kept[0]) == 0 {
		n = 0
	}
	for _, e := range ciruns.List(axes["include"]) {
		extends := false
		for _, combo := range kept {
			if len(combo) > 0 && matches(ciruns.Map(e), combo) {
				extends = true
			}
		}
		if !extends {
			n++
		}
	}
	if n == 0 {
		n = 1
	}
	return n, false
}

// declaredLegs is a computed matrix's declared largest count on an event.
func (c *jobCounter) declaredLegs(id, event string) (int, bool) {
	d, ok := c.declared[id]
	if !ok {
		return 0, true
	}
	switch x := d.(type) {
	case float64:
		return int(x), false
	case map[string]any:
		if v, ok := x[event].(float64); ok {
			return int(v), false
		}
		c.refused = dedupe(append(c.refused, fmt.Sprintf("CI_LARGEST_LEGS gives %s no count for %s, an event on which it can run", id, event)))
		return 0, false
	}
	c.refused = dedupe(append(c.refused, fmt.Sprintf("CI_LARGEST_LEGS's value for %s is neither an integer nor an object of event to integer", id)))
	return 0, false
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

// checkExempt refuses a CI_EXEMPT_RIG_JOB that names no job of ci.yaml, a job with a name: key, a
// job whose legs lack a timeout of at most 23 minutes, and a job with no needs on a job that
// counts.
func (c *jobCounter) checkExempt() {
	if c.exempt == "" {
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

// floors gives the FLOOR lines of the declarations below a floor.
func (c *jobCounter) floors(floor map[string]int) []string {
	var out []string
	for _, class := range sortedMap(floor) {
		f := floor[class]
		switch d := c.declared[class].(type) {
		case float64:
			if int(d) < f {
				out = append(out, fmt.Sprintf("FLOOR\t%s\tall\t%d\t%d", class, int(d), f))
			}
		case map[string]any:
			events := sortedMap(d)
			sort.Strings(events)
			for _, e := range events {
				if v, ok := d[e].(float64); ok && int(v) < f {
					out = append(out, fmt.Sprintf("FLOOR\t%s\t%s\t%d\t%d", class, e, int(v), f))
				}
			}
		}
	}
	return out
}
