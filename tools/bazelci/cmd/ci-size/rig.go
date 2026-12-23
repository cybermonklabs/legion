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

var rigSetup = []struct{ uses, run, reason string }{
	{uses: "actions/checkout", reason: "checks out the run's head"},
	{uses: "./.github/actions/setup-bazel", reason: "installs Bazel and points it at the remote cache"},
	{uses: "actions/download-artifact", reason: "fetches the image that the counted rig image job built"},
	{run: "set", reason: "sets the shell's options"},
	{run: "docker load", reason: "loads the fetched image into the runner's Docker"},
}

type rigFinding struct{ word, reason string }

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

func rigImageJobs(jobs map[string]any, exempt string) map[string]bool {
	out := map[string]bool{}
	for _, need := range needsOf(ciruns.Map(jobs[exempt])) {
		if need != "gate" && need != "targets" && need != exempt && jobs[need] != nil {
			out[need] = true
		}
	}
	return out
}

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

var rigTarget = regexp.MustCompile(`^//(?:[A-Za-z0-9_.+-]+/)*__GH([0-9]+)__(?:/\.\.\.|:all|:([A-Za-z0-9_.+-]*_test))$`)

var sharedTarget = regexp.MustCompile(`(?i)ci[-_]step|shared[-_]image`)

var rigShells = map[string]bool{"bash": true, "sh": true, "zsh": true, "python": true, "python3": true, "node": true}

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
				break
			}
		}
		return true
	})
	return out
}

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

func rigCondition(g *ciruns.Graph, group []evalAt, jobs map[string]any, id, exempt string) []traced {
	job := ciruns.Map(jobs[id])
	raw := "true"
	if v, has := job["if"]; has {
		raw = condition(v)
	}
	sc := scope{envs: []map[string]any{ciruns.Map(job["env"]), ciruns.Map(g.Doc(ciYAML)["env"])}}
	n, _, err := sc.trace(raw)
	if err != nil {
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

func compactJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
