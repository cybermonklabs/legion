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

const ownCIWorkflowNodesMost = 1 << 16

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
	var kept []ownCIWorkflowJob
	for key, job := range rules.Jobs {
		if job.namedCI(key) {
			kept = append(kept, job)
		}
	}
	if len(kept) != 1 {
		return "", fmt.Errorf("%d jobs named %s, not one", len(kept), mergebot.CICheck)
	}
	rulesCI := kept[0]
	tolerated := ownCITolerated(rulesCI)
	required, mustRun := map[string][]ownCIRequired{}, map[string]bool{}
	var work []ownCIWorkflowStep
	for _, step := range ownCIFlatSteps(rulesCI.Steps) {
		name, named := strings.CutPrefix(step.key(), "name:")
		if !named {
			continue
		}
		must := ownCIAlways(step.If)
		mustRun[name] = mustRun[name] || must
		required[name] = append(required[name], ownCIRequired{optional: !must, always: step.If.Kind != 0})
		if must && !ownCITolerates(step.ContinueOnError) && (step.Run.Kind != 0 || step.Uses.Kind != 0) {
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
		if same, found := rules.Jobs[key]; found && ownCISameName(&same.Name, &candidate.Name) {
			kin = same
			jobAllowed = jobAllowed || ownCITolerates(same.ContinueOnError)
			allowed = slices.Clone(tolerated)
			for _, step := range ownCITolerated(same) {
				if name, named := strings.CutPrefix(step.key(), "name:"); !named || required[name] == nil {
					allowed = append(allowed, step)
				}
			}
		}
		if ownCITolerates(candidate.ContinueOnError) && !jobAllowed {
			return "tolerated_job", nil
		}
		for _, step := range ownCIToleratingSteps(&candidate.tree, map[*yaml.Node]bool{}, nil) {
			if !slices.ContainsFunc(allowed, func(rule ownCIWorkflowStep) bool { return ownCISameNode(&rule.tree, &step.tree) }) {
				return "tolerated_step", nil
			}
		}
		if !ownCIKeepsSteps(kin, candidate, work) {
			return "required_step", nil
		}
	}
	if !named {
		return "workflow_job", nil
	}
	return "", nil
}

// ownCITolerated is each mapping under the job's steps that lets a failure pass, read as the head's
// copy is read (ownCIToleratingSteps), but those whose key a step of the job also holds without
// letting a failure pass. A mapping that is an action's input, and not a step, is read the same way
// on both sides, so it stands in the head's copy as it stands here and matches itself.
func ownCITolerated(job ownCIWorkflowJob) []ownCIWorkflowStep {
	held := map[string]bool{}
	for _, step := range ownCIFlatSteps(job.Steps) {
		if !ownCITolerates(step.ContinueOnError) {
			held[step.key()] = true
		}
	}
	var tolerated []ownCIWorkflowStep
	for _, step := range ownCIToleratingSteps(&job.tree, map[*yaml.Node]bool{}, nil) {
		if key := step.key(); key == "" || !held[key] {
			tolerated = append(tolerated, step)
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
// job with a literal name, or with an if: other than always(), must stand among the head's steps
// under the same key, the same condition and the same shell; one whose if: is other than always()
// must stand there as the same YAML node. The shell is the step's own shell:, else its job's or its
// workflow's defaults: run: shell:, as it is what runs the script: a shell such as true {0} runs
// none, and the step passes. The head may hold steps besides those: a step it adds either runs,
// and fails the job when it fails, or is tolerated, which the tolerance check judges. But a step
// of the head's that holds an if: other than always(), and is not a step the rules' job holds as
// it is, must not do the work of a step that must run (work names those): not the same run and
// uses. Without that, a pull request moves a name: and an if: between two steps, changes no
// script, and leaves the work of a step that must run under a condition that holds nowhere, with
// its name on a step that does something else. The script of a step that must run may change; the
// bot does not judge a script.
func ownCIKeepsSteps(rules, head ownCIWorkflowJob, work []ownCIWorkflowStep) bool {
	held, kept := ownCIFlatSteps(head.Steps), ownCIFlatSteps(rules.Steps)
	keys, conditions, used := make([]string, len(held)), make([]string, len(held)), make([]bool, len(held))
	for i, step := range held {
		keys[i], conditions[i] = step.key(), ownCICondition(step.If)
	}
	for _, step := range kept {
		key, condition, bound := step.key(), ownCICondition(step.If), !ownCIAlways(step.If)
		if !bound && !strings.HasPrefix(key, "name:") {
			continue
		}
		at := -1
		for i := range held {
			if !used[i] && keys[i] == key && conditions[i] == condition && ownCISameNode(&step.Shell, &held[i].Shell) &&
				(!bound || ownCISameNode(&step.tree, &held[i].tree)) {
				at = i
				break
			}
		}
		if at < 0 {
			return false
		}
		used[at] = true
	}
	for i, step := range held {
		if ownCIAlways(step.If) || slices.ContainsFunc(kept, func(rule ownCIWorkflowStep) bool {
			return rule.key() == keys[i] && ownCISameNode(&rule.tree, &step.tree)
		}) {
			continue
		}
		if slices.ContainsFunc(work, func(rule ownCIWorkflowStep) bool {
			return ownCISameNode(&rule.Run, &step.Run) && ownCISameNode(&rule.Uses, &step.Uses)
		}) {
			return false
		}
	}
	return true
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
		shell := ownCIRunShell(&job.Defaults)
		if shell == nil {
			shell = ownCIRunShell(&fields.Defaults)
		}
		if shell != nil {
			ownCIShellDefault(job.Steps, *shell)
		}
	}
	f.Jobs = fields.Jobs
	return nil
}

// ownCIRunShell is the shell a defaults: mapping gives its run steps, or nil where it gives none.
func ownCIRunShell(defaults *yaml.Node) *yaml.Node {
	node := defaults
	for _, key := range []string{"run", "shell"} {
		node = ownCIResolved(node)
		if node.Kind != yaml.MappingNode {
			return nil
		}
		at := slices.IndexFunc(node.Content, func(entry *yaml.Node) bool { text, _ := ownCIScalar(entry); return text == key })
		if at < 0 || at%2 != 0 {
			return nil
		}
		node = node.Content[at+1]
	}
	return node
}

// ownCIShellDefault gives each run step without a shell: of its own the default shell.
func ownCIShellDefault(steps []ownCIWorkflowStep, shell yaml.Node) {
	for i := range steps {
		if steps[i].Run.Kind != 0 && steps[i].Shell.Kind == 0 {
			steps[i].Shell = shell
		}
		ownCIShellDefault(steps[i].Parallel, shell)
	}
}

type ownCIWorkflowJob struct {
	Name            yaml.Node
	ContinueOnError yaml.Node
	Defaults        yaml.Node
	Steps           []ownCIWorkflowStep
	tree            yaml.Node
}

func (j *ownCIWorkflowJob) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		Name            yaml.Node `yaml:"name"`
		ContinueOnError yaml.Node `yaml:"continue-on-error"`
		Defaults        yaml.Node `yaml:"defaults"`
		Steps           yaml.Node `yaml:"steps"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	j.Name, j.ContinueOnError, j.Defaults, j.tree = fields.Name, fields.ContinueOnError, fields.Defaults, fields.Steps
	if fields.Steps.Kind == 0 {
		return nil
	}
	return fields.Steps.Decode(&j.Steps)
}

type ownCIWorkflowStep struct {
	ownCIStepFields
	Parallel []ownCIWorkflowStep
	tree     yaml.Node
}

func (s *ownCIWorkflowStep) UnmarshalYAML(node *yaml.Node) error {
	var fields struct {
		ownCIStepFields `yaml:",inline"`
		Parallel        []ownCIWorkflowStep `yaml:"parallel"`
	}
	if err := node.Decode(&fields); err != nil {
		return err
	}
	s.ownCIStepFields, s.Parallel, s.tree = fields.ownCIStepFields, fields.Parallel, *node
	return nil
}

type ownCIStepFields struct {
	Name            yaml.Node `yaml:"name"`
	ID              yaml.Node `yaml:"id"`
	Uses            yaml.Node `yaml:"uses"`
	Run             yaml.Node `yaml:"run"`
	Shell           yaml.Node `yaml:"shell"`
	If              yaml.Node `yaml:"if"`
	ContinueOnError yaml.Node `yaml:"continue-on-error"`
}

func ownCIFlatSteps(steps []ownCIWorkflowStep) []ownCIWorkflowStep {
	var flat []ownCIWorkflowStep
	var walk func([]ownCIWorkflowStep)
	walk = func(steps []ownCIWorkflowStep) {
		for _, step := range steps {
			flat = append(flat, step)
			walk(step.Parallel)
		}
	}
	walk(steps)
	return flat
}

func ownCIToleratingSteps(node *yaml.Node, seen map[*yaml.Node]bool, found []ownCIWorkflowStep) []ownCIWorkflowStep {
	node = ownCIResolved(node)
	if seen[node] {
		return found
	}
	seen[node] = true
	if node.Kind == yaml.MappingNode {
		tolerates := false
		for i := 0; i+1 < len(node.Content); i += 2 {
			switch key, _ := ownCIScalar(node.Content[i]); key {
			case "continue-on-error":
				tolerates = tolerates || ownCITolerates(*node.Content[i+1])
			case "<<":
				var merged ownCIStepFields
				tolerates = tolerates || node.Decode(&merged) != nil || ownCITolerates(merged.ContinueOnError)
			}
		}
		if tolerates {
			var fields ownCIStepFields
			if node.Decode(&fields) != nil {
				fields = ownCIStepFields{}
			}
			found = append(found, ownCIWorkflowStep{ownCIStepFields: fields, tree: *node})
		}
	}
	for _, child := range node.Content {
		found = ownCIToleratingSteps(child, seen, found)
	}
	return found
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
	var document yaml.Node
	documents := yaml.NewDecoder(bytes.NewReader(text))
	if err := documents.Decode(&document); err != nil {
		return ownCIWorkflowFile{}, fmt.Errorf("%s at %s: %w", path, ref, err)
	}
	if err := documents.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return ownCIWorkflowFile{}, errors.New(path + " at " + ref + " holds more than one YAML document")
	}
	budget := ownCIWorkflowNodesMost
	if err := ownCIBounded(&document, &budget); err != nil {
		return ownCIWorkflowFile{}, fmt.Errorf("%s at %s %w", path, ref, err)
	}
	var file ownCIWorkflowFile
	if err := document.Decode(&file); err != nil {
		return ownCIWorkflowFile{}, fmt.Errorf("%s at %s: %w", path, ref, err)
	}
	if len(file.Jobs) == 0 {
		return ownCIWorkflowFile{}, errors.New(path + " at " + ref + " holds no jobs")
	}
	file.text = text
	return file, nil
}

// ownCIBounded is an error where the tree under node, with its aliases resolved, runs out the
// budget or holds a mapping that repeats a key. A decode of the file builds each node the budget
// counts, alias by alias, so an alias that holds itself, or one that doubles at each of forty
// levels, would take the memory of the pod the bot runs in; and it reports each pair of a key's
// repeats, so a mapping of a thousand repeats of one key would make half a million reports.
func ownCIBounded(node *yaml.Node, budget *int) error {
	node = ownCIResolved(node)
	if *budget--; *budget < 0 {
		return fmt.Errorf("holds more than %d YAML nodes once its aliases are resolved", ownCIWorkflowNodesMost)
	}
	if node.Kind == yaml.MappingNode {
		type key struct {
			kind  yaml.Kind
			value string
		}
		seen := map[key]bool{}
		for i := 0; i+1 < len(node.Content); i += 2 {
			at := key{node.Content[i].Kind, node.Content[i].Value}
			if seen[at] {
				return fmt.Errorf("repeats a mapping key at line %d", node.Content[i].Line)
			}
			seen[at] = true
		}
	}
	for _, child := range node.Content {
		if err := ownCIBounded(child, budget); err != nil {
			return err
		}
	}
	return nil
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
