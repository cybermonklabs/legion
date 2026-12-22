package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/sjawhar/legion/tools/bazelci/ciruns"
	actionlint "github.com/sjawhar/legion/tools/bazelci/internal/actionlintexpr"
)

// The job that CI_EXEMPT_RIG_JOB names holds R5's rig legs, which a group-route run and the daily
// run leave out of the count. rigReads reads that its legs run their own rig's suite and nothing
// else, and that it and its image jobs run where the rig class's reach output and the route say.

// rigSetup are the steps, besides a Bazel run of its rig's suite tests, that a rig leg may hold:
// an action it uses, by its name without a ref, or a command it runs, by its first words. Each
// prepares the leg and runs no test; any other step fails.
var rigSetup = []struct{ uses, run, reason string }{
	{uses: "actions/checkout", reason: "checks out the run's head"},
	{uses: "./.github/actions/setup-bazel", reason: "installs Bazel and points it at the remote cache"},
	{uses: "actions/download-artifact", reason: "fetches the image that the counted rig image job built"},
	{run: "set", reason: "sets the shell's options"},
	{run: "docker load", reason: "loads the fetched image into the runner's Docker"},
}

type rigFinding struct{ word, reason string }

// rigReads reads the job that CI_EXEMPT_RIG_JOB names and its image jobs: the named job holds one
// literal leg for each rig; each step of its legs is setup or a Bazel run of its own leg's rig's
// suite tests; and the condition of each of them reads no job output but the rig class's reach
// output, is false on pull_request and on a dispatch that names another job, and can be true on
// schedule and on a group-route run.
func rigReads(g *ciruns.Graph) []traced {
	doc := g.Doc(ciYAML)
	exempt := ciruns.Str(ciruns.Map(doc["env"])["CI_EXEMPT_RIG_JOB"])
	jobs := ciruns.Map(doc["jobs"])
	job := ciruns.Map(jobs[exempt])
	if job == nil {
		return nil
	}
	var out []traced
	where := "ci.yaml:" + exempt
	axis, finding := rigAxis(job)
	if finding != nil {
		out = append(out, traced{"FAIL", where, finding.word, finding.reason})
	}
	for i, s := range ciruns.List(job["steps"]) {
		step := ciruns.Map(s)
		for _, f := range rigStep(step, axis) {
			out = append(out, traced{"FAIL", where + "/" + stepName(step, i), f.word, f.reason})
		}
	}
	// The group-route runs but the daily one, whichever events ci.yaml's on: holds, as the
	// schedule is read whichever it holds.
	runs := []evalAt{{event: "merge_group"}, {event: "push"}}
	for _, combo := range dispatchCombos(g) {
		runs = append(runs, evalAt{event: "workflow_dispatch", combo: combo})
	}
	var group []evalAt
	for _, at := range runs {
		if groupRoute(g, at.event, at.combo) {
			group = append(group, at)
		}
	}
	rig := rigImageJobs(jobs, exempt)
	rig[exempt] = true
	for _, id := range sortedMap(rig) {
		out = append(out, rigCondition(g, group, jobs, id, exempt)...)
	}
	return out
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

// rigAxis gives the named job's rig axis, the one key of its matrix, and what fails in that
// matrix: it holds one literal leg for each rig, from that one axis whose values differ.
func rigAxis(job map[string]any) (string, *rigFinding) {
	m := ciruns.Map(job["strategy"])["matrix"]
	var keys []string
	for _, k := range sortedMap(ciruns.Map(m)) {
		if k != "include" && k != "exclude" {
			keys = append(keys, k)
		}
	}
	axis := ""
	if len(keys) == 1 {
		axis = keys[0]
	}
	switch {
	case m == nil:
		return axis, &rigFinding{"-", "the named rig job has no matrix: it holds one leg for each rig, from one rig axis whose values differ"}
	case ciruns.HoldsExpr(m):
		return axis, &rigFinding{compactJSON(m), "the named rig job's matrix holds an expression: it holds one literal leg for each rig, and no leg that the planning job computes"}
	case axis == "" || len(ciruns.Map(m)) != 1 || !distinct(ciruns.Map(m)[axis]):
		return axis, &rigFinding{compactJSON(m), "the named rig job's matrix is no one rig axis whose values differ: it holds one leg for each rig"}
	}
	return axis, nil
}

// distinct says whether a matrix axis is a list of at least one scalar, no two alike.
func distinct(v any) bool {
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, x := range list {
		switch x.(type) {
		case string, int, float64, bool:
		default:
			return false
		}
		if seen[fmt.Sprint(x)] {
			return false
		}
		seen[fmt.Sprint(x)] = true
	}
	return true
}

// rigStep reads one step of a rig leg: an action that rigSetup names, or a run that rigRun passes.
func rigStep(step map[string]any, axis string) []rigFinding {
	if u := ciruns.Str(step["uses"]); u != "" {
		name := strings.SplitN(u, "@", 2)[0]
		for _, e := range rigSetup {
			if e.uses == name {
				return nil
			}
		}
		return []rigFinding{{name, "uses an action that no rigSetup entry names"}}
	}
	if run := ciruns.Str(step["run"]); run != "" {
		return rigRun(run, axis)
	}
	return nil
}

var ghMark = regexp.MustCompile(`__GH([0-9]+)__`)

// rigTarget is a target of one rig's suite, with the rig's matrix value marked: every target
// beneath //<path>/<rig>, that package's :all, or one test of it, :<name>_test.
var rigTarget = regexp.MustCompile(`^//(?:[A-Za-z0-9_.+-]+/)*__GH([0-9]+)__(?:/\.\.\.|:all|:([A-Za-z0-9_.+-]*_test))$`)

// sharedTarget is a test name that names a ci-step or shared-image target, which the group route
// runs in jobs of their own.
var sharedTarget = regexp.MustCompile(`(?i)ci[-_]step|shared[-_]image`)

// rigShells are the programs whose first operand is a program of the tree, which the rig read does
// not follow.
var rigShells = map[string]bool{"bash": true, "sh": true, "zsh": true, "python": true, "python3": true, "node": true}

// rigRun reads a rig leg's run text. Each command is one that rigSetup names, or a Bazel build,
// test, run or coverage whose every target is a suite test of the leg's rig, named by its matrix
// value (${{ matrix.<axis> }}). A target or a program that the text does not fix, a program of the
// tree, and any other command fail.
func rigRun(run, axis string) []rigFinding {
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
	rigValue := "${{ matrix.<rig axis> }}"
	if axis != "" {
		rigValue = "${{ matrix." + axis + " }}"
	}
	suiteTest := func(word string) bool {
		m := rigTarget.FindStringSubmatch(word)
		if m == nil || axis == "" || sharedTarget.MatchString(m[2]) {
			return false
		}
		i, _ := strconv.Atoi(m[1])
		return strings.EqualFold(strings.TrimSpace(exprs[i]), "matrix."+axis)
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
		cmd := words[0]
		if !fixedWord(call.Args[0]) || strings.Contains(cmd, "/") || rigShells[cmd] {
			out = append(out, rigFinding{restore(cmd), "starts a program that the read does not follow"})
			return true
		}
		sub := 1
		if cmd == "bazel" || cmd == "bazelisk" {
			for sub < len(words) && strings.HasPrefix(words[sub], "-") {
				sub++
			}
		}
		if sub == len(words) || cmd != "bazel" && cmd != "bazelisk" || words[sub] != "build" && words[sub] != "test" && words[sub] != "run" && words[sub] != "coverage" {
			if !setupCommand(call.Args) {
				head := cmd
				if len(words) > 1 && !strings.HasPrefix(words[1], "-") && fixedWord(call.Args[1]) {
					head += " " + words[1]
				}
				out = append(out, rigFinding{restore(head), "runs a command that no rigSetup entry names and that is no Bazel build, test, run or coverage of this leg's rig"})
			}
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
			case !suiteTest(w):
				out = append(out, rigFinding{restore(w), "runs Bazel on a target that is no suite test of this leg's rig: //<path>/" + rigValue + "/..., or that package's :all or :<name>_test"})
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

// setupCommand says whether a command's first words are a rigSetup entry's.
func setupCommand(args []*syntax.Word) bool {
	for _, e := range rigSetup {
		want := strings.Fields(e.run)
		if len(want) == 0 || len(args) < len(want) {
			continue
		}
		match := true
		for i, w := range want {
			match = match && fixedWord(args[i]) && args[i].Lit() == w
		}
		if match {
			return true
		}
	}
	return false
}

// rigCondition reads the condition of a rig job of ci.yaml.
func rigCondition(g *ciruns.Graph, group []evalAt, jobs map[string]any, id, exempt string) []traced {
	job := ciruns.Map(jobs[id])
	raw := "true"
	if v, has := job["if"]; has {
		raw = condition(v)
	}
	sc := scope{envs: []map[string]any{ciruns.Map(job["env"]), ciruns.Map(g.Doc(ciYAML)["env"])}}
	n, _, err := sc.trace(raw)
	if err != nil {
		// --conditions prints the condition that does not parse as a FAIL.
		return nil
	}
	var out []traced
	fail := func(reason string) {
		out = append(out, traced{"FAIL", "ci.yaml:" + id, exprString(n), reason})
	}
	reach := "reach-" + strings.ToLower(exempt)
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
	if other := namedOther(n, jobs, exempt); other != "" {
		fail("a rig job's condition can be true on a dispatch that names " + other)
	}
	if eval(n, "schedule", nil).truth == 0 {
		fail("a rig job's condition is false on schedule")
	}
	onGroup := false
	for _, at := range group {
		if eval(n, at.event, at.combo).truth != 0 {
			onGroup = true
			break
		}
	}
	if !onGroup {
		fail("a rig job's condition is false on every group-route run")
	}
	return out
}

// namedOther gives the first job of ci.yaml but the named rig job whose named-job dispatch, on
// either ref, can make n true.
func namedOther(n actionlint.ExprNode, jobs map[string]any, exempt string) string {
	for _, other := range sortedMap(jobs) {
		if other == exempt {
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
