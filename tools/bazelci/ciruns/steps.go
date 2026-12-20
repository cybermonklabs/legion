package ciruns

import (
	"fmt"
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
			if strings.Contains(wd, "${{") {
				wd = ""
			}
			w.stepText(run, frame{cwd: strings.TrimRight(wd, "/"), why: "a step of " + src,
				env: merge(wenv, jenv, stringMap(step["env"])), where: src + "#" + id + " / " + name, file: src, line: at(lines[id], i)})
		}
	}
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
