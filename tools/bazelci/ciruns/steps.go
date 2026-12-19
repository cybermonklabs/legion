package ciruns

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Use is a `uses:` of code of another repository: an action or a reusable workflow, with the ref
// it pins.
type Use struct {
	Ref, Where string
	Workflow   bool
}

// checkoutRefs are the refs at which a checkout of this repository holds the tree the count reads.
var checkoutRefs = map[string]bool{"": true, "${{ github.sha }}": true, "${{ github.event.pull_request.head.sha }}": true,
	"${{ github.event.pull_request.base.sha }}": true, "${{ github.event.merge_group.base_sha }}": true,
	"${{ github.event.merge_group.head_sha }}": true, "${{ github.head_ref }}": true, "${{ github.ref }}": true}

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

// Steps follows the `run:` text of each step of a workflow or an action, and returns its uses of
// other repositories' code.
func (w *Walk) Steps(src string) []Use {
	d := w.g.Doc(src)
	listed := w.listedFor(src)
	saved := w.Listed
	w.Listed = listed
	defer func() { w.Listed = saved }()
	var uses []Use
	base := path.Base(src)
	if strings.HasPrefix(src, ".github/actions/") {
		job := NewJob()
		for i, s := range List(Map(d["runs"])["steps"]) {
			step := Map(s)
			name := Str(step["name"])
			if name == "" {
				name = fmt.Sprint(i + 1)
			}
			where := src + " step " + name
			uses = append(uses, w.uses(step, where, job, false)...)
			if run, ok := step["run"].(string); ok {
				f := frame{cwd: strings.TrimRight(Str(step["working-directory"]), "/"), ctx: []string{dirOf(src)},
					why: "a step of " + src, chain: []string{base}, env: stringMap(step["env"]), where: where, job: job}
				w.Text(run, f)
			}
		}
		return uses
	}
	wenv := stringMap(d["env"])
	jobs := Map(d["jobs"])
	for _, id := range sortedKeys(jobs) {
		j := Map(jobs[id])
		if j == nil {
			continue
		}
		job := NewJob()
		if u := Str(j["uses"]); u != "" && !strings.HasPrefix(u, "./") {
			uses = append(uses, Use{Ref: u, Where: src + "#" + id, Workflow: true})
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
			where := src + "#" + id + " / " + name
			uses = append(uses, w.uses(step, where, job, true)...)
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
			f := frame{cwd: strings.TrimRight(wd, "/"), why: "a step of " + src, chain: []string{base},
				env: merge(wenv, jenv, stringMap(step["env"])), where: where, job: job}
			w.Text(run, f)
		}
	}
	return uses
}

// uses reads a step's `uses:`: a checkout's directory, and code of another repository.
func (w *Walk) uses(step map[string]any, where string, job *Job, workflow bool) []Use {
	u := Str(step["uses"])
	if u == "" || strings.HasPrefix(u, "./") {
		return nil
	}
	with := Map(step["with"])
	if strings.HasPrefix(u, "actions/checkout@") {
		dir := strings.Trim(strings.TrimPrefix(Str(with["path"]), "./"), "/")
		repo, ref := Str(with["repository"]), Str(with["ref"])
		if dir != "" {
			switch {
			case repo != "" && repo != "${{ github.repository }}":
				job.checkouts[dir] = "a checkout of " + repo + ", which the count cannot read"
			case !checkoutRefs[ref]:
				job.checkouts[dir] = "a checkout of this repository at " + ref + ", read as another repository's code"
			default:
				job.checkouts[dir] = ""
			}
		}
	}
	return []Use{{Ref: u, Where: where}}
}

// Thirds holds, for each listed third-party owner, the variables its actions set for their own
// tools.
var Thirds = map[string][]string{}

// listedFor gives the listed variables of a workflow that uses an action of their owner and sets
// none of them itself.
func (w *Walk) listedFor(src string) map[string]bool {
	text := w.g.Text(src)
	out := map[string]bool{}
	for owner, names := range Thirds {
		if !strings.Contains(text, "uses: "+owner+"/") {
			continue
		}
		for _, name := range names {
			if !regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\s*[=:]`).MatchString(text) {
				out[name] = true
			}
		}
	}
	return out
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

// Add records that a file runs for the reason given, and follows it.
func (w *Walk) Add(file, why string) {
	w.add(file, frame{why: why}, nil)
}

// Command follows one command as a step would run it in directory cwd: a test target's command.
func (w *Walk) Command(argv []string, cwd string, env map[string]string, where, why string) {
	if env == nil {
		env = map[string]string{}
	}
	s := &shell{w: w, f: frame{cwd: cwd, why: why, env: env, where: where, job: NewJob()}, funcs: map[string]*syntax.Stmt{},
		assigns: map[string][]source{}, memo: map[string]*value{}, files: map[string]string{}}
	s.command(argv, env, nil)
}
