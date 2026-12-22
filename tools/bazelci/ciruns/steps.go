package ciruns

import (
	"fmt"
	"maps"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func stringMap(v any) map[string]string {
	out := map[string]string{}
	for k, x := range Map(v) {
		out[k] = Str(x)
	}
	return out
}

func merge(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// Steps follows the `run:` text of each step of a workflow or an action.
func (w *Walk) Steps(src string) {
	d := w.g.Doc(src)
	lines := w.g.runLines(src)
	if strings.HasPrefix(src, ".github/actions/") {
		for i, s := range List(Map(d["runs"])["steps"]) {
			step := Map(s)
			name := Str(step["name"])
			if name == "" {
				name = fmt.Sprint(i + 1)
			}
			if run, ok := step["run"].(string); ok {
				w.stepText(run, frame{cwd: strings.TrimRight(Str(step["working-directory"]), "/"), ctx: []string{dirOf(src)},
					why: "a step of " + src, env: stringMap(step["env"]), where: src + " step " + name, file: src, line: at(lines[""], i)})
			}
		}
		return
	}
	wenv := stringMap(d["env"])
	jobs := Map(d["jobs"])
	for _, id := range sortedKeys(jobs) {
		j := Map(jobs[id])
		if j == nil {
			continue
		}
		jwd := Str(Map(Map(j["defaults"])["run"])["working-directory"])
		jenv := stringMap(j["env"])
		legs := []map[string]any{nil}
		if m := Map(j["strategy"])["matrix"]; m != nil && !HoldsExpr(m) {
			if l, ok := MatrixLegs(Map(m)); ok && len(l) > 0 {
				legs = l
			}
		}
		for i, s := range List(j["steps"]) {
			step := Map(s)
			if step == nil {
				continue
			}
			name := Str(step["name"])
			if name == "" {
				name = fmt.Sprintf("step %d", i+1)
			}
			run, ok := step["run"].(string)
			if !ok {
				continue
			}
			wd := Str(step["working-directory"])
			if wd == "" {
				wd = jwd
			}
			env := merge(wenv, jenv, stringMap(step["env"]))
			stepLegs := []map[string]any{nil}
			if readsLeg(run, name, wd, env) {
				stepLegs = legs
			}
			for _, leg := range stepLegs {
				legEnv := make(map[string]string, len(env))
				for k, v := range env {
					legEnv[k] = legText(v, leg)
				}
				lwd := legText(wd, leg)
				if strings.Contains(lwd, "${{") {
					lwd = ""
				}
				w.stepText(legText(run, leg), frame{cwd: strings.TrimRight(lwd, "/"), why: "a step of " + src,
					env: legEnv, where: src + "#" + id + " / " + legText(name, leg), file: src, line: at(lines[id], i)})
			}
		}
	}
}

// legExpr is an expression that reads one value of the matrix and nothing else.
var legExpr = regexp.MustCompile(`(?i)\$\{\{[ \t]*matrix\.([a-z_][a-z0-9_-]*)[ \t]*\}\}`)

// readsLeg says whether a step's text, name, directory or env reads a value of the matrix.
func readsLeg(run, name, wd string, env map[string]string) bool {
	if legExpr.MatchString(run) || legExpr.MatchString(name) || legExpr.MatchString(wd) {
		return true
	}
	for _, v := range env {
		if legExpr.MatchString(v) {
			return true
		}
	}
	return false
}

// legText puts one leg's value in place of each expression of t that reads a scalar value of the
// matrix, as GitHub does before the shell reads the text; any other expression stays.
func legText(t string, leg map[string]any) string {
	if leg == nil {
		return t
	}
	return legExpr.ReplaceAllStringFunc(t, func(e string) string {
		key := legExpr.FindStringSubmatch(e)[1]
		for k, v := range leg {
			if strings.EqualFold(k, key) {
				switch v.(type) {
				case string, int, float64, bool:
					return fmt.Sprint(v)
				}
			}
		}
		return e
	})
}

// HoldsExpr says whether a YAML value holds ${{ }} anywhere in it.
func HoldsExpr(v any) bool {
	switch x := v.(type) {
	case string:
		return strings.Contains(x, "${{")
	case []any:
		for _, e := range x {
			if HoldsExpr(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range x {
			if HoldsExpr(e) {
				return true
			}
		}
	}
	return false
}

// MatrixLegs gives the legs of a literal matrix, each as its values, as GitHub expands it: each
// combination of its axes but those an exclude entry matches, with each include entry added. ok is
// false where include or exclude is not a list of objects.
func MatrixLegs(axes map[string]any) (legs []map[string]any, ok bool) {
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
	for _, key := range sortedKeys(axes) {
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

func at(list []int, i int) int {
	if i < len(list) {
		return list[i]
	}
	return 0
}

// Followed says whether the walk followed a file as a script.
func (w *Walk) Followed(file string) bool {
	for k := range w.seen {
		if strings.HasPrefix(k, "script\x00"+file+"\x00") {
			return true
		}
	}
	return false
}

// Add follows a file for the reason given.
func (w *Walk) Add(file, why string) {
	w.add(file, frame{why: why}, nil)
}

// Command follows one command as a step would run it in directory cwd: a test target's command.
func (w *Walk) Command(argv []string, cwd string, env map[string]string, where, why string) {
	if env == nil {
		env = map[string]string{}
	}
	s := &shell{w: w, f: frame{cwd: cwd, why: why, env: env, where: where, file: where}, funcs: map[string]*syntax.Stmt{},
		assigns: map[string][]source{}, memo: map[string]*value{}, files: map[string]string{}, vals: map[string]*value{}}
	s.command(argv, env, nil)
}
