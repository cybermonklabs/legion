// Package prepush runs, before a push, the checks CI selects for the change: it reads CI's own
// definitions, builds the pull request's context, selects with CI's generated filters and runs
// the selected steps through the shared executor.
package prepush

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// InventoryError is every refusal of the step inventory, one a line.
type InventoryError struct{ Problems []string }

func (e *InventoryError) Error() string {
	return "the CI step inventory is refused:\n" + strings.Join(e.Problems, "\n")
}

// markerPrefix starts the comment line right above a step that classifies it.
const markerPrefix = "# prepush:"

// The events whose runs a pushed head reaches: a workflow that runs on one of them is a root.
var rootEvents = []string{"pull_request", "merge_group"}

// remoteKind is what a remote action is to the prepush command.
type remoteKind string

const (
	// remoteTransport moves files or results between runners or to GitHub: the local command has
	// the tree and keeps its results itself, so only an out-of-scope marker can name one.
	remoteTransport remoteKind = "transport"
	// remotePrepare is a tool setup or an input the command prepares itself, with the exact
	// version or file the step names (internal/run's preparation).
	remotePrepare remoteKind = "preparation"
	// remoteBehavior builds or analyses the product, outside the fast checks.
	remoteBehavior remoteKind = "product behavior"
	// remoteSetup installs a tool a later step runs: preparation alone, never out of scope.
	remoteSetup remoteKind = "tool setup"
)

// remoteActions is every remote action a reachable step may name, by its path without the ref.
// A remote action of no row is refused: the inventory cannot say what it does.
var remoteActions = map[string]remoteKind{
	"actions/checkout":                  remoteTransport,
	"actions/cache/restore":             remoteTransport,
	"actions/cache/save":                remoteTransport,
	"actions/upload-pages-artifact":     remoteTransport,
	"actions/attest-build-provenance":   remoteTransport,
	"actions/upload-artifact":           remotePrepare,
	"actions/download-artifact":         remotePrepare,
	"actions/setup-go":                  remoteSetup,
	"actions/setup-node":                remoteSetup,
	"oven-sh/setup-bun":                 remoteSetup,
	"dorny/paths-filter":                remotePrepare,
	"docker/build-push-action":          remoteBehavior,
	"docker/setup-buildx-action":        remoteBehavior,
	"docker/login-action":               remoteBehavior,
	"github/codeql-action/init":         remoteBehavior,
	"github/codeql-action/autobuild":    remoteBehavior,
	"github/codeql-action/analyze":      remoteBehavior,
	"github/codeql-action/upload-sarif": remoteBehavior,
}

// RemoteAction is the path of a remote `uses:` without its ref, and whether uses names one.
func RemoteAction(uses string) (string, bool) {
	if uses == "" || strings.HasPrefix(uses, "./") || strings.HasPrefix(uses, "docker://") {
		return "", false
	}
	name, _, _ := strings.Cut(uses, "@")
	return name, true
}

// Load reads the CI definitions under root: every workflow a pull request or a merge group
// starts, each reusable workflow and local composite action those reach, and the class of each
// of their steps. Every refusal of the inventory is one line of an *InventoryError: a step with
// no marker or more than one, an unknown class, an out-of-scope marker with no reason, a
// duplicate identity, a remote action of no known kind or of a kind its marker cannot name, and
// an inventory that found no workflow to read.
func Load(ctx context.Context, root string) (run.CIPlan, error) {
	return load(ctx, root, nil)
}

// LoadWithOverlay reads the CI definitions under root, a tree whose definitions carry no
// markers (a CI run's recorded tree, from before them), taking each step's class from overlay's
// same step: the same file, job and name, else the same action, else the same script. A step
// overlay holds no match for is out of scope, and plan.Unclassified names it. A step that does
// carry a marker keeps its own.
func LoadWithOverlay(ctx context.Context, root string, overlay run.CIPlan) (run.CIPlan, error) {
	classes := map[string]run.Marker{}
	for _, s := range overlay.Steps {
		if _, ok := classes[overlayKey(s)]; !ok {
			classes[overlayKey(s)] = s.Marker
		}
	}
	return load(ctx, root, classes)
}

// overlayKey is what matches one step to the same step of another tree.
func overlayKey(s *run.Step) string {
	what := "name:" + s.Name
	switch {
	case s.Name != "":
	case s.Uses != "":
		name, _, _ := strings.Cut(s.Uses, "@")
		what = "uses:" + name
	default:
		sum := sha256.Sum256([]byte(s.Run))
		what = "run:" + hex.EncodeToString(sum[:])
	}
	return s.File + "|" + s.Job + "|" + what
}

func load(ctx context.Context, root string, overlay map[string]run.Marker) (run.CIPlan, error) {
	l := &loader{
		root: root,
		plan: run.CIPlan{
			Root:      root,
			Sources:   map[string]string{},
			Workflows: map[string]*run.Workflow{},
			Actions:   map[string]*run.Action{},
		},
		identities: map[string]bool{},
		overlay:    overlay,
	}
	files, err := filepath.Glob(filepath.Join(root, ".github", "workflows", "*"))
	if err != nil {
		return run.CIPlan{}, err
	}
	slices.Sort(files)
	var roots []string
	for _, f := range files {
		if ext := filepath.Ext(f); ext != ".yaml" && ext != ".yml" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return run.CIPlan{}, err
		}
		rel := ".github/workflows/" + filepath.Base(f)
		doc, err := l.parse(rel)
		if err != nil {
			l.refuse("%s: %v", rel, err)
			continue
		}
		if slices.ContainsFunc(events(mapGet(doc, "on")), func(e string) bool { return slices.Contains(rootEvents, e) }) {
			roots = append(roots, rel)
		}
	}
	if len(roots) == 0 && len(l.problems) == 0 {
		l.refuse("UNKNOWN: no workflow under .github/workflows runs on %s, so the inventory read nothing", strings.Join(rootEvents, " or "))
	}
	for _, rel := range roots {
		if w := l.workflow(rel); w != nil {
			l.plan.Roots = append(l.plan.Roots, w)
		}
	}
	if len(l.problems) > 0 {
		return run.CIPlan{}, &InventoryError{Problems: l.problems}
	}
	if len(l.plan.Steps) == 0 {
		return run.CIPlan{}, &InventoryError{Problems: []string{"UNKNOWN: the reachable workflows hold no step, so the inventory read nothing"}}
	}
	return l.plan, nil
}

type loader struct {
	root       string
	plan       run.CIPlan
	docs       map[string]*yaml.Node
	lines      map[string][]string
	problems   []string
	identities map[string]bool
	// overlay classifies the unmarked steps of LoadWithOverlay's tree.
	overlay map[string]run.Marker
}

func (l *loader) refuse(format string, args ...any) {
	l.problems = append(l.problems, fmt.Sprintf(format, args...))
}

// parse reads the YAML file at the repository path rel once, and its lines, and records its
// digest among the plan's sources.
func (l *loader) parse(rel string) (*yaml.Node, error) {
	if doc, ok := l.docs[rel]; ok {
		return doc, nil
	}
	data, err := os.ReadFile(filepath.Join(l.root, filepath.FromSlash(rel)))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	l.plan.Sources[rel] = hex.EncodeToString(sum[:])
	var file yaml.Node
	if err := yaml.Unmarshal(data, &file); err != nil {
		return nil, err
	}
	if len(file.Content) != 1 || file.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the file holds no YAML mapping")
	}
	if l.docs == nil {
		l.docs = map[string]*yaml.Node{}
		l.lines = map[string][]string{}
	}
	l.docs[rel] = file.Content[0]
	l.lines[rel] = strings.Split(string(data), "\n")
	return file.Content[0], nil
}

// workflow reads the workflow at rel, and every workflow and local action its jobs reach, once.
func (l *loader) workflow(rel string) *run.Workflow {
	if w, ok := l.plan.Workflows[rel]; ok {
		return w
	}
	doc, err := l.parse(rel)
	if err != nil {
		l.refuse("%s: %v", rel, err)
		return nil
	}
	on := mapGet(doc, "on")
	w := &run.Workflow{
		Path:     rel,
		Name:     scalar(mapGet(doc, "name")),
		On:       events(on),
		Triggers: triggers(on),
		Inputs:   inputs(mapGet(mapGet(on, "workflow_call"), "inputs")),
		Env:      stringMap(mapGet(doc, "env")),
		Defaults: defaults(mapGet(doc, "defaults")),
	}
	l.plan.Workflows[rel] = w
	jobs := mapGet(doc, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode {
		l.refuse("%s: the workflow holds no jobs mapping", rel)
		return w
	}
	for i := 0; i+1 < len(jobs.Content); i += 2 {
		w.Jobs = append(w.Jobs, l.job(w, jobs.Content[i].Value, jobs.Content[i+1]))
	}
	return w
}

func (l *loader) job(w *run.Workflow, id string, n *yaml.Node) *run.Job {
	j := &run.Job{
		Workflow:        w,
		ID:              id,
		Name:            scalar(mapGet(n, "name")),
		Line:            n.Line,
		If:              scalar(mapGet(n, "if")),
		Needs:           list(mapGet(n, "needs")),
		RunsOn:          scalarOrYAML(mapGet(n, "runs-on")),
		Env:             stringMap(mapGet(n, "env")),
		Defaults:        defaults(mapGet(n, "defaults")),
		Outputs:         stringMap(mapGet(n, "outputs")),
		ContinueOnError: scalar(mapGet(n, "continue-on-error")),
		TimeoutMinutes:  scalar(mapGet(n, "timeout-minutes")),
		Strategy:        mapGet(n, "strategy"),
		Services:        keys(mapGet(n, "services")),
		Uses:            scalar(mapGet(n, "uses")),
		With:            stringMap(mapGet(n, "with")),
		Secrets:         stringMap(mapGet(n, "secrets")),
		SecretsInherit:  scalar(mapGet(n, "secrets")) == "inherit",
	}
	if c := mapGet(n, "container"); c != nil {
		if c.Kind == yaml.ScalarNode {
			j.Container = c.Value
		} else {
			j.Container = scalar(mapGet(c, "image"))
		}
	}
	if j.Uses != "" {
		called, ok := strings.CutPrefix(j.Uses, "./")
		if !ok {
			l.refuse("%s:%d: job %s calls the remote workflow %s, which the inventory cannot read", w.Path, n.Line, id, j.Uses)
			return j
		}
		j.Called = l.workflow(called)
		return j
	}
	steps := mapGet(n, "steps")
	if steps == nil {
		return j
	}
	for i, s := range steps.Content {
		j.Steps = append(j.Steps, l.step(w.Path, id, i, s))
	}
	l.joined(j)
	return j
}

// joined refuses a job whose run step starts a harness through the pool with no completion
// after it that waits for the pool: a harness's verdict is read only by that wait, so without it
// a failing harness would pass.
func (l *loader) joined(j *run.Job) {
	for i, s := range j.Steps {
		if !strings.Contains(s.Run, "harness-pool.sh start") || !s.Marker.Runs() {
			continue
		}
		waits := slices.ContainsFunc(j.Steps[i+1:], func(w *run.Step) bool {
			return w.Marker.Class == run.ClassCompletion && strings.Contains(w.Run, "harness-pool.sh wait")
		})
		if !waits {
			l.refuse("%s:%d: step %s starts a harness, and no completion step after it in job %s joins the pool", s.File, s.Line, s.Display(), j.ID)
		}
	}
}

// step reads one step of the job job of file (job "" for an action's step), its marker and,
// for a local action, that action.
func (l *loader) step(file, job string, index int, n *yaml.Node) *run.Step {
	s := &run.Step{
		File:             file,
		Line:             n.Line,
		Job:              job,
		Index:            index,
		ID:               scalar(mapGet(n, "id")),
		Name:             scalar(mapGet(n, "name")),
		If:               scalar(mapGet(n, "if")),
		Uses:             scalar(mapGet(n, "uses")),
		With:             stringMap(mapGet(n, "with")),
		Run:              scalar(mapGet(n, "run")),
		Shell:            scalar(mapGet(n, "shell")),
		WorkingDirectory: scalar(mapGet(n, "working-directory")),
		Env:              stringMap(mapGet(n, "env")),
		ContinueOnError:  scalar(mapGet(n, "continue-on-error")),
		TimeoutMinutes:   scalar(mapGet(n, "timeout-minutes")),
	}
	key := s.ID
	if key == "" {
		key = fmt.Sprintf("#%d", index)
	}
	if job != "" {
		key = job + "/" + key
	}
	s.Identity = file + "#" + key
	if l.identities[s.Identity] {
		l.refuse("%s:%d: duplicate identity %s: two steps of one job share an id", file, n.Line, s.Identity)
	}
	l.identities[s.Identity] = true
	l.plan.Steps = append(l.plan.Steps, s)
	l.mark(s, n)
	l.uses(s)
	return s
}

// mark reads the step's marker: the last line of the comment right above it.
func (l *loader) mark(s *run.Step, n *yaml.Node) {
	var markers []string
	for _, line := range strings.Split(n.HeadComment, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), markerPrefix) {
			markers = append(markers, strings.TrimSpace(line))
		}
	}
	comment := strings.Split(n.HeadComment, "\n")
	last := strings.TrimSpace(comment[len(comment)-1])
	at := s.Line - 1
	switch {
	case len(markers) == 0 && l.overlay != nil:
		m, ok := l.overlay[overlayKey(s)]
		if !ok {
			m = run.Marker{Class: run.ClassOutOfScope, Reason: "no step of the marked definitions matches it"}
			l.plan.Unclassified = append(l.plan.Unclassified, s.Identity)
		}
		s.Marker = m
		return
	case len(markers) == 0:
		l.refuse("%s:%d: step %s has no `%s` marker on the line right above it: %s", s.File, s.Line, s.Display(), markerPrefix, markerForm)
		return
	case len(markers) > 1:
		l.refuse("%s:%d: step %s has %d `%s` markers; it takes one: %s", s.File, s.Line, s.Display(), len(markers), markerPrefix, markerForm)
		return
	case !strings.HasPrefix(last, markerPrefix) || at < 1 || strings.TrimSpace(l.lines[s.File][at-1]) != last:
		l.refuse("%s:%d: step %s's `%s` marker is not the line right above it: %s", s.File, s.Line, s.Display(), markerPrefix, markerForm)
		return
	}
	value := strings.TrimSpace(strings.TrimPrefix(last, markerPrefix))
	class, reason, _ := strings.Cut(value, ":")
	s.Marker = run.Marker{Class: run.Class(strings.TrimSpace(class)), Reason: strings.TrimSpace(reason)}
	switch s.Marker.Class {
	case run.ClassCheck, run.ClassPrepare, run.ClassCompletion:
		if s.Marker.Reason != "" {
			l.refuse("%s:%d: step %s is %s, which takes no reason", s.File, at, s.Display(), s.Marker.Class)
		}
	case run.ClassOutOfScope, run.ClassCIOnly:
		if s.Marker.Reason == "" {
			l.refuse("%s:%d: step %s is %s with no reason", s.File, at, s.Display(), s.Marker.Class)
		}
	default:
		l.refuse("%s:%d: step %s has the unknown class %q: %s", s.File, at, s.Display(), string(s.Marker.Class), markerForm)
	}
}

// markerForm is how a refusal says to mark a step.
const markerForm = "add `# prepush: check`, `# prepush: prepare`, `# prepush: completion`, `# prepush: ci-only: <reason>` or `# prepush: out-of-scope: <reason>` on the line right above its `- ` (.github/ci-notes/ci.md, \"Local runs before a push\")"

// uses reads the action a step names: a local composite action, expanded; a remote action,
// held to its kind.
func (l *loader) uses(s *run.Step) {
	if s.Uses == "" {
		return
	}
	if local, ok := strings.CutPrefix(s.Uses, "./"); ok {
		if !strings.HasPrefix(local, ".github/actions/") {
			// An action of another checkout (./base/... is the base tree a step checked out),
			// which this tree does not hold.
			if s.Marker.Runs() {
				l.refuse("%s:%d: step %s calls %s, an action of another checkout, which only an out-of-scope marker can name", s.File, s.Line, s.Display(), s.Uses)
			}
			return
		}
		s.Action = l.action(path.Clean(local))
		return
	}
	name, _ := RemoteAction(s.Uses)
	kind, ok := remoteActions[name]
	switch {
	case !ok:
		l.refuse("%s:%d: step %s: the remote action %s is in no class this command knows", s.File, s.Line, s.Display(), name)
	case s.Marker.Class == "":
	case kind == remoteSetup && s.Marker.Class != run.ClassPrepare:
		l.refuse("%s:%d: step %s: %s is tool setup, which only a prepare marker can name", s.File, s.Line, s.Display(), name)
	case kind == remoteSetup, s.Marker.Class == run.ClassOutOfScope, s.Marker.Class == run.ClassCIOnly:
	case kind == remotePrepare && s.Marker.Class == run.ClassPrepare:
	default:
		l.refuse("%s:%d: step %s: %s is %s, which only an out-of-scope marker can name", s.File, s.Line, s.Display(), name, kind)
	}
}

// action reads the local action at dir once, and the actions its steps reach.
func (l *loader) action(dir string) *run.Action {
	key := "./" + dir
	if a, ok := l.plan.Actions[key]; ok {
		return a
	}
	file := dir + "/action.yml"
	if _, err := os.Stat(filepath.Join(l.root, filepath.FromSlash(file))); err != nil {
		file = dir + "/action.yaml"
	}
	a := &run.Action{Path: key, File: file}
	l.plan.Actions[key] = a
	doc, err := l.parse(file)
	if err != nil {
		l.refuse("%s: %v", file, err)
		return a
	}
	a.Name = scalar(mapGet(doc, "name"))
	a.Inputs = inputs(mapGet(doc, "inputs"))
	a.Outputs = map[string]string{}
	if outs := mapGet(doc, "outputs"); outs != nil {
		for i := 0; i+1 < len(outs.Content); i += 2 {
			a.Outputs[outs.Content[i].Value] = scalar(mapGet(outs.Content[i+1], "value"))
		}
	}
	runs := mapGet(doc, "runs")
	if using := scalar(mapGet(runs, "using")); using != "composite" {
		l.refuse("%s: the action runs %q, and the inventory reads only composite actions", file, using)
		return a
	}
	if steps := mapGet(runs, "steps"); steps != nil {
		for i, s := range steps.Content {
			a.Steps = append(a.Steps, l.step(file, "", i, s))
		}
	}
	return a
}

// mapGet is the value of key in the mapping n, or nil.
func mapGet(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// scalarOrYAML is a scalar's value, or any other node encoded as YAML.
func scalarOrYAML(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	if n.Kind == yaml.ScalarNode {
		return n.Value
	}
	out, err := yaml.Marshal(n)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// stringMap is a mapping's keys to their values, each non-scalar encoded as YAML.
func stringMap(n *yaml.Node) map[string]string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	m := make(map[string]string, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		m[n.Content[i].Value] = scalarOrYAML(n.Content[i+1])
	}
	return m
}

func keys(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var out []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, n.Content[i].Value)
	}
	return out
}

// list is a sequence's scalars, or a single scalar as a list of one.
func list(n *yaml.Node) []string {
	switch {
	case n == nil:
		return nil
	case n.Kind == yaml.ScalarNode:
		return []string{n.Value}
	case n.Kind == yaml.SequenceNode:
		out := make([]string, 0, len(n.Content))
		for _, c := range n.Content {
			out = append(out, c.Value)
		}
		return out
	}
	return nil
}

// events are the names an `on:` holds: a scalar, a sequence or a mapping's keys.
func events(n *yaml.Node) []string {
	if n != nil && n.Kind == yaml.MappingNode {
		return keys(n)
	}
	return list(n)
}

func inputs(n *yaml.Node) map[string]run.Input {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	m := map[string]run.Input{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		v := n.Content[i+1]
		m[n.Content[i].Value] = run.Input{
			Default:  scalar(mapGet(v, "default")),
			Required: scalar(mapGet(v, "required")) == "true",
			Type:     scalar(mapGet(v, "type")),
		}
	}
	return m
}

func defaults(n *yaml.Node) run.Defaults {
	r := mapGet(n, "run")
	return run.Defaults{Shell: scalar(mapGet(r, "shell")), WorkingDirectory: scalar(mapGet(r, "working-directory"))}
}

// triggers is each event's filters in an `on:` mapping.
func triggers(on *yaml.Node) map[string]run.Trigger {
	if on == nil || on.Kind != yaml.MappingNode {
		return nil
	}
	m := map[string]run.Trigger{}
	for i := 0; i+1 < len(on.Content); i += 2 {
		f := on.Content[i+1]
		m[on.Content[i].Value] = run.Trigger{
			Types:          list(mapGet(f, "types")),
			Branches:       list(mapGet(f, "branches")),
			BranchesIgnore: list(mapGet(f, "branches-ignore")),
			Paths:          list(mapGet(f, "paths")),
			PathsIgnore:    list(mapGet(f, "paths-ignore")),
		}
	}
	return m
}
