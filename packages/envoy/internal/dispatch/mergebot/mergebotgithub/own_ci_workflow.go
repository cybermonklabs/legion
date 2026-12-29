package mergebotgithub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const ownCITrustedRef = "HEAD"

const ownCIWorkflowDir = ".github/workflows/"

// ownCIWorkflowNodesMost is the most YAML nodes the reader reads in one copy of the workflow file, its
// aliases resolved and each 64 bytes of a node's text counting as one more node: seven times the
// 2,264 of the largest copy of ci.yaml the default branch has held, and about 30 MB of allocation
// for a copy of that many one-line steps.
const ownCIWorkflowNodesMost = 1 << 14

func (r Reads) ownCIWorkflowFact(ctx context.Context, token, owner, name string, run delivery.FetchedRun, job delivery.FetchedJob, failed string, passing mergebot.OwnCI) (mergebot.OwnCI, error) {
	why, err := r.ownCIWorkflowKept(ctx, token, owner, name, run, job, failed)
	switch {
	case err != nil:
		return ownCIFact(mergebot.OwnCIUnread, run.RunID, "workflow"), err
	case why != "":
		return ownCIFact(mergebot.OwnCINotPassed, run.RunID, why), nil
	}
	return passing, nil
}

func (r Reads) ownCIWorkflowKept(ctx context.Context, token, owner, name string, run delivery.FetchedRun, job delivery.FetchedJob, failed string) (string, error) {
	if !strings.HasPrefix(run.Path, ownCIWorkflowDir) || strings.ContainsAny(run.Path, "@?#") {
		return "", fmt.Errorf("the run's workflow path %q is not a file of %s", run.Path, ownCIWorkflowDir)
	}
	head, err := r.ownCIWorkflowAt(ctx, token, owner, name, run.HeadSHA, run.Path)
	if err != nil {
		return "", err
	}
	trusted, err := r.ownCIWorkflowAt(ctx, token, owner, name, ownCITrustedRef, run.Path)
	if err != nil {
		return "", err
	}
	why, err := ownCIWorkflowBroken(&head, trusted, job.Steps, failed)
	if err != nil {
		return "", fmt.Errorf("the default branch's %s: %w", run.Path, err)
	}
	if why == "" {
		return "", nil
	}
	fork, err := r.client.MergeBase(ctx, token, owner, name, ownCITrustedRef, run.HeadSHA)
	if err != nil {
		return "", err
	}
	forked, err := r.ownCIWorkflowAt(ctx, token, owner, name, fork, run.Path)
	if err != nil {
		return "", err
	}
	var judged *ownCIWorkflowFile
	if !bytes.Equal(head.text, forked.text) {
		judged = &head
	} else if why, _ = ownCIWorkflowBroken(nil, trusted, job.Steps, failed); why == "" {
		return "", nil
	}
	if again, err := ownCIWorkflowBroken(judged, forked, job.Steps, failed); err == nil && again == "" {
		return "", nil
	}
	return why, nil
}

func ownCIWorkflowBroken(head *ownCIWorkflowFile, rules ownCIWorkflowFile, steps []delivery.FetchedStep, failed string) (string, error) {
	var keys []string
	for key, job := range rules.Jobs {
		if job.namedCI(key) {
			keys = append(keys, key)
		}
	}
	if len(keys) != 1 {
		return "", fmt.Errorf("%d jobs named %s, not one", len(keys), mergebot.CICheck)
	}
	rulesKey := keys[0]
	rulesCI := rules.Jobs[rulesKey]
	tolerated := ownCITolerated(rulesCI)
	required, mustRun := map[string][]ownCIRequired{}, map[string]bool{}
	var work []*ownCIWorkflowStep
	for _, step := range ownCIFlatSteps(rulesCI.Steps) {
		name, named := strings.CutPrefix(step.key(), "name:")
		if !named {
			continue
		}
		must := ownCIAlways(step.If)
		mustRun[name] = mustRun[name] || must
		required[name] = append(required[name], ownCIRequired{optional: !must, always: step.If.Kind != 0})
		if must && (step.Run.Kind != 0 || step.Uses.Kind != 0) {
			work = append(work, step)
		}
	}
	for name := range required {
		if !mustRun[name] {
			delete(required, name)
		}
	}
	if !ownCIRequiredListed(steps, required, failed) {
		return "required_step", nil
	}
	if head == nil {
		return "", nil
	}
	named := false
	for _, key := range slices.Sorted(maps.Keys(head.Jobs)) {
		candidate := head.Jobs[key]
		if !candidate.mayBeNamedCI(key) {
			continue
		}
		named = true
		kin, allowed, jobAllowed := rulesCI, tolerated, ownCITolerates(rulesCI.ContinueOnError)
		if same, found := rules.Jobs[key]; found && key != rulesKey && ownCIKin(same, candidate) {
			kin = same
			jobAllowed = jobAllowed || ownCITolerates(same.ContinueOnError)
			allowed = slices.Clone(tolerated)
			for _, rule := range ownCITolerated(same) {
				if name, named := strings.CutPrefix(rule.key, "name:"); !named || required[name] == nil {
					allowed = append(allowed, rule)
				}
			}
		}
		if ownCITolerates(candidate.ContinueOnError) && !jobAllowed {
			return "tolerated_job", nil
		}
		for _, found := range ownCITolerating(candidate) {
			if !slices.ContainsFunc(allowed, found.same) {
				return "tolerated_step", nil
			}
		}
		if ownCICondition(candidate.If) != ownCICondition(kin.If) || !ownCISameNode(&kin.Needs, &candidate.Needs) || !ownCIKeepsSteps(kin, candidate, work) {
			return "required_step", nil
		}
	}
	if !named {
		return "workflow_job", nil
	}
	return "", nil
}

// ownCIKin is whether a head job that may be named ci, other than job ci, is judged against the
// rules' job of the same key instead of job ci: it has the same name text and the same strategy:,
// whose matrix a name expression may read, and its name reads no needs output, which another job's
// steps set. Then GitHub names it in the head as it names it in the rules' copy.
func ownCIKin(rules, head ownCIWorkflowJob) bool {
	text, _ := ownCIScalar(&head.Name)
	return ownCISameName(&rules.Name, &head.Name) && ownCISameNode(&rules.Strategy, &head.Strategy) && !strings.Contains(text, "needs")
}

// ownCITolerance is a mapping under a job's steps that lets a failure pass, with the key it would
// have as a step: a step of the job (step), or a mapping that is not one, such as an action's input
// named continue-on-error.
type ownCITolerance struct {
	node *yaml.Node
	key  string
	step *ownCIWorkflowStep
}

// same is whether the tolerance is the rules' tolerance: both steps, the same step (ownCISameStep),
// or both other mappings, the same YAML node.
func (t ownCITolerance) same(rule ownCITolerance) bool {
	if (t.step == nil) != (rule.step == nil) {
		return false
	}
	if t.step != nil {
		return ownCISameStep(*rule.step, *t.step)
	}
	return ownCISameNode(rule.node, t.node)
}

// ownCITolerating is each mapping under the job's steps that lets a failure pass, wherever an alias
// or a merge key gives it its continue-on-error (ownCIToleratingSteps). The head's copy and the
// rules' copy are read the same way.
func ownCITolerating(job ownCIWorkflowJob) []ownCITolerance {
	flat := ownCIFlatSteps(job.Steps)
	steps := make(map[*yaml.Node]*ownCIWorkflowStep, len(flat))
	for _, step := range flat {
		steps[step.node] = step
	}
	var found []ownCITolerance
	for _, node := range ownCIToleratingSteps(&job.tree, map[*yaml.Node]bool{}, nil) {
		if step := steps[node]; step != nil {
			found = append(found, ownCITolerance{node: node, key: step.key(), step: step})
			continue
		}
		var fields ownCIWorkflowStep
		for _, field := range []struct {
			key  string
			into *yaml.Node
		}{{"name", &fields.Name}, {"id", &fields.ID}, {"uses", &fields.Uses}, {"run", &fields.Run}} {
			if value := ownCIField(node, field.key); value != nil {
				*field.into = *value
			}
		}
		found = append(found, ownCITolerance{node: node, key: fields.key()})
	}
	return found
}

// ownCITolerated is the rules job's tolerating mappings (ownCITolerating), but its steps whose key
// a step of the job also holds without letting a failure pass.
func ownCITolerated(job ownCIWorkflowJob) []ownCITolerance {
	held := map[string]bool{}
	for _, step := range ownCIFlatSteps(job.Steps) {
		if !ownCITolerates(step.ContinueOnError) {
			held[step.key()] = true
		}
	}
	var tolerated []ownCITolerance
	for _, rule := range ownCITolerating(job) {
		if rule.step == nil || rule.key == "" || !held[rule.key] {
			tolerated = append(tolerated, rule)
		}
	}
	return tolerated
}

type ownCIRequired struct {
	optional bool
	always   bool
}

func ownCIRequiredListed(steps []delivery.FetchedStep, required map[string][]ownCIRequired, failed string) bool {
	failedAt := -1
	if failed != "" {
		failedAt = slices.IndexFunc(steps, func(step delivery.FetchedStep) bool {
			return step.Name == failed && step.Conclusion != nil && *step.Conclusion != "success" && *step.Conclusion != "skipped"
		})
	}
	for name, needs := range required {
		found := 0
		for i, step := range steps {
			if step.Name != name {
				continue
			}
			if found == len(needs) || step.Conclusion == nil {
				return false
			}
			need := needs[found]
			found++
			switch conclusion := *step.Conclusion; {
			case conclusion == "success":
			case i == failedAt:
			case conclusion == "skipped" && need.optional:
			case conclusion == "skipped" && failedAt >= 0 && i > failedAt && !need.always:
			default:
				return false
			}
		}
		if found != len(needs) {
			return false
		}
	}
	return true
}

// ownCIKeepsSteps is whether the head's job keeps the steps of the rules' job. A step of the rules'
// job that lets a failure pass, or whose if: is other than always(), with a name or not, must stand
// among the head's steps as the same step (ownCISameStep). A step with a literal name and no if:
// other than always(), one that must run, must stand there under the same name, the same if: text,
// and the same shell and working directory (its own shell: and working-directory:, else its job's
// or its workflow's defaults: run:), since those are where and by what its script runs: a shell
// such as true {0} runs none, and the step passes, and another directory runs another script.
//
// The head may hold steps besides those: a step it adds either runs, and fails the job when it
// fails, or is tolerated, which the tolerance check judges. But a step of the head's that does the
// work of a step that must run (work names those: the same run, uses and with) must run as that
// step runs: with no if: other than always(), the same shell and working directory, and no
// tolerance that step lacks. Only the step that stands for a rules step that lets a failure pass,
// or one with an if:, is spared, as it is that step. Without that, a pull request moves name:,
// if:, shell:, working-directory: or continue-on-error: lines between two steps, changes no
// script, and leaves the work of a step that must run skipped, tolerated, run by no shell or run
// in another directory, with its name on a step that does something else. What a step that must
// run does there (its script, action, inputs and environment) may change; the bot does not judge
// it.
func ownCIKeepsSteps(rules, head ownCIWorkflowJob, work []*ownCIWorkflowStep) bool {
	held, kept := ownCIFlatSteps(head.Steps), ownCIFlatSteps(rules.Steps)
	keys, conditions := make([]string, len(held)), make([]string, len(held))
	used, spared := make([]bool, len(held)), make([]bool, len(held))
	for i, step := range held {
		keys[i], conditions[i] = step.key(), ownCICondition(step.If)
	}
	for _, step := range kept {
		key, condition := step.key(), ownCICondition(step.If)
		whole := !ownCIAlways(step.If) || ownCITolerates(step.ContinueOnError)
		if !whole && !strings.HasPrefix(key, "name:") {
			continue
		}
		at := -1
		for i := range held {
			if used[i] || keys[i] != key || conditions[i] != condition {
				continue
			}
			if whole && ownCISameStep(*step, *held[i]) || !whole && ownCISameNode(&step.Shell, &held[i].Shell) && ownCISameNode(&step.Dir, &held[i].Dir) {
				at = i
				break
			}
		}
		if at < 0 {
			return false
		}
		used[at], spared[at] = true, whole
	}
	for i, step := range held {
		if spared[i] {
			continue
		}
		for _, rule := range work {
			if !ownCISameNode(&rule.Run, &step.Run) || !ownCISameNode(&rule.Uses, &step.Uses) || !ownCISameNode(&rule.With, &step.With) {
				continue
			}
			if !ownCIAlways(step.If) || !ownCISameNode(&rule.Shell, &step.Shell) || !ownCISameNode(&rule.Dir, &step.Dir) ||
				ownCITolerates(step.ContinueOnError) && !ownCITolerates(rule.ContinueOnError) {
				return false
			}
		}
	}
	return true
}

// ownCISameStep is whether two steps are the same step: the same YAML node, and the same shell and
// working directory, which a step without its own takes from its job's or its workflow's defaults:.
func ownCISameStep(rules, head ownCIWorkflowStep) bool {
	return ownCISameNode(rules.node, head.node) && ownCISameNode(&rules.Shell, &head.Shell) && ownCISameNode(&rules.Dir, &head.Dir)
}

// ownCISameNode is whether two YAML trees are the same: the same kinds and values, in the same
// order, aliases resolved, and comments, quoting and tags aside. A copy that ownCIWorkflowAt read
// holds no alias that holds itself and no more than its budget of nodes, so the walk ends.
func ownCISameNode(rules, head *yaml.Node) bool {
	rules, head = ownCIResolved(rules), ownCIResolved(head)
	if rules.Kind != head.Kind || rules.Value != head.Value || len(rules.Content) != len(head.Content) {
		return false
	}
	for i := range rules.Content {
		if !ownCISameNode(rules.Content[i], head.Content[i]) {
			return false
		}
	}
	return true
}

func ownCICondition(node yaml.Node) string {
	if node.Kind == 0 {
		return ""
	}
	text, scalar := ownCIScalar(&node)
	if !scalar {
		return "\x00"
	}
	text = strings.TrimSpace(text)
	if inner, wrapped := strings.CutPrefix(text, "${{"); wrapped {
		if inner, closed := strings.CutSuffix(inner, "}}"); closed {
			text = strings.TrimSpace(inner)
		}
	}
	return text
}

func ownCIAlways(node yaml.Node) bool {
	return node.Kind == 0 || ownCICondition(node) == "always()"
}

type ownCIWorkflowFile struct {
	Jobs map[string]ownCIWorkflowJob
	text []byte
}

func (f *ownCIWorkflowFile) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		Jobs     map[string]ownCIWorkflowJob `yaml:"jobs"`
		Defaults yaml.Node                   `yaml:"defaults"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	for _, job := range fields.Jobs {
		shell, dir := ownCIRunDefault(&job.Defaults, "shell"), ownCIRunDefault(&job.Defaults, "working-directory")
		if shell == nil {
			shell = ownCIRunDefault(&fields.Defaults, "shell")
		}
		if dir == nil {
			dir = ownCIRunDefault(&fields.Defaults, "working-directory")
		}
		ownCIRunDefaults(job.Steps, shell, dir)
	}
	f.Jobs = fields.Jobs
	return nil
}

// ownCIRunDefault is the value a defaults: mapping gives its run steps for a key, or nil where it
// gives none.
func ownCIRunDefault(defaults *yaml.Node, key string) *yaml.Node {
	if run := ownCIField(defaults, "run"); run != nil {
		return ownCIField(run, key)
	}
	return nil
}

// ownCIField is the value of a key of a mapping node, or nil where it is not a mapping or lacks
// the key.
func ownCIField(node *yaml.Node, key string) *yaml.Node {
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if text, scalar := ownCIScalar(node.Content[i]); scalar && text == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// ownCIRunDefaults gives each run step without a shell: or a working-directory: of its own the
// default one.
func ownCIRunDefaults(steps []ownCIWorkflowStep, shell, dir *yaml.Node) {
	for i := range steps {
		if steps[i].Run.Kind != 0 && steps[i].Shell.Kind == 0 && shell != nil {
			steps[i].Shell = *shell
		}
		if steps[i].Run.Kind != 0 && steps[i].Dir.Kind == 0 && dir != nil {
			steps[i].Dir = *dir
		}
		ownCIRunDefaults(steps[i].Parallel, shell, dir)
	}
}

type ownCIWorkflowJob struct {
	Name            yaml.Node
	If              yaml.Node
	Needs           yaml.Node
	Strategy        yaml.Node
	ContinueOnError yaml.Node
	Defaults        yaml.Node
	Steps           []ownCIWorkflowStep
	tree            yaml.Node
}

func (j *ownCIWorkflowJob) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		Name            yaml.Node `yaml:"name"`
		If              yaml.Node `yaml:"if"`
		Needs           yaml.Node `yaml:"needs"`
		Strategy        yaml.Node `yaml:"strategy"`
		ContinueOnError yaml.Node `yaml:"continue-on-error"`
		Defaults        yaml.Node `yaml:"defaults"`
		Steps           yaml.Node `yaml:"steps"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	j.Name, j.If, j.Needs, j.Strategy = fields.Name, fields.If, fields.Needs, fields.Strategy
	j.ContinueOnError, j.Defaults, j.tree = fields.ContinueOnError, fields.Defaults, fields.Steps
	if fields.Steps.Kind == 0 {
		return nil
	}
	return fields.Steps.Decode(&j.Steps)
}

type ownCIWorkflowStep struct {
	ownCIStepFields
	Parallel []ownCIWorkflowStep
	node     *yaml.Node
}

func (s *ownCIWorkflowStep) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		ownCIStepFields `yaml:",inline"`
		Parallel        []ownCIWorkflowStep `yaml:"parallel"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	s.ownCIStepFields, s.Parallel, s.node = fields.ownCIStepFields, fields.Parallel, ownCIResolved(node)
	return nil
}

type ownCIStepFields struct {
	Name            yaml.Node `yaml:"name"`
	ID              yaml.Node `yaml:"id"`
	Uses            yaml.Node `yaml:"uses"`
	Run             yaml.Node `yaml:"run"`
	With            yaml.Node `yaml:"with"`
	Shell           yaml.Node `yaml:"shell"`
	Dir             yaml.Node `yaml:"working-directory"`
	If              yaml.Node `yaml:"if"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
}

// ownCIFlatSteps is each step of a job, the steps under a parallel: step included, in the order the
// file holds them. It is a list of pointers into the decoded file, so that a job of thousands of
// steps costs a pointer each time the reader walks it, not a copy of each step.
func ownCIFlatSteps(steps []ownCIWorkflowStep) []*ownCIWorkflowStep {
	var flat []*ownCIWorkflowStep
	var walk func([]ownCIWorkflowStep)
	walk = func(steps []ownCIWorkflowStep) {
		for i := range steps {
			flat = append(flat, &steps[i])
			walk(steps[i].Parallel)
		}
	}
	walk(steps)
	return flat
}

func ownCIToleratingSteps(node *yaml.Node, seen map[*yaml.Node]bool, found []*yaml.Node) []*yaml.Node {
	node = ownCIResolved(node)
	if seen[node] {
		return found
	}
	seen[node] = true
	if node.Kind == yaml.MappingNode && ownCIMappingTolerates(node, map[*yaml.Node]bool{}) {
		found = append(found, node)
	}
	for _, child := range node.Content {
		found = ownCIToleratingSteps(child, seen, found)
	}
	return found
}

// ownCIMappingTolerates is whether a mapping lets a failure pass, by a continue-on-error of its own
// or of a mapping that a merge key gives it. A merge key whose value is not a mapping or a list of
// mappings counts as one that does, as a decode of it fails. It reads the keys and decodes nothing,
// so its work is the mapping's size.
func ownCIMappingTolerates(node *yaml.Node, seen map[*yaml.Node]bool) bool {
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode {
		return true
	}
	if seen[node] {
		return false
	}
	seen[node] = true
	for i := 0; i+1 < len(node.Content); i += 2 {
		switch key, _ := ownCIScalar(node.Content[i]); key {
		case "continue-on-error":
			if ownCITolerates(*node.Content[i+1]) {
				return true
			}
		case "<<":
			merged := ownCIResolved(node.Content[i+1])
			items := []*yaml.Node{merged}
			if merged.Kind == yaml.SequenceNode {
				items = merged.Content
			}
			for _, item := range items {
				if ownCIMappingTolerates(item, seen) {
					return true
				}
			}
		}
	}
	return false
}

func ownCISameName(a, b *yaml.Node) bool {
	if a.Kind == 0 || b.Kind == 0 {
		return a.Kind == b.Kind
	}
	x, scalarX := ownCIScalar(a)
	y, scalarY := ownCIScalar(b)
	return scalarX && scalarY && x == y
}

func (r Reads) ownCIWorkflowAt(ctx context.Context, token, owner, name, ref, path string) (ownCIWorkflowFile, error) {
	text, err := r.client.File(ctx, token, owner, name, ref, path)
	if err != nil {
		return ownCIWorkflowFile{}, err
	}
	file, err := ownCIWorkflowRead(text)
	if err != nil {
		return ownCIWorkflowFile{}, fmt.Errorf("%s at %s: %w", path, ref, err)
	}
	return file, nil
}

// ownCIWorkflowRead reads a copy of the workflow file. It walks the file's nodes before the typed
// decode, which would otherwise build each node of an alias that holds itself or that doubles at
// each of forty levels, and report each pair of a mapping's repeated keys.
func ownCIWorkflowRead(text []byte) (ownCIWorkflowFile, error) {
	var document yaml.Node
	documents := yaml.NewDecoder(bytes.NewReader(text))
	if err := documents.Decode(&document); err != nil {
		return ownCIWorkflowFile{}, err
	}
	if err := documents.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return ownCIWorkflowFile{}, errors.New("it holds more than one YAML document")
	}
	budget := ownCIWorkflowNodesMost
	if !ownCIWithinBudget(&document, &budget) {
		return ownCIWorkflowFile{}, fmt.Errorf("it holds more than %d YAML nodes once its aliases are resolved, each 64 bytes of text counting as one more", ownCIWorkflowNodesMost)
	}
	if err := ownCIRepeatedKey(&document); err != nil {
		return ownCIWorkflowFile{}, err
	}
	var file ownCIWorkflowFile
	if err := document.Decode(&file); err != nil {
		return ownCIWorkflowFile{}, err
	}
	if len(file.Jobs) == 0 {
		return ownCIWorkflowFile{}, errors.New("it holds no jobs")
	}
	file.text = text
	return file, nil
}

// ownCIWithinBudget is whether the tree under node, with its aliases resolved, is within budget:
// one for each node, and one more for each 64 bytes of its text, so that a long script that a
// thousand aliases repeat counts as what the reader would compare.
func ownCIWithinBudget(node *yaml.Node, budget *int) bool {
	node = ownCIResolved(node)
	if *budget -= 1 + len(node.Value)/64; *budget < 0 {
		return false
	}
	for _, child := range node.Content {
		if !ownCIWithinBudget(child, budget) {
			return false
		}
	}
	return true
}

// ownCIRepeatedKey is an error where a mapping that the typed decode reads repeats a key: the
// file's own mapping, its jobs:, each job, each step and parallel: step under a job's steps:, and
// each mapping that a merge key gives one of those. The decode refuses such a file too, after it
// reports each pair of the mapping's repeats, so that two thousand repeats of one key take hundreds
// of megabytes; refusing it first changes no answer. It refuses a repeat in the workflow's and each
// job's defaults: and defaults: run: too, whose shell: and working-directory: the reader takes
// (ownCIRunDefault), as the reader cannot tell which of two GitHub would take. A repeat in another
// mapping the decode does not read, such as a step's env:, is GitHub's to judge, and GitHub runs
// such a file.
func ownCIRepeatedKey(document *yaml.Node) error {
	root := ownCIResolved(document)
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = ownCIResolved(root.Content[0])
	}
	seen := map[*yaml.Node]bool{}
	if err := ownCIUniqueKeys(root, seen); err != nil {
		return err
	}
	if err := ownCIUniqueDefaults(root, seen); err != nil {
		return err
	}
	for _, jobs := range ownCIValues(root, "jobs") {
		if err := ownCIUniqueKeys(jobs, seen); err != nil {
			return err
		}
		if jobs = ownCIResolved(jobs); jobs.Kind != yaml.MappingNode {
			continue
		}
		for i := 1; i < len(jobs.Content); i += 2 {
			if err := ownCIUniqueKeys(jobs.Content[i], seen); err != nil {
				return err
			}
			if err := ownCIUniqueDefaults(jobs.Content[i], seen); err != nil {
				return err
			}
			for _, steps := range ownCIValues(jobs.Content[i], "steps") {
				if err := ownCIUniqueSteps(steps, seen); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ownCIUniqueDefaults is an error where a mapping's defaults:, or the run: under it, repeats a key.
func ownCIUniqueDefaults(node *yaml.Node, seen map[*yaml.Node]bool) error {
	for _, defaults := range ownCIValues(node, "defaults") {
		if err := ownCIUniqueKeys(defaults, seen); err != nil {
			return err
		}
		for _, run := range ownCIValues(defaults, "run") {
			if err := ownCIUniqueKeys(run, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func ownCIUniqueSteps(steps *yaml.Node, seen map[*yaml.Node]bool) error {
	if steps = ownCIResolved(steps); steps.Kind != yaml.SequenceNode {
		return nil
	}
	for _, step := range steps.Content {
		if err := ownCIUniqueKeys(step, seen); err != nil {
			return err
		}
		for _, group := range ownCIValues(step, "parallel") {
			if err := ownCIUniqueSteps(group, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownCIUniqueKeys is an error where the mapping, or a mapping that one of its merge keys gives it,
// repeats a key: the same kind and text, as the decode compares keys, but with an alias key
// resolved, which the decode does not resolve before it compares and then reads as its target.
func ownCIUniqueKeys(node *yaml.Node, seen map[*yaml.Node]bool) error {
	node = ownCIResolved(node)
	if node.Kind != yaml.MappingNode || seen[node] {
		return nil
	}
	seen[node] = true
	type key struct {
		kind  yaml.Kind
		value string
	}
	keys := map[key]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		resolved := ownCIResolved(node.Content[i])
		at := key{resolved.Kind, resolved.Value}
		if keys[at] {
			return fmt.Errorf("it repeats the key %q at line %d", resolved.Value, node.Content[i].Line)
		}
		keys[at] = true
	}
	for _, merged := range ownCIMerged(node) {
		if err := ownCIUniqueKeys(merged, seen); err != nil {
			return err
		}
	}
	return nil
}

// ownCIValues is the values of a key of a mapping and of the mappings its merge keys give it.
func ownCIValues(node *yaml.Node, key string) []*yaml.Node {
	var values []*yaml.Node
	var walk func(*yaml.Node, map[*yaml.Node]bool)
	walk = func(node *yaml.Node, seen map[*yaml.Node]bool) {
		if node = ownCIResolved(node); node.Kind != yaml.MappingNode || seen[node] {
			return
		}
		seen[node] = true
		for i := 0; i+1 < len(node.Content); i += 2 {
			if text, scalar := ownCIScalar(node.Content[i]); scalar && text == key {
				values = append(values, node.Content[i+1])
			}
		}
		for _, merged := range ownCIMerged(node) {
			walk(merged, seen)
		}
	}
	walk(node, map[*yaml.Node]bool{})
	return values
}

// ownCIMerged is the mappings that a mapping's merge keys give it.
func ownCIMerged(node *yaml.Node) []*yaml.Node {
	var merged []*yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		if text, scalar := ownCIScalar(node.Content[i]); !scalar || text != "<<" {
			continue
		}
		value := ownCIResolved(node.Content[i+1])
		if value.Kind == yaml.SequenceNode {
			merged = append(merged, value.Content...)
		} else {
			merged = append(merged, value)
		}
	}
	return merged
}

func ownCIResolved(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

func ownCIScalar(node *yaml.Node) (string, bool) {
	node = ownCIResolved(node)
	if node.Kind != yaml.ScalarNode || node.Tag == "!!null" {
		return "", false
	}
	return node.Value, true
}

func ownCIText(node *yaml.Node) (string, bool) {
	text, scalar := ownCIScalar(node)
	if !scalar || strings.Contains(text, "${{") {
		return "", false
	}
	return text, true
}

func ownCITolerates(node yaml.Node) bool {
	if node.Kind == 0 {
		return false
	}
	resolved := ownCIResolved(&node)
	var value bool
	return resolved.Kind != yaml.ScalarNode || resolved.Tag != "!!bool" || resolved.Decode(&value) != nil || value
}

func (j ownCIWorkflowJob) namedCI(key string) bool {
	if name, literal := ownCIText(&j.Name); literal {
		return name == mergebot.CICheck
	}
	return key == mergebot.CICheck
}

func (j ownCIWorkflowJob) mayBeNamedCI(key string) bool {
	if j.namedCI(key) {
		return true
	}
	if j.Name.Kind == 0 {
		return false
	}
	text, scalar := ownCIScalar(&j.Name)
	start, end := strings.Index(text, "${{"), strings.LastIndex(text, "}}")
	if !scalar || start < 0 {
		return !scalar || strings.TrimSpace(text) == mergebot.CICheck
	}
	prefix, suffix := strings.TrimLeft(text[:start], " \t"), ""
	if end > start {
		suffix = strings.TrimRight(text[end+2:], " \t")
	}
	ci := mergebot.CICheck
	return len(prefix)+len(suffix) <= len(ci) && strings.HasPrefix(ci, prefix) && strings.HasSuffix(ci, suffix)
}

func (s ownCIWorkflowStep) key() string {
	if s.Name.Kind != 0 {
		if name, literal := ownCIText(&s.Name); literal {
			return "name:" + name
		}
		return ""
	}
	for _, field := range []struct {
		prefix string
		node   *yaml.Node
	}{{"id:", &s.ID}, {"uses:", &s.Uses}, {"run:", &s.Run}} {
		if field.node.Kind != 0 {
			if text, scalar := ownCIScalar(field.node); scalar {
				return field.prefix + text
			}
			return ""
		}
	}
	return ""
}
