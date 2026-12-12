package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// startHeadHeldBackPath is the hold policy of the work before the cut. It is read at the start head
// alone (readStartHead, through show), where the file exists; the cut's tree holds no such file.
const startHeadHeldBackPath = ".github/ci/pull-request-held-back.json"

// placementCallers are the start head's callers whose work ran in the merge group as a placement,
// not a hold: the two dispatch-two-builds jobs, and worker-image, the image job of the suite whose
// tests need an image built at the head. Their targets keep that place through the tag
// merge-group-placement, which needs no hold, so none of their owners is held.
var placementCallers = []string{"dispatch-two-builds", "worker-image"}

// owner is one entry of the start head's configured plan that ran a target, and whether a hold kept
// pull requests from running it (a placement is no hold). A held owner names its hold as the hold
// policy names the held work: <caller>, <caller>/<job> or <caller>/<job>/<leg>, the leg its matrix
// value written as a string; --pre-hold-readings gives each hold's reading under that name.
type owner struct {
	Caller string `json:"caller"`
	Unit   string `json:"unit"`
	Leg    int    `json:"leg"`
	Held   bool   `json:"held"`
	Hold   string `json:"hold,omitempty"`
	Why    string `json:"why"`
}

type planEntry struct {
	Caller   string         `json:"caller"`
	Unit     string         `json:"unit"`
	Leg      int            `json:"leg"`
	Workflow string         `json:"workflow"`
	Job      string         `json:"job"`
	Matrix   map[string]any `json:"matrix"`
	Selected bool           `json:"selected"`
	Groups   []struct {
		LabelsFile string `json:"labels_file"`
	} `json:"groups"`
}

type configuredPlan struct {
	Head    string      `json:"head"`
	Entries []planEntry `json:"entries"`
}

// startHead is the placement every target's work had at the cut's start head.
type startHead struct {
	// owners holds each target's owners; entries holds every owner, for --replaces.
	owners  map[string][]owner
	entries []owner
	// readings holds the reading in seconds the start head's hold policy gives each hold, by the
	// hold's name, where the policy is of the form that carries readings.
	readings map[string]float64
}

type workflowFile struct {
	Jobs map[string]struct {
		If any `yaml:"if"`
	} `yaml:"jobs"`
}

// readStartHead reads the configured plan the start head's bazel-shards wrote, and the start
// head's own hold policy and workflows through show.
func readStartHead(planPath, sha string, show func(path string) ([]byte, error)) (*startHead, error) {
	data, err := os.ReadFile(planPath)
	if err != nil {
		return nil, err
	}
	var plan configuredPlan
	if err := json.Unmarshal(data, &plan); err != nil {
		return nil, fmt.Errorf("%s: %w", planPath, err)
	}
	if plan.Head != sha {
		return nil, fmt.Errorf("%s is the configured plan of %q, not of the start head %s", planPath, plan.Head, sha)
	}
	raw, err := show(startHeadHeldBackPath)
	if err != nil {
		return nil, err
	}
	var policy map[string]json.RawMessage
	if err := json.Unmarshal(raw, &policy); err != nil {
		return nil, fmt.Errorf("%s at %s: %w", startHeadHeldBackPath, sha, err)
	}
	workflows := map[string]*workflowFile{}
	workflow := func(path string) (*workflowFile, error) {
		if w, ok := workflows[path]; ok {
			return w, nil
		}
		text, err := show(path)
		if err != nil {
			return nil, err
		}
		w := &workflowFile{}
		if err := yaml.Unmarshal(text, w); err != nil {
			return nil, fmt.Errorf("%s at %s: %w", path, sha, err)
		}
		workflows[path] = w
		return w, nil
	}
	head := &startHead{owners: map[string][]owner{}, readings: map[string]float64{}}
	for _, e := range plan.Entries {
		if !e.Selected {
			continue
		}
		p, err := entryHeld(e, policy, workflow)
		if err != nil {
			return nil, err
		}
		if p.seconds != nil {
			head.readings[p.hold] = *p.seconds
		}
		o := owner{Caller: e.Caller, Unit: e.Unit, Leg: e.Leg, Held: p.held, Hold: p.hold, Why: p.why}
		head.entries = append(head.entries, o)
		for _, g := range e.Groups {
			text, err := os.ReadFile(filepath.Join(filepath.Dir(planPath), filepath.FromSlash(g.LabelsFile)))
			if err != nil {
				return nil, err
			}
			for _, label := range strings.Fields(string(text)) {
				if !slices.Contains(head.owners[label], o) {
					head.owners[label] = append(head.owners[label], o)
				}
			}
		}
	}
	return head, nil
}

// heldAs is how the start head placed an entry's work: held off pull requests or not, and why. A
// hold names the held work as the hold policy names it (see owner), and carries the reading in
// seconds the start head's policy gives it, where the policy carries one.
type heldAs struct {
	held      bool
	hold, why string
	seconds   *float64
}

// entryHeld says whether a hold at the start head kept pull requests from the entry's work, and why.
func entryHeld(e planEntry, policy map[string]json.RawMessage, workflow func(string) (*workflowFile, error)) (heldAs, error) {
	if slices.Contains(placementCallers, e.Caller) {
		return heldAs{why: fmt.Sprintf("%s's jobs ran in the merge group, a placement its targets keep through the tag merge-group-placement, not a hold", e.Caller)}, nil
	}
	if h, err := heldBy(policy, e); err != nil || h.held {
		return h, err
	}
	ci, err := workflow(workflowPath)
	if err != nil {
		return heldAs{}, err
	}
	caller, ok := ci.Jobs[e.Caller]
	if !ok {
		return heldAs{}, fmt.Errorf("%s at the start head has no job %s, which its configured plan names as a caller", workflowPath, e.Caller)
	}
	if refusesPullRequest(fmt.Sprint(caller.If)) {
		return heldAs{held: true, hold: e.Caller, why: fmt.Sprintf("%s's job %s refuses pull_request", workflowPath, e.Caller)}, nil
	}
	if e.Workflow != "" && e.Workflow != workflowPath {
		w, err := workflow(e.Workflow)
		if err != nil {
			return heldAs{}, err
		}
		if j, ok := w.Jobs[e.Job]; ok && refusesPullRequest(fmt.Sprint(j.If)) {
			return heldAs{held: true, hold: e.Caller + "/" + e.Job, why: fmt.Sprintf("%s's job %s refuses pull_request", e.Workflow, e.Job)}, nil
		}
	}
	return heldAs{why: "pull requests ran it"}, nil
}

// heldBy reads the hold policy: a caller held whole, one of its jobs held whole, or the legs of a job
// named by their matrix values. It reads both of the policy's forms: the first holds with null and
// a list of leg values; the form that carries readings holds with a number, the hold's pull-request
// p90 in seconds before the hold, and an object of such numbers by leg value written as a string.
func heldBy(policy map[string]json.RawMessage, e planEntry) (heldAs, error) {
	raw, ok := policy[e.Caller]
	if !ok {
		return heldAs{}, nil
	}
	if seconds, whole := wholeHold(raw); whole {
		return heldAs{held: true, hold: e.Caller, why: fmt.Sprintf("%s holds %s", startHeadHeldBackPath, e.Caller), seconds: seconds}, nil
	}
	var jobs map[string]json.RawMessage
	if err := json.Unmarshal(raw, &jobs); err != nil {
		return heldAs{}, fmt.Errorf("%s: %s: %w", startHeadHeldBackPath, e.Caller, err)
	}
	rawJob, ok := jobs[e.Job]
	if !ok {
		return heldAs{}, nil
	}
	job := e.Caller + "/" + e.Job
	if seconds, whole := wholeHold(rawJob); whole {
		return heldAs{held: true, hold: job, why: fmt.Sprintf("%s holds %s's job %s", startHeadHeldBackPath, e.Caller, e.Job), seconds: seconds}, nil
	}
	legs, err := heldLegs(rawJob)
	if err != nil {
		return heldAs{}, fmt.Errorf("%s: %s: %s: %w", startHeadHeldBackPath, e.Caller, e.Job, err)
	}
	for _, value := range e.Matrix {
		name, err := legName(value)
		if err != nil {
			return heldAs{}, err
		}
		if seconds, ok := legs[name]; ok {
			encoded, err := json.Marshal(value)
			if err != nil {
				return heldAs{}, err
			}
			return heldAs{held: true, hold: job + "/" + name, why: fmt.Sprintf("%s holds %s's job %s at %s", startHeadHeldBackPath, e.Caller, e.Job, encoded), seconds: seconds}, nil
		}
	}
	return heldAs{}, nil
}

// wholeHold reads a value that holds its caller or job whole: null, or a number, the hold's reading
// in seconds. Any other value holds less than the whole.
func wholeHold(raw json.RawMessage) (*float64, bool) {
	if isNull(raw) {
		return nil, true
	}
	var seconds float64
	if err := json.Unmarshal(raw, &seconds); err != nil {
		return nil, false
	}
	return &seconds, true
}

// heldLegs reads a job's held legs by name: a list of matrix values, or an object of readings in
// seconds by matrix value written as a string. A leg of the list carries no reading.
func heldLegs(raw json.RawMessage) (map[string]*float64, error) {
	legs := map[string]*float64{}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '{' {
		var readings map[string]float64
		if err := json.Unmarshal(trimmed, &readings); err != nil {
			return nil, err
		}
		for name, seconds := range readings {
			legs[name] = &seconds
		}
		return legs, nil
	}
	var values []any
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	for _, value := range values {
		name, err := legName(value)
		if err != nil {
			return nil, err
		}
		legs[name] = nil
	}
	return legs, nil
}

// legName writes a matrix value as the hold policy names a leg: a string as itself, any other value
// as its JSON.
func legName(value any) (string, error) {
	if s, ok := value.(string); ok {
		return s, nil
	}
	encoded, err := json.Marshal(value)
	return string(encoded), err
}

func isNull(raw json.RawMessage) bool { return string(bytes.TrimSpace(raw)) == "null" }

// reading is a hold's pull-request p90 before the hold, in seconds, the pull-request runs it was read
// from and its number of samples. A pre-cut target held on it carries it as it was read: nothing
// here measures it again.
type reading struct {
	P90S    *float64 `json:"p90_s"`
	Runs    []string `json:"runs"`
	Samples int      `json:"samples"`
}

// readPreHold reads --pre-hold-readings, {"<hold>": {"p90_s", "runs", "samples"}} by each start-head
// hold's name, and joins it to the readings in seconds the start head's hold policy carries (list).
// The policy's reading is the hold's record: it is the p90 of its hold, a p90 of the file that
// differs from it refuses by name, and the file gives the runs and samples it does not carry. A
// hold the policy gives a reading and the file does not has no runs, so it carries no target over.
func readPreHold(path string, list map[string]float64) (map[string]reading, error) {
	readings := map[string]reading{}
	for hold, seconds := range list {
		readings[hold] = reading{P90S: &seconds}
	}
	if path == "" {
		return readings, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--pre-hold-readings: %w", err)
	}
	var file map[string]reading
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	holds := make([]string, 0, len(file))
	for hold := range file {
		holds = append(holds, hold)
	}
	slices.Sort(holds)
	var faults []string
	for _, hold := range holds {
		r := file[hold]
		listed, inList := list[hold]
		switch {
		case len(r.Runs) == 0:
			faults = append(faults, hold+" names no runs it was read from")
		case slices.ContainsFunc(r.Runs, func(id string) bool { return !runID.MatchString(id) }):
			faults = append(faults, fmt.Sprintf("%s names a run that is no run id: %q", hold, r.Runs))
		case r.Samples < 1:
			faults = append(faults, hold+" names no samples")
		case r.P90S == nil && !inList:
			faults = append(faults, fmt.Sprintf("%s names no p90_s, and the start head's %s carries no reading of it", hold, startHeadHeldBackPath))
		case r.P90S != nil && inList && *r.P90S != listed:
			faults = append(faults, fmt.Sprintf("%s reads %g s, and the start head's %s reads it at %g s", hold, *r.P90S, startHeadHeldBackPath, listed))
		}
		if inList {
			r.P90S = &listed
		}
		readings[hold] = r
	}
	if len(faults) > 0 {
		return nil, fmt.Errorf("%s: %s", path, strings.Join(faults, "; "))
	}
	return readings, nil
}

// carry decides whether a pre-cut target every owner of which was held keeps its hold: it carries
// over only where each owner's hold has a reading before the hold, with its runs, above 600 s. It
// returns the reading the row carries, of its owners' holds the one with the least p90 (nil where
// a hold has none), and each hold that the target is left unheld by, with why.
func carry(owners []owner, readings map[string]reading) (*reading, map[string]string) {
	var least *reading
	unread := false
	left := map[string]string{}
	for _, w := range owners {
		r, ok := readings[w.Hold]
		if !ok || len(r.Runs) == 0 {
			unread = true
			left[w.Hold] = "no pull-request reading before the hold, with the runs it was read from"
			continue
		}
		if *r.P90S <= slowSeconds {
			left[w.Hold] = fmt.Sprintf("read at %g s on pull requests before the hold, not above %d s", *r.P90S, slowSeconds)
		}
		if least == nil || *r.P90S < *least.P90S {
			least = &r
		}
	}
	if unread {
		return nil, left
	}
	return least, left
}

var (
	eventIsNot = regexp.MustCompile(`^github\.event_name\s*!=\s*['"]pull_request['"]$`)
	eventIs    = regexp.MustCompile(`^github\.event_name\s*==\s*['"]([\w-]+)['"]$`)
)

// refusesPullRequest says an `if:` is false on every pull_request event by one of its top-level
// `&&` terms alone: `github.event_name != 'pull_request'`, or a `||` of `github.event_name ==
// '<event>'` terms none of which names pull_request. Any other condition is not read as refusing.
func refusesPullRequest(condition string) bool {
	text := strings.TrimSpace(condition)
	if strings.HasPrefix(text, "${{") && strings.HasSuffix(text, "}}") {
		text = strings.TrimSpace(text[3 : len(text)-2])
	}
	for _, term := range splitTop(text, "&&") {
		term = unwrap(term)
		if eventIsNot.MatchString(term) {
			return true
		}
		events := splitTop(term, "||")
		refuses := true
		for _, event := range events {
			match := eventIs.FindStringSubmatch(unwrap(event))
			if match == nil || match[1] == "pull_request" {
				refuses = false
				break
			}
		}
		if refuses {
			return true
		}
	}
	return false
}

// splitTop splits an expression at each operator outside parentheses and quotes.
func splitTop(text, operator string) []string {
	var parts []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && strings.HasPrefix(text[i:], operator):
			parts = append(parts, strings.TrimSpace(text[start:i]))
			start = i + len(operator)
			i += len(operator) - 1
		}
	}
	return append(parts, strings.TrimSpace(text[start:]))
}

// unwrap takes away parentheses that enclose the whole term.
func unwrap(term string) string {
	term = strings.TrimSpace(term)
	for strings.HasPrefix(term, "(") && strings.HasSuffix(term, ")") && closes(term) {
		term = strings.TrimSpace(term[1 : len(term)-1])
	}
	return term
}

// closes says the first parenthesis of term closes at its last character.
func closes(term string) bool {
	depth := 0
	var quote byte
	for i := range len(term) {
		c := term[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return i == len(term)-1
			}
		}
	}
	return false
}
