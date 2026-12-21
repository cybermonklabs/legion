package main

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
	actionlint "github.com/sjawhar/legion/tools/bazelci/internal/actionlintexpr"
)

// R1's trace: each `if:` of ci.yaml and of each workflow it calls, with each input read as the
// expression the calling job passes, each env value as the expression of the nearest env: that
// sets it, and each key of a computed matrix as the matrix's expression, until nothing changes. A
// condition that reads a matrix value holding an expression the trace does not put in, such as
// one nested in an object-valued entry, is REVIEW at least: the trace cannot vouch for it.

// reviewedConditions are the forms R1 allows, each matched as a whole: they decide whether a job
// runs at all, never which tests it runs.
var reviewedConditions = []struct{ form, scope, reason string }{
	{"needs.gate.outputs.decision == 'check'", "any job, in either operand order, also inside an event guard such as (github.event_name != 'pull_request' || needs.gate.outputs.decision == 'check')", "the gate's decision: gate.py's decide_run writes draft, held, stale or check from the draft flag, the current head, merge-window:held and the runs at that head, and reads no approval, changed file or selection"},
	{"needs.targets.outputs.reach-<job>", "its class's jobs; where CI_EXEMPT_RIG_JOB names a job, the rig class's in the rig image job and the named rig job alone", "the planning job's output for one class: true where the class's legs hold a requested test or an assigned build; read in another class's job, it fails"},
}

// advisorySteps are the steps of the jobs ci-ok needs that set continue-on-error although no
// later step fails the job on their outcome: their failure decides nothing, so each prints as
// REVIEW. Each names its workflow, job and step (a step with no name by its id); an entry whose
// job holds no such step fails, so a stale entry shows.
var advisorySteps = []struct{ workflow, job, step, reason string }{
	{"ci.yaml", "pr-title", "Fetch HEAD's and main's history, without their files", "on a pull request a failed history fetch loses the quality report alone, which decides nothing"},
	{"ci.yaml", "pr-title", "Find the commit the quality report measures the change against", qualityReport},
	{"ci.yaml", "pr-title", "setup-go", qualityReport},
	{"ci.yaml", "pr-title", "Restore the quality report's native Go cache", qualityReport},
	{"ci.yaml", "pr-title", "Setup Bun", qualityReport},
	{"ci.yaml", "pr-title", "Install the dependencies the quality report's tools read", qualityReport},
	{"ci.yaml", "pr-title", "Start the quality report on the base and the head", qualityReport},
	{"ci.yaml", "pr-title", "Wait for the quality report and judge it", qualityReport},
	{"ci.yaml", "pr-title", "Record the run, attempt and head the quality report is of", qualityReport},
	{"ci.yaml", "pr-title", "Keep the quality report for its publisher", qualityReport},
	{"ci.yaml", "targets", "Warn about added changelog fragments", "a warning about added changelog fragments, which decides nothing"},
	{"ci.yaml", "test-arm64", "Keep this leg's evidence", legEvidence},
	{"ci.yaml", "test-x86_64", "Keep this leg's evidence", legEvidence},
	{"ci-job-daily-report.yaml", "daily-report", "Download every leg's evidence", "the daily report names a leg whose evidence is missing, so a failed download fails nothing"},
}

const (
	qualityReport = "a step of the quality report, which decides nothing: quality-report-post.yaml posts its check, which no ruleset requires"
	legEvidence   = "the leg's evidence upload, whose one reader warns and fails nothing"
)

func parseExpr(src string) (actionlint.ExprNode, error) {
	n, err := actionlint.NewExprParser().Parse(actionlint.NewExprLexer(src + "}}"))
	if err != nil {
		return nil, fmt.Errorf("%s", err.Message)
	}
	return n, nil
}

// An expression may span lines, as GitHub's reader takes it.
var wholeExpr = regexp.MustCompile(`(?s)^\s*\$\{\{\s*(.*?)\s*\}\}\s*$`)
var someExpr = regexp.MustCompile(`(?s)\$\{\{\s*(.*?)\s*\}\}`)

// bare is a YAML value as an expression: the expression it holds, or a string literal.
func bare(v any) string {
	switch x := v.(type) {
	case nil:
		return "''"
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		if m := wholeExpr.FindStringSubmatch(x); m != nil && !strings.Contains(m[1], "}}") {
			return m[1]
		}
		if strings.Contains(x, "${{") {
			var parts []string
			for _, m := range someExpr.FindAllStringSubmatch(x, -1) {
				parts = append(parts, "("+m[1]+")")
			}
			return "format('', " + strings.Join(parts, ", ") + ")"
		}
		return "'" + strings.ReplaceAll(x, "'", "''") + "'"
	}
	return "''"
}

// condition is a raw `if:` as an expression: a string without ${{ }} is an expression too.
func condition(v any) string {
	if s, ok := v.(string); ok && !strings.Contains(s, "${{") {
		return s
	}
	return bare(v)
}

// scope is what a traced condition reads its references from.
type scope struct {
	inputs         map[string]string // nil for ci.yaml, whose inputs are the event's
	envs           []map[string]any
	matrix         map[string]string   // key to expression; "*" to the whole context's, which a key not listed reads
	untracedKeys   map[string]bool     // matrix keys whose values hold an expression the trace does not put in; "*" for every key
	untracedInputs map[string][]string // inputs whose passed expression reads such a matrix value: those reads
}

func deref(n actionlint.ExprNode) (root string, props []string, ok bool) {
	switch x := n.(type) {
	case *actionlint.VariableNode:
		return x.Name, nil, true
	case *actionlint.ObjectDerefNode:
		r, p, ok := deref(x.Receiver)
		return r, append(p, x.Property), ok
	case *actionlint.IndexAccessNode:
		if s, isStr := x.Index.(*actionlint.StringNode); isStr {
			r, p, ok := deref(x.Operand)
			return r, append(p, strings.ToLower(s.Value)), ok
		}
	}
	return "", nil, false
}

// pass is what the passes of one trace share: each key of a computed matrix read, each read of a
// matrix value the trace does not follow, and the caller expressions put in for an input, which
// the caller already traced in its own scope, so that a later pass leaves them as they are.
type pass struct {
	matrixHit []string
	untraced  []string
	final     map[actionlint.ExprNode]bool
}

// substitute makes one pass of replacements.
func (sc scope) substitute(n actionlint.ExprNode, ps *pass) (actionlint.ExprNode, bool) {
	if ps.final[n] {
		return n, false
	}
	if root, props, ok := deref(n); ok && len(props) >= 1 {
		var with string
		found, stop := false, false
		switch root {
		case "inputs":
			if sc.inputs != nil {
				with, found = sc.inputs[props[0]], true
				if with == "" {
					with = "''"
				}
				ps.untraced = append(ps.untraced, sc.untracedInputs[props[0]]...)
			}
		case "env":
			for _, e := range sc.envs {
				for k, v := range e {
					if strings.EqualFold(k, props[0]) {
						with, found = bare(v), true
					}
				}
				if found {
					break
				}
			}
		case "matrix":
			untraced := sc.untracedKeys[props[0]] || sc.untracedKeys["*"]
			if untraced {
				ps.untraced = append(ps.untraced, "matrix."+strings.Join(props, "."))
			}
			if e, ok := sc.matrix[props[0]]; ok {
				with, found = e, true
			} else if e, ok := sc.matrix["*"]; ok {
				with, found = "("+e+")."+props[0], true
			}
			if found {
				ps.matrixHit = append(ps.matrixHit, "matrix."+props[0])
			}
			stop = untraced
		}
		if found {
			if rest, err := parseExpr(with); err == nil {
				for _, p := range props[1:] {
					rest = &actionlint.ObjectDerefNode{Receiver: rest, Property: p}
				}
				if root == "inputs" {
					ps.final[rest] = true
				}
				return rest, true
			}
		}
		if stop {
			// The chain's receivers are this same read, shorter: one record of it is enough.
			return n, false
		}
	}
	changed := false
	sub := func(x actionlint.ExprNode) actionlint.ExprNode {
		y, c := sc.substitute(x, ps)
		changed = changed || c
		return y
	}
	switch x := n.(type) {
	case *actionlint.ObjectDerefNode:
		return &actionlint.ObjectDerefNode{Receiver: sub(x.Receiver), Property: x.Property}, changed
	case *actionlint.ArrayDerefNode:
		return &actionlint.ArrayDerefNode{Receiver: sub(x.Receiver)}, changed
	case *actionlint.IndexAccessNode:
		// A context's index that is not a string literal stays as written: replacing the
		// references inside it could turn it into a literal that the next pass resolves.
		if root, _, _ := chain(x.Operand); contexts[root] {
			if _, literal := x.Index.(*actionlint.StringNode); !literal {
				return &actionlint.IndexAccessNode{Operand: sub(x.Operand), Index: x.Index}, changed
			}
		}
		return &actionlint.IndexAccessNode{Operand: sub(x.Operand), Index: sub(x.Index)}, changed
	case *actionlint.NotOpNode:
		return &actionlint.NotOpNode{Operand: sub(x.Operand)}, changed
	case *actionlint.CompareOpNode:
		return &actionlint.CompareOpNode{Kind: x.Kind, Left: sub(x.Left), Right: sub(x.Right)}, changed
	case *actionlint.LogicalOpNode:
		return &actionlint.LogicalOpNode{Kind: x.Kind, Left: sub(x.Left), Right: sub(x.Right)}, changed
	case *actionlint.FuncCallNode:
		args := make([]actionlint.ExprNode, len(x.Args))
		for i, a := range x.Args {
			args[i] = sub(a)
		}
		return &actionlint.FuncCallNode{Callee: x.Callee, Args: args}, changed
	}
	return n, false
}

func (sc scope) trace(src string) (actionlint.ExprNode, *pass, error) {
	n, err := parseExpr(src)
	if err != nil {
		return nil, nil, err
	}
	ps := &pass{final: map[actionlint.ExprNode]bool{}}
	for range 12 {
		next, changed := sc.substitute(n, ps)
		if !changed {
			break
		}
		n = next
	}
	return n, ps, nil
}

func exprString(n actionlint.ExprNode) string {
	switch x := n.(type) {
	case *actionlint.VariableNode:
		return x.Name
	case *actionlint.NullNode:
		return "null"
	case *actionlint.BoolNode:
		return strconv.FormatBool(x.Value)
	case *actionlint.IntNode:
		return strconv.Itoa(x.Value)
	case *actionlint.FloatNode:
		return strconv.FormatFloat(x.Value, 'f', -1, 64)
	case *actionlint.StringNode:
		return "'" + strings.ReplaceAll(x.Value, "'", "''") + "'"
	case *actionlint.ObjectDerefNode:
		return exprString(x.Receiver) + "." + x.Property
	case *actionlint.ArrayDerefNode:
		return exprString(x.Receiver) + ".*"
	case *actionlint.IndexAccessNode:
		return exprString(x.Operand) + "[" + exprString(x.Index) + "]"
	case *actionlint.NotOpNode:
		return "!" + exprString(x.Operand)
	case *actionlint.CompareOpNode:
		return "(" + exprString(x.Left) + " " + x.Kind.String() + " " + exprString(x.Right) + ")"
	case *actionlint.LogicalOpNode:
		return "(" + exprString(x.Left) + " " + x.Kind.String() + " " + exprString(x.Right) + ")"
	case *actionlint.FuncCallNode:
		var args []string
		for _, a := range x.Args {
			args = append(args, exprString(a))
		}
		return x.Callee + "(" + strings.Join(args, ", ") + ")"
	}
	return "?"
}

func isRef(n actionlint.ExprNode, want string) bool {
	root, props, ok := deref(n)
	return ok && strings.Join(append([]string{root}, props...), ".") == want
}

func isString(n actionlint.ExprNode, want string) bool {
	s, ok := n.(*actionlint.StringNode)
	return ok && s.Value == want
}

// reviewed matches a reviewed form as a whole; reach holds the reach outputs that the condition's
// job may read.
func reviewed(n actionlint.ExprNode, reach []string) (string, bool) {
	if x, ok := n.(*actionlint.CompareOpNode); ok && x.Kind == actionlint.CompareOpNodeKindEq &&
		(isRef(x.Left, "needs.gate.outputs.decision") && isString(x.Right, "check") ||
			isRef(x.Right, "needs.gate.outputs.decision") && isString(x.Left, "check")) {
		return reviewedConditions[0].form, true
	}
	for _, r := range reach {
		if isRef(n, "needs.targets.outputs."+r) {
			return "needs.targets.outputs." + r, true
		}
	}
	return "", false
}

// reachOutputs gives, for each job of a workflow, the reach outputs its condition may read: its
// own class's, and in ci.yaml the rig class's in the rig image jobs.
func reachOutputs(jobs map[string]any, inCI bool, exempt string) map[string][]string {
	out := map[string][]string{}
	for id := range jobs {
		out[id] = []string{"reach-" + strings.ToLower(id)}
	}
	if inCI {
		for id := range rigImageJobs(jobs, exempt) {
			out[id] = append(out[id], "reach-"+strings.ToLower(exempt))
		}
	}
	return out
}

var changedFiles = map[string]bool{"files": true, "commits": true, "filter": true, "matched-filters": true, "matched_filters": true}

var contexts = map[string]bool{"inputs": true, "env": true, "needs": true, "matrix": true, "steps": true, "jobs": true}

// judge classifies a traced condition: its failures, and what it reads that a reviewer reads.
func judge(n actionlint.ExprNode, reach []string) (fails, reviews []string) {
	add := func(list *[]string, s string) {
		for _, x := range *list {
			if x == s {
				return
			}
		}
		*list = append(*list, s)
	}
	var visit func(n actionlint.ExprNode, inChain bool)
	visit = func(n actionlint.ExprNode, inChain bool) {
		if form, ok := reviewed(n, reach); ok {
			add(&reviews, form)
			return
		}
		switch x := n.(type) {
		case *actionlint.VariableNode, *actionlint.ObjectDerefNode, *actionlint.IndexAccessNode, *actionlint.ArrayDerefNode:
			if !inChain {
				judgeChain(n, func(s string) { add(&fails, s) }, func(s string) { add(&reviews, s) })
			}
			if ix, ok := x.(*actionlint.IndexAccessNode); ok {
				visit(ix.Operand, true)
				visit(ix.Index, false)
				return
			}
			visitChildren(n, func(c actionlint.ExprNode) { visit(c, true) })
			return
		}
		visitChildren(n, func(c actionlint.ExprNode) { visit(c, false) })
	}
	visit(n, false)
	return fails, reviews
}

// judgeChain reads one reference.
func judgeChain(n actionlint.ExprNode, fail, review func(string)) {
	root, props, ok := chain(n)
	for _, p := range props {
		if p == "labels" || p == "label" {
			fail("reads a label")
		}
		if changedFiles[p] || strings.Contains(p, "paths-filter") {
			fail("reads the changed files")
		}
	}
	context := contexts[root]
	switch {
	case !ok && context:
		fail("cannot resolve an index")
	case root == "needs" && (len(props) != 2 || props[1] != "result"):
		fail("reads needs other than a job's result")
	case (root == "inputs" || root == "env" || root == "matrix") && len(props) == 0:
		fail("cannot resolve a whole object")
	case root == "env":
		fail("cannot resolve an env value that no env: sets")
	case root == "steps" && len(props) >= 2 && props[1] == "outputs":
		review("a step's output")
	}
}

// chain reads a reference: its root and properties, ok false when an index is not a string
// literal.
func chain(n actionlint.ExprNode) (string, []string, bool) {
	switch x := n.(type) {
	case *actionlint.VariableNode:
		return x.Name, nil, true
	case *actionlint.ObjectDerefNode:
		r, p, ok := chain(x.Receiver)
		return r, append(p, x.Property), ok
	case *actionlint.ArrayDerefNode:
		r, p, _ := chain(x.Receiver)
		return r, append(p, "*"), false
	case *actionlint.IndexAccessNode:
		r, p, ok := chain(x.Operand)
		if s, isStr := x.Index.(*actionlint.StringNode); isStr {
			return r, append(p, strings.ToLower(s.Value)), ok
		}
		return r, p, false
	}
	return "", nil, true
}

func visitChildren(n actionlint.ExprNode, f func(actionlint.ExprNode)) {
	switch x := n.(type) {
	case *actionlint.ObjectDerefNode:
		f(x.Receiver)
	case *actionlint.ArrayDerefNode:
		f(x.Receiver)
	case *actionlint.IndexAccessNode:
		f(x.Operand)
		f(x.Index)
	case *actionlint.NotOpNode:
		f(x.Operand)
	case *actionlint.CompareOpNode:
		f(x.Left)
		f(x.Right)
	case *actionlint.LogicalOpNode:
		f(x.Left)
		f(x.Right)
	case *actionlint.FuncCallNode:
		for _, a := range x.Args {
			f(a)
		}
	}
}

type traced struct {
	tag, place, text, reason string
}

// matrixScope reads a job's matrix: each key whose value is an expression, or the whole matrix
// where it is one.
func matrixScope(job map[string]any) map[string]string {
	out := map[string]string{}
	switch m := ciruns.Map(job["strategy"])["matrix"].(type) {
	case string:
		out["*"] = bare(m)
	case map[string]any:
		for k, v := range m {
			if s, ok := v.(string); ok && strings.Contains(s, "${{") {
				out[strings.ToLower(k)] = bare(s)
			}
		}
	}
	return out
}

// untracedKeys gives the keys of a job's matrix whose values hold an expression that matrixScope
// does not give whole: one nested in an axis's list or objects, one in an include entry, and a
// string that traceable refuses. "*" stands for every key where include, or the whole matrix, is
// such an expression, since it can set any key.
func untracedKeys(job map[string]any, sc scope, ats []evalAt) map[string]bool {
	out := map[string]bool{}
	m := ciruns.Map(job["strategy"])["matrix"]
	if s, isStr := m.(string); isStr && !traceable(s, sc, ats) {
		out["*"] = true
	}
	for k, v := range ciruns.Map(m) {
		switch k = strings.ToLower(k); k {
		case "exclude":
		case "include":
			list, isList := v.([]any)
			if !isList && holdsExpr(v) {
				out["*"] = true
			}
			for _, e := range list {
				entry, isMap := e.(map[string]any)
				if !isMap && holdsExpr(e) {
					out["*"] = true
				}
				for ek, ev := range entry {
					if holdsExpr(ev) {
						out[strings.ToLower(ek)] = true
					}
				}
			}
		default:
			if s, isStr := v.(string); isStr && !traceable(s, sc, ats) || !isStr && holdsExpr(v) {
				out[k] = true
			}
		}
	}
	return out
}

// traceable says whether bare's expression for a string stands for all of it: the patterns take
// each ${{ in it, what bare makes of them parses, and no value that the count's normalise step
// (literal) gives it at any of ats holds ${{. Checking what is left, not what matched, keeps a
// form the patterns miss from passing as traced; checking the value keeps the trace and the count
// to one rule.
func traceable(s string, sc scope, ats []evalAt) bool {
	if strings.Contains(someExpr.ReplaceAllString(s, ""), "${{") {
		return false
	}
	if _, err := parseExpr(bare(s)); err != nil {
		return false
	}
	for _, at := range ats {
		if v, ok := literal(s, sc, at.event, at.combo); ok && holdsExpr(v) {
			return false
		}
	}
	return true
}

// evalAt is one event, with one combination of the inputs a dispatch can carry, at which the
// count reads a value.
type evalAt struct {
	event string
	combo map[string]any
}

// evalAts gives each event of ci.yaml with each of its input combinations, as countJobs reads them.
func evalAts(g *ciruns.Graph) []evalAt {
	var out []evalAt
	for _, event := range eventsOf(g) {
		combos := []map[string]any{{}}
		if event == "workflow_dispatch" {
			combos = dispatchCombos(g)
		}
		for _, c := range combos {
			out = append(out, evalAt{event: event, combo: c})
		}
	}
	return out
}

// holdsExpr says whether a YAML value holds ${{ }} anywhere in it.
func holdsExpr(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, "${{")
	case []any:
		for _, e := range x {
			if holdsExpr(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range x {
			if holdsExpr(e) {
				return true
			}
		}
	}
	return false
}

// conditions traces every `if:` of ci.yaml and of the workflows it calls, through each call.
func conditions(g *ciruns.Graph) []traced {
	var out []traced
	ats := evalAts(g)
	var walk func(file string, inputs map[string]string, untraced map[string][]string, place string, seen map[string]bool)
	walk = func(file string, inputs map[string]string, untraced map[string][]string, place string, seen map[string]bool) {
		if seen[file] || !g.Tracked[file] {
			return
		}
		seen = copySet(seen, file)
		doc := g.Doc(file)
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
		reach := reachOutputs(jobs, file == ciYAML, ciruns.Str(wenv["CI_EXEMPT_RIG_JOB"]))
		for _, id := range sortedMap(jobs) {
			job := ciruns.Map(jobs[id])
			if job == nil {
				continue
			}
			jenv := ciruns.Map(job["env"])
			sc := scope{inputs: inputs, envs: []map[string]any{jenv, wenv}, matrix: matrixScope(job), untracedInputs: untraced}
			sc.untracedKeys = untracedKeys(job, sc, ats)
			where := place + path.Base(file) + ":" + id
			if v, ok := job["if"]; ok {
				out = append(out, judgeOne(sc, condition(v), where, reach[id]))
			}
			for i, s := range ciruns.List(job["steps"]) {
				step := ciruns.Map(s)
				v, ok := step["if"]
				if !ok {
					continue
				}
				name := stepName(step, i)
				ssc := sc
				ssc.envs = []map[string]any{ciruns.Map(step["env"]), jenv, wenv}
				out = append(out, judgeOne(ssc, condition(v), where+"/"+name, nil))
			}
			if u := ciruns.Str(job["uses"]); strings.HasPrefix(u, "./.github/workflows/") {
				passed := map[string]string{}
				reads := map[string][]string{}
				for k, v := range ciruns.Map(job["with"]) {
					k = strings.ToLower(k)
					n, ps, err := sc.trace(bare(v))
					if err == nil {
						passed[k] = exprString(n)
						reads[k] = dedupe(ps.untraced)
					} else {
						passed[k] = bare(v)
					}
				}
				walk(strings.SplitN(u[2:], "@", 2)[0], passed, reads, where+">", seen)
			}
		}
	}
	walk(ciYAML, nil, nil, "", map[string]bool{})
	return out
}

// stepName names a step in a place, and in an advisorySteps entry: by its name, else its id, else
// its place in the job.
func stepName(step map[string]any, i int) string {
	if name := ciruns.Str(step["name"]); name != "" {
		return name
	}
	if id := ciruns.Str(step["id"]); id != "" {
		return id
	}
	return fmt.Sprintf("step %d", i+1)
}

func copySet(m map[string]bool, add string) map[string]bool {
	out := map[string]bool{add: true}
	for k := range m {
		out[k] = true
	}
	return out
}

func judgeOne(sc scope, raw, where string, reach []string) traced {
	n, ps, err := sc.trace(raw)
	if err != nil {
		return traced{tag: "FAIL", place: where, text: raw, reason: "does not parse: " + err.Error()}
	}
	fails, reviews := judge(n, reach)
	for _, read := range dedupe(ps.untraced) {
		reviews = append(reviews, read+", a matrix value whose expression the trace does not follow")
	}
	t := traced{place: where, text: exprString(n)}
	switch {
	case len(fails) > 0:
		t.tag = "FAIL"
		t.reason = strings.Join(fails, "; ")
		if len(ps.matrixHit) > 0 {
			plain := sc
			plain.matrix = nil
			if m, _, err := plain.trace(raw); err == nil {
				if f, _ := judge(m, reach); len(f) == 0 {
					t.reason = strings.Join(dedupe(ps.matrixHit), ", ") + " of a computed matrix: " + t.reason
				}
			}
		}
	case len(reviews) > 0:
		t.tag = "REVIEW"
		t.reason = "reads " + strings.Join(reviews, "; ")
	default:
		t.tag = "PASS"
		t.reason = "-"
	}
	return t
}

func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range list {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
