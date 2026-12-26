package mergebot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// The objects of a run's Jobs, under gs://<bucket>/<prefix><job name>/.
const (
	BuildManifestObject = "run-manifest.json"
	BuildClaimObject    = "one-shot-claim"
	BuildPlanObject     = "plan.json"
	BuildInventoryObject = "all-targets.json"
	BuildPartObject     = "part.json"
	BuildBEPObject      = "bep.json"
	BuildExitObject     = "group.exit"
	BuildFailedObject   = "failed-targets.json"
)

var (
	buildExitLine     = regexp.MustCompile(`^LEGION_REMOTE_TEST_EXIT=([0-9]+)$`)
	buildManifestLine = regexp.MustCompile(`^LEGION_REMOTE_TEST_MANIFEST_SHA256=([0-9a-f]{64})$`)
)

type buildManifest struct {
	Pod           string                `json:"pod"`
	PodUID        string                `json:"pod_uid"`
	JobUID        string                `json:"job_uid"`
	Commit        string                `json:"commit"`
	TargetsSHA256 string                `json:"targets_sha256"`
	Objects       []buildManifestObject `json:"objects"`
}

type buildManifestObject = BuildObjectRef

type buildPlan struct {
	Commit        string            `json:"commit"`
	Base          string            `json:"base"`
	BazelOptions  []string          `json:"bazel_options"`
	BaseFiles     map[string]string `json:"base_files"`
	TargetsSHA256 string            `json:"targets_sha256"`
	Targets       []buildTarget     `json:"targets"`
	Dropped       []buildDropped    `json:"dropped"`
	Parts         []buildPlanPart   `json:"parts"`
}

const (
	droppedManual       = "manual"
	droppedIncompatible = "incompatible"
)

type buildDropped struct {
	Label  string `json:"label"`
	Reason string `json:"reason"`
}

type buildTarget struct {
	Label  string   `json:"label"`
	Test   bool     `json:"test"`
	Owners []string `json:"owners,omitempty"`
}

type buildPlanPart struct {
	Part    int      `json:"part"`
	Arch    string   `json:"arch"`
	Targets []string `json:"targets"`
}

type buildPart struct {
	Commit        string            `json:"commit"`
	Base          string            `json:"base"`
	BazelOptions  []string          `json:"bazel_options"`
	BaseFiles     map[string]string `json:"base_files"`
	TargetsSHA256 string            `json:"targets_sha256"`
	Part          int               `json:"part"`
	Arch          string            `json:"arch"`
	Share         []string          `json:"share"`
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type buildTrusted struct {
	manifest buildManifest
	digest   string
	objects  map[string][]byte
}

func (t *BuildTester) buildRunPod(ctx context.Context, j *buildJobState) (BuildPod, string, error) {
	owned := func(p BuildPod) bool { return j.workerUID != "" && p.OwnerUID == j.workerUID }
	if j.arch == "arm64" {
		var succeeded []BuildPod
		for _, uid := range j.podOrder {
			p := j.pods[uid]
			if !j.ended[uid] || !owned(p) {
				continue
			}
			if end, ok := p.end(buildTestContainer); ok && end.ExitCode == 0 && p.Phase == "Succeeded" {
				succeeded = append(succeeded, p)
			}
		}
		switch len(succeeded) {
		case 0:
			return BuildPod{}, "Dispatch recorded no end of a pod of the Arm part, owned by its worker Job, that succeeded", nil
		case 1:
			return succeeded[0], "", nil
		default:
			return BuildPod{}, fmt.Sprintf("Dispatch recorded %d pods of the Arm part that succeeded", len(succeeded)), nil
		}
	}
	claim, found, err := t.Bucket.Read(ctx, t.Settings.object(j.name, BuildClaimObject), 0, maxBuildClaimBytes)
	if errors.Is(err, ErrBuildObjectTooLarge) {
		return BuildPod{}, "the Job's one-shot claim is larger than a claim", nil
	}
	if err != nil {
		return BuildPod{}, "", err
	}
	if !found {
		return BuildPod{}, "the Job's one-shot claim is missing", nil
	}
	fields := strings.Fields(string(claim.Data))
	if len(fields) == 0 {
		return BuildPod{}, "the Job's one-shot claim names no pod", nil
	}
	for _, uid := range j.podOrder {
		p := j.pods[uid]
		if p.Name != fields[0] {
			continue
		}
		if !owned(p) {
			return BuildPod{}, fmt.Sprintf("the one-shot claim names pod %s, whose owner %s is not the worker copy %s of Dispatch's Job", p.Name, p.OwnerUID, j.workerUID), nil
		}
		if !j.ended[uid] {
			return BuildPod{}, fmt.Sprintf("Dispatch recorded no end of pod %s before cleanup", p.Name), nil
		}
		return p, "", nil
	}
	return BuildPod{}, fmt.Sprintf("the one-shot claim names pod %s, which Dispatch did not see on the worker", fields[0]), nil
}

func (t *BuildTester) trustJob(ctx context.Context, s Staging, j *buildJobState, need []string, budget *int64) (buildTrusted, string, error) {
	pod, why, err := t.buildRunPod(ctx, j)
	if err != nil || why != "" {
		return buildTrusted{}, why, err
	}
	end, ok := pod.end(buildTestContainer)
	if !ok {
		return buildTrusted{}, fmt.Sprintf("pod %s has no recorded end of its container %s", pod.Name, buildTestContainer), nil
	}
	lines := strings.Split(strings.TrimRight(end.Message, "\n"), "\n")
	if len(lines) != 2 || !buildExitLine.MatchString(lines[0]) || !buildManifestLine.MatchString(lines[1]) {
		return buildTrusted{}, fmt.Sprintf("the termination message of container %s of pod %s gives no manifest digest: %q", buildTestContainer, pod.Name, truncate(end.Message, 200)), nil
	}
	if code := buildExitLine.FindStringSubmatch(lines[0])[1]; code != "0" || end.ExitCode != 0 {
		return buildTrusted{}, fmt.Sprintf("container %s of pod %s exited %d with the exit line %s", buildTestContainer, pod.Name, end.ExitCode, lines[0]), nil
	}
	digest := buildManifestLine.FindStringSubmatch(lines[1])[1]
	raw, found, err := t.Bucket.Read(ctx, t.Settings.object(j.name, BuildManifestObject), 0, maxBuildManifestBytes)
	if errors.Is(err, ErrBuildObjectTooLarge) {
		return buildTrusted{}, fmt.Sprintf("the manifest is larger than %d bytes", maxBuildManifestBytes), nil
	}
	if err != nil {
		return buildTrusted{}, "", err
	}
	if !found {
		return buildTrusted{}, "the Job stored no manifest", nil
	}
	if got := sha256Hex(raw.Data); got != digest {
		return buildTrusted{}, fmt.Sprintf("the manifest's digest %s is not the termination message's %s", got, digest), nil
	}
	var m buildManifest
	if err := json.Unmarshal(raw.Data, &m); err != nil {
		return buildTrusted{}, fmt.Sprintf("the manifest does not decode: %v", err), nil
	}
	switch {
	case m.Pod != pod.Name || m.PodUID != pod.UID:
		return buildTrusted{}, fmt.Sprintf("the manifest names pod %s (%s), and Dispatch's witness is pod %s (%s)", m.Pod, m.PodUID, pod.Name, pod.UID), nil
	case m.JobUID != j.workerUID:
		return buildTrusted{}, fmt.Sprintf("the manifest names worker Job %s, and Dispatch bound %s", m.JobUID, j.workerUID), nil
	case m.Commit != s.SHA:
		return buildTrusted{}, fmt.Sprintf("the manifest names commit %s, not the staging commit %s", m.Commit, s.SHA), nil
	}
	trusted := buildTrusted{manifest: m, digest: digest, objects: map[string][]byte{}}
	for _, name := range need {
		if !slices.ContainsFunc(m.Objects, func(o buildManifestObject) bool { return o.Name == name }) {
			return buildTrusted{}, fmt.Sprintf("object %s is not in the manifest", name), nil
		}
	}
	for _, o := range m.Objects {
		if _, seen := trusted.objects[o.Name]; seen {
			return buildTrusted{}, fmt.Sprintf("the manifest names object %s more than once", o.Name), nil
		}
		reportObject := j.role == BuildRolePart && (o.Name == buildTargetTags || buildXMLPath(o.Name))
		if !slices.Contains(need, o.Name) && o.Name != BuildFailedObject && !reportObject {
			return buildTrusted{}, fmt.Sprintf("the manifest names object %s, which no Job of a run stores", o.Name), nil
		}
		if o.Generation <= 0 {
			return buildTrusted{}, fmt.Sprintf("object %s gives no positive generation", o.Name), nil
		}
		if o.Size < 0 || o.Size > t.Settings.MaxObjectBytes {
			return buildTrusted{}, fmt.Sprintf("object %s has size %d, and the limit is %d bytes", o.Name, o.Size, t.Settings.MaxObjectBytes), nil
		}
		if o.Size > *budget {
			return buildTrusted{}, fmt.Sprintf("the run's objects pass the limit of %d bytes that Dispatch holds for a run", t.Settings.MaxRunBytes), nil
		}
		*budget -= o.Size
		obj, found, err := t.Bucket.Read(ctx, t.Settings.object(j.name, o.Name), o.Generation, o.Size)
		if errors.Is(err, ErrBuildObjectTooLarge) {
			return buildTrusted{}, fmt.Sprintf("object %s is larger than the %d bytes its manifest gives", o.Name, o.Size), nil
		}
		if err != nil {
			return buildTrusted{}, "", err
		}
		if !found || obj.Generation != o.Generation || int64(len(obj.Data)) != o.Size || sha256Hex(obj.Data) != o.SHA256 {
			return buildTrusted{}, fmt.Sprintf("object %s at generation %d is not the one its manifest gives", o.Name, o.Generation), nil
		}
		trusted.objects[o.Name] = obj.Data
	}
	return trusted, "", nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func targetsSHA256(labels []string) string {
	sorted := slices.Clone(labels)
	slices.Sort(sorted)
	var b strings.Builder
	for _, l := range sorted {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return sha256Hex([]byte(b.String()))
}

func checkPlan(s Staging, settings BuildSettings, p buildPlan, all []buildTarget, parts int) string {
	labels := make([]string, len(p.Targets))
	for i, target := range p.Targets {
		labels[i] = target.Label
	}
	switch {
	case len(labels) == 0:
		return "the plan's target inventory is empty"
	case p.Commit != s.SHA:
		return fmt.Sprintf("the plan lists commit %s, not %s", p.Commit, s.SHA)
	case p.Base != s.BaseSHA:
		return fmt.Sprintf("the plan's base is %s, not the staging's %s", p.Base, s.BaseSHA)
	case targetsSHA256(labels) != p.TargetsSHA256:
		return "the plan's list does not have its SHA-256"
	case len(p.Parts) != parts && len(p.Parts) != parts+1:
		return fmt.Sprintf("the plan splits the list into %d parts, not %d and at most one Arm part", len(p.Parts), parts)
	case !slices.Equal(p.BazelOptions, settings.BazelOptions):
		return fmt.Sprintf("the plan's Bazel options %q are not the settings' %q", p.BazelOptions, settings.BazelOptions)
	}
	listed := map[string]bool{}
	inventory := make(map[string]buildTarget, len(all))
	for _, target := range all {
		if _, seen := inventory[target.Label]; seen || target.Label == "" {
			return fmt.Sprintf("the target inventory has an empty or repeated label %q", target.Label)
		}
		inventory[target.Label] = target
	}
	for _, target := range p.Targets {
		if want, listed := inventory[target.Label]; !listed || want.Test != target.Test {
			return fmt.Sprintf("the plan changes or invents target %s", target.Label)
		}
		delete(inventory, target.Label)
		listed[target.Label] = target.Test
	}
	dropped := make(map[string]buildTarget, len(p.Dropped))
	for _, d := range p.Dropped {
		_, wasListed := listed[d.Label]
		_, wasDropped := dropped[d.Label]
		switch {
		case d.Reason != droppedManual && d.Reason != droppedIncompatible:
			return fmt.Sprintf("the plan drops target %s for the reason %q", d.Label, d.Reason)
		case wasListed:
			return fmt.Sprintf("the plan both lists and drops target %s", d.Label)
		case wasDropped:
			return fmt.Sprintf("the plan drops target %s twice", d.Label)
		}
		target, exists := inventory[d.Label]
		if !exists {
			return fmt.Sprintf("the plan drops target %s, which the inventory does not contain", d.Label)
		}
		delete(inventory, d.Label)
		dropped[d.Label] = target
	}
	if len(inventory) != 0 {
		return fmt.Sprintf("the plan omits targets in the inventory: %q", slices.Sorted(maps.Keys(inventory)))
	}
	seen := map[string]int{}
	for i, part := range p.Parts {
		if part.Part != i+1 {
			return fmt.Sprintf("the plan's part %d is numbered %d", i+1, part.Part)
		}
		if want := map[bool]string{true: "amd64", false: "arm64"}[i < parts]; part.Arch != want {
			return fmt.Sprintf("the plan's part %d runs on %s, not %s", part.Part, part.Arch, want)
		}
		if i == parts && len(part.Targets) == 0 {
			return "the plan has an Arm part with no target"
		}
		for _, l := range part.Targets {
			seen[l]++
		}
	}
	for _, l := range labels {
		if seen[l] != 1 {
			return fmt.Sprintf("the plan gives target %s to %d parts", l, seen[l])
		}
		delete(seen, l)
	}
	for l := range seen {
		return fmt.Sprintf("the plan's parts hold target %s, which its list does not", l)
	}
	var coverage []string
	for _, d := range p.Dropped {
		target := dropped[d.Label]
		if !target.Test {
			continue
		}
		switch {
		case d.Reason == droppedIncompatible:
			coverage = append(coverage, fmt.Sprintf("test %s has no compatible runner", d.Label))
		case !slices.ContainsFunc(target.Owners, func(owner string) bool { return listed[owner] }):
			coverage = append(coverage, fmt.Sprintf("test %s is tagged manual; the full run would omit it", d.Label))
		}
	}
	return strings.Join(coverage, "; ")
}

type buildTargetResult int

const (
	buildTargetPassed buildTargetResult = iota + 1
	buildTargetFailed
	buildTargetBlocked
)

type bepEventRef struct {
	Label         string `json:"label"`
	Aspect        string `json:"aspect"`
	PrimaryOutput string `json:"primaryOutput"`
	Configuration struct {
		ID string `json:"id"`
	} `json:"configuration"`
	Run         int `json:"run"`
	Shard       int `json:"shard"`
	Attempt     int `json:"attempt"`
	OpaqueCount int `json:"opaqueCount"`
}

type bepEventID struct {
	TargetCompleted  *bepEventRef `json:"targetCompleted"`
	TargetConfigured *bepEventRef `json:"targetConfigured"`
	TestSummary      *bepEventRef `json:"testSummary"`
	TestResult       *bepEventRef `json:"testResult"`
	TestProgress     *bepEventRef `json:"testProgress"`
	ActionCompleted  *bepEventRef `json:"actionCompleted"`
	BuildFinished    *struct{}    `json:"buildFinished"`
}

type bepEvidenceKey struct {
	kind string
	ref  bepEventRef
}

// Track the announcements that can change the part verdict, not output file or metric events.
func (id bepEventID) evidenceKey() (bepEvidenceKey, bool) {
	switch {
	case id.TargetCompleted != nil:
		return bepEvidenceKey{"targetCompleted", *id.TargetCompleted}, true
	case id.TargetConfigured != nil:
		return bepEvidenceKey{"targetConfigured", *id.TargetConfigured}, true
	case id.TestSummary != nil:
		return bepEvidenceKey{"testSummary", *id.TestSummary}, true
	case id.TestResult != nil:
		return bepEvidenceKey{"testResult", *id.TestResult}, true
	case id.TestProgress != nil:
		return bepEvidenceKey{"testProgress", *id.TestProgress}, true
	case id.ActionCompleted != nil:
		return bepEvidenceKey{"actionCompleted", *id.ActionCompleted}, true
	}
	return bepEvidenceKey{}, false
}

type bepTargetEvent struct {
	ID        bepEventID   `json:"id"`
	Children  []bepEventID `json:"children"`
	Completed *struct {
		Success       bool             `json:"success"`
		FailureDetail bepFailureDetail `json:"failureDetail"`
	} `json:"completed"`
	TestSummary *struct {
		OverallStatus  string     `json:"overallStatus"`
		TotalRunCount  int        `json:"totalRunCount"`
		AttemptCount   int        `json:"attemptCount"`
		TotalNumCached int        `json:"totalNumCached"`
		Passed         []struct{} `json:"passed"`
		Failed         []struct{} `json:"failed"`
	} `json:"testSummary"`
	Aborted *struct {
		Reason      string `json:"reason"`
		Description string `json:"description"`
	} `json:"aborted"`
	TestResult *struct {
		CachedLocally bool `json:"cachedLocally"`
		ExecutionInfo struct {
			CachedRemotely bool `json:"cachedRemotely"`
		} `json:"executionInfo"`
	} `json:"testResult"`
	TestProgress *struct{} `json:"testProgress"`
	Action *struct {
		Success       bool             `json:"success"`
		FailureDetail bepFailureDetail `json:"failureDetail"`
	} `json:"action"`
	CommandLine *runner.BazelCommandLine `json:"structuredCommandLine"`
	Metadata    *struct {
		Values map[string]string `json:"metadata"`
	} `json:"buildMetadata"`
	Finished *struct {
		ExitCode *struct {
			Code int `json:"code"`
		} `json:"exitCode"`
		FailureDetail bepFailureDetail `json:"failureDetail"`
	} `json:"finished"`
	LastMessage bool `json:"lastMessage"`
}

type bepRun struct {
	finished      bool
	exit          int
	lastMessage   bool
	commit        string
	filter        string
	base          string
	setupUnproven bool
	setupActions  map[string]string
	setupFinish   string
}

type bepTarget struct {
	built, buildFailed, aborted   bool
	passedSummary, failedSummary bool
	status, failure              string
	buildSetup                   bepSetupTransition
	cached, ran                  bool
	positions                    map[buildTestPosition]bool
}

func (b bepTarget) result(test bool) buildTargetResult {
	switch {
	case b.failedSummary || b.buildFailed:
		return buildTargetFailed
	case b.aborted:
		return buildTargetBlocked
	case b.passedSummary && b.built:
		return buildTargetPassed
	case b.built && !test:
		return buildTargetPassed
	}
	return 0
}

type bepSetupTransition struct {
	class string
	phase string
}

type bepFailureDetail struct {
	present bool
	message string
	setup   bepSetupTransition
}

func (d *bepFailureDetail) UnmarshalJSON(data []byte) error {
	*d = bepFailureDetail{present: true}
	fields, unique, err := bepFailureFields(data)
	if err != nil {
		return err
	}
	if raw, ok := fields["message"]; ok {
		var message *string
		if json.Unmarshal(raw, &message) != nil || message == nil {
			return nil
		}
		d.message = *message
		delete(fields, "message")
	}
	if !unique || len(fields) != 1 {
		return nil
	}
	for category, raw := range fields {
		d.setup = bazel89SetupTransition(category, raw)
	}
	return nil
}

func bepFailureFields(data []byte) (map[string]json.RawMessage, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	if err != nil || open == nil {
		return nil, false, err
	}
	if open != json.Delim('{') {
		return nil, false, errors.New("a BEP failure detail is not an object")
	}
	fields := make(map[string]json.RawMessage)
	unique := true
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, false, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false, err
		}
		name := key.(string)
		if _, found := fields[name]; found {
			unique = false
		}
		fields[name] = raw
	}
	_, err = dec.Token()
	return fields, unique, err
}

func bazel89SetupTransition(category string, raw json.RawMessage) bepSetupTransition {
	if category != "worker" && category != "spawn" {
		return bepSetupTransition{}
	}
	fields, unique, err := bepFailureFields(raw)
	if err != nil || !unique {
		return bepSetupTransition{}
	}
	var code string
	if json.Unmarshal(fields["code"], &code) != nil {
		return bepSetupTransition{}
	}
	switch category {
	case "worker":
		if len(fields) != 1 {
			break
		}
		switch code {
		case "PREPARE_FAILURE":
			return bepSetupTransition{"worker.PREPARE_FAILURE", "before action dispatch"}
		case "NO_RESPONSE":
			return bepSetupTransition{"worker.NO_RESPONSE", "action result lost"}
		}
	case "spawn":
		if code != "REMOTE_CACHE_EVICTED" {
			break
		}
		delete(fields, "code")
		for name, raw := range fields {
			if (name != "spawnExitCode" || string(raw) != "0") && (name != "catastrophic" || string(raw) != "false") {
				return bepSetupTransition{}
			}
		}
		return bepSetupTransition{"spawn.REMOTE_CACHE_EVICTED", "action result lost"}
	}
	return bepSetupTransition{}
}

func (e bepTargetEvent) rulesOutSetupOnly() bool {
	if e.Aborted != nil && e.Aborted.Reason != "SKIPPED" && e.Aborted.Reason != "INCOMPLETE" {
		return true
	}
	if e.TestResult != nil || e.TestProgress != nil || (e.Aborted == nil && (e.ID.TestProgress != nil || e.ID.TestResult != nil)) {
		return true
	}
	if s := e.TestSummary; s != nil &&
		(e.ID.TestSummary == nil || s.TotalRunCount != 0 || s.AttemptCount != 0 || s.TotalNumCached != 0 ||
			len(s.Passed) != 0 || len(s.Failed) != 0 ||
			(s.OverallStatus != "FAILED_TO_BUILD" && s.OverallStatus != "TOOL_HALTED_BEFORE_TESTING")) {
		return true
	}
	return (e.ID.ActionCompleted != nil && e.Action == nil && e.Aborted == nil) ||
		(e.Completed != nil && (e.ID.TargetCompleted == nil || e.Aborted != nil ||
			(e.Completed.Success && e.Completed.FailureDetail.present)))
}

func bepTargetResults(data []byte) (map[string]bepTarget, bepRun, error) {
	results := map[string]bepTarget{}
	seenEvidence := map[bepEvidenceKey]bool{}
	var run bepRun
	edit := func(label string, f func(*bepTarget)) {
		label = strings.TrimPrefix(label, "@@")
		t := results[label]
		f(&t)
		results[label] = t
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if run.lastMessage {
			return nil, bepRun{}, errors.New("the BEP has events after its last message")
		}
		var e bepTargetEvent
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, bepRun{}, fmt.Errorf("a BEP event does not decode: %w", err)
		}
		for _, child := range e.Children {
			if key, relevant := child.evidenceKey(); relevant && !seenEvidence[key] {
				seenEvidence[key] = false
			}
		}
		if key, relevant := e.ID.evidenceKey(); relevant {
			seenEvidence[key] = true
		}
		run.setupUnproven = run.setupUnproven || e.rulesOutSetupOnly()
		if e.Action != nil && !run.setupUnproven {
			class := e.Action.FailureDetail.setup.class
			switch {
			case e.Action.Success:
				run.setupUnproven = e.Action.FailureDetail.present
			case class == "" || e.ID.ActionCompleted == nil || e.Aborted != nil:
				run.setupUnproven = true
			default:
				label := strings.TrimPrefix(e.ID.ActionCompleted.Label, "@@")
				if run.setupActions == nil {
					run.setupActions = map[string]string{}
				}
				if previous := run.setupActions[label]; previous != "" && previous != class {
					run.setupUnproven = true
				} else {
					run.setupActions[label] = class
				}
			}
		}
		if e.Finished != nil || e.ID.BuildFinished != nil {
			if run.finished || e.ID.BuildFinished == nil || e.Finished == nil || e.Finished.ExitCode == nil || e.Aborted != nil {
				return nil, bepRun{}, errors.New("the BEP has a duplicate or malformed buildFinished event")
			}
			if detail := e.Finished.FailureDetail; detail.present {
				run.setupFinish = detail.setup.class
				run.setupUnproven = run.setupUnproven || run.setupFinish == ""
			}
			run.finished, run.exit = true, e.Finished.ExitCode.Code
		}
		if e.Metadata != nil {
			if commit := e.Metadata.Values["COMMIT_SHA"]; commit != "" {
				if run.commit != "" && run.commit != commit {
					return nil, bepRun{}, fmt.Errorf("the BEP names two commits")
				}
				run.commit = commit
			}
		}
		if e.CommandLine != nil && e.CommandLine.Label == "canonical" {
			for _, section := range e.CommandLine.Sections {
				for _, option := range section.Options.Options {
					switch option.Name {
					case "test_arg", "test_filter", "test_size_filters", "test_tag_filters", "test_lang_filters", "test_timeout_filters":
						if option.Value != "" {
							run.filter = option.Name
						}
					}
					if option.Name != "repo_env" {
						continue
					}
					if base, ok := strings.CutPrefix(option.Value, "LEGION_BASE_SHA="); ok {
						if run.base != "" && run.base != base {
							return nil, bepRun{}, fmt.Errorf("the BEP names two bases")
						}
						run.base = base
					}
				}
			}
		}
		run.lastMessage = run.lastMessage || e.LastMessage
		switch {
		case e.Aborted != nil && e.ID.TargetCompleted != nil:
			edit(e.ID.TargetCompleted.Label, func(t *bepTarget) {
				t.aborted = true
				if e.ID.TargetCompleted.Aspect == "" {
					t.failure = strings.TrimSpace(e.Aborted.Reason + ": " + e.Aborted.Description)
				}
			})
		case e.Aborted != nil && e.ID.TargetConfigured != nil:
			edit(e.ID.TargetConfigured.Label, func(t *bepTarget) {
				t.aborted = true
				t.failure = strings.TrimSpace(e.Aborted.Reason + ": " + e.Aborted.Description)
			})
		case e.Aborted != nil && e.ID.TestSummary != nil:
			edit(e.ID.TestSummary.Label, func(t *bepTarget) {
				t.aborted = true
				t.failure = strings.TrimSpace(e.Aborted.Reason + ": " + e.Aborted.Description)
			})
		case e.TestSummary != nil && e.ID.TestSummary != nil:
			edit(e.ID.TestSummary.Label, func(t *bepTarget) {
				if t.status == "" || t.status == "PASSED" {
					t.status = e.TestSummary.OverallStatus
				}
				if e.TestSummary.OverallStatus == "PASSED" {
					t.passedSummary = true
				} else {
					t.failedSummary = true
				}
			})
		case e.TestResult != nil && e.ID.TestResult != nil:
			edit(e.ID.TestResult.Label, func(t *bepTarget) {
				id := e.ID.TestResult
				cached := e.TestResult.CachedLocally || e.TestResult.ExecutionInfo.CachedRemotely
				t.cached, t.ran = t.cached || cached, t.ran || !cached
				if t.positions == nil {
					t.positions = map[buildTestPosition]bool{}
				}
				t.positions[buildTestPosition{run: max(id.Run, 1), shard: max(id.Shard, 1)}] = true
			})
		case e.Completed != nil && e.ID.TargetCompleted != nil:
			edit(e.ID.TargetCompleted.Label, func(t *bepTarget) {
				if e.Completed.Success {
					t.built = true
				} else {
					var setup bepSetupTransition
					if e.ID.TargetCompleted.Aspect == "" {
						detail := e.Completed.FailureDetail
						setup = detail.setup
						if !t.buildFailed || setup.class == "" || t.buildSetup.class != "" {
							t.failure = detail.message
							if t.failure == "" {
								t.failure = "not built"
							}
						}
					}
					if !t.buildFailed {
						t.buildSetup = setup
					} else if t.buildSetup != setup {
						t.buildSetup = bepSetupTransition{}
					}
					t.buildFailed = true
				}
			})
		}
	}
	if err := sc.Err(); err != nil {
		return nil, bepRun{}, err
	}
	for _, seen := range seenEvidence {
		if !seen {
			return nil, bepRun{}, errors.New("the BEP is missing an announced action, target or test event")
		}
	}
	return results, run, nil
}

type buildPartOutcome struct {
	failed     []string
	evidence   FailedTargetEvidence
	reports    []BuildTargetReport
	setupClass string
	setupPhase string
}

func checkPart(s Staging, p buildPlan, part buildPlanPart, tests map[string]bool, objects map[string][]byte) (buildPartOutcome, string) {
	var own buildPart
	if err := json.Unmarshal(objects[BuildPartObject], &own); err != nil {
		return buildPartOutcome{}, fmt.Sprintf("part.json does not decode: %v", err)
	}
	share := slices.Clone(own.Share)
	slices.Sort(share)
	want := slices.Clone(part.Targets)
	slices.Sort(want)
	switch {
	case own.Commit != s.SHA:
		return buildPartOutcome{}, fmt.Sprintf("part %d ran commit %s", part.Part, own.Commit)
	case own.TargetsSHA256 != p.TargetsSHA256:
		return buildPartOutcome{}, fmt.Sprintf("part %d listed //... with SHA-256 %s, and the plan %s", part.Part, own.TargetsSHA256, p.TargetsSHA256)
	case own.Part != part.Part || own.Arch != part.Arch:
		return buildPartOutcome{}, fmt.Sprintf("part %d says it is part %d on %s", part.Part, own.Part, own.Arch)
	case !slices.Equal(share, want):
		return buildPartOutcome{}, fmt.Sprintf("part %d's share is not the plan's", part.Part)
	case own.Base != p.Base:
		return buildPartOutcome{}, fmt.Sprintf("part %d's base is %s, and the plan's %s", part.Part, own.Base, p.Base)
	case !mapsEqual(own.BaseFiles, p.BaseFiles):
		return buildPartOutcome{}, fmt.Sprintf("part %d's base files have other digests than the plan's", part.Part)
	case !slices.Equal(own.BazelOptions, p.BazelOptions):
		return buildPartOutcome{}, fmt.Sprintf("part %d's Bazel options %q are not the plan's %q", part.Part, own.BazelOptions, p.BazelOptions)
	}
	fields := strings.Fields(string(objects[BuildExitObject]))
	if len(fields) == 0 {
		return buildPartOutcome{}, fmt.Sprintf("part %d's group.exit holds no exit", part.Part)
	}
	exit, err := strconv.Atoi(fields[0])
	if err != nil {
		return buildPartOutcome{}, fmt.Sprintf("part %d's group.exit is %q", part.Part, fields[0])
	}
	results, run, err := bepTargetResults(objects[BuildBEPObject])
	if err != nil {
		return buildPartOutcome{}, fmt.Sprintf("part %d: %v", part.Part, err)
	}
	if len(want) > 0 {
		switch {
		case run.filter != "":
			return buildPartOutcome{}, fmt.Sprintf("part %d's BEP applies --%s; the full run requires unfiltered tests", part.Part, run.filter)
		case run.commit != s.SHA:
			return buildPartOutcome{}, fmt.Sprintf("part %d's BEP ran commit %q, want %s", part.Part, run.commit, s.SHA)
		case run.base != p.Base:
			return buildPartOutcome{}, fmt.Sprintf("part %d's BEP used base %q, want %s", part.Part, run.base, p.Base)
		case !run.finished:
			return buildPartOutcome{}, fmt.Sprintf("part %d's BEP has no buildFinished event: the build did not end", part.Part)
		case !run.lastMessage:
			return buildPartOutcome{}, fmt.Sprintf("part %d's BEP never reached its last message", part.Part)
		case run.exit != exit:
			return buildPartOutcome{}, fmt.Sprintf("part %d's BEP ended with exit %d, and its group.exit is %d", part.Part, run.exit, exit)
		}
	}
	planned := map[string]bool{}
	for _, target := range p.Targets {
		planned[target.Label] = true
	}
	setupOnly := exit == 1 && !run.setupUnproven
	for label, result := range results {
		if !planned[label] {
			return buildPartOutcome{}, fmt.Sprintf("the plan left out target %s, which part %d built", label, part.Part)
		}
		if result.buildFailed && (result.buildSetup.class == "" || result.built) {
			setupOnly = false
		}
	}
	var out buildPartOutcome
	var roots map[string]bool
	hasTest := false
	for _, label := range want {
		hasTest = hasTest || tests[label]
		target := results[label]
		switch target.result(tests[label]) {
		case 0:
			return buildPartOutcome{}, fmt.Sprintf("target %s of part %d has no result", label, part.Part)
		case buildTargetFailed, buildTargetBlocked:
			out.failed = append(out.failed, label)
			if setupOnly {
				switch {
				case target.buildSetup.class != "":
					if roots == nil {
						roots = map[string]bool{}
						out.setupClass, out.setupPhase = target.buildSetup.class, target.buildSetup.phase
					}
					roots[target.buildSetup.class] = true
				case !target.aborted || (target.failedSummary && target.status != "TOOL_HALTED_BEFORE_TESTING"):
					setupOnly = false
				}
			}
		}
	}
	switch exit {
	case 0:
		if len(out.failed) > 0 {
			return buildPartOutcome{}, fmt.Sprintf("part %d's Bazel exit is 0 beside the result of %s", part.Part, out.failed[0])
		}
	case 1, 3:
		if len(out.failed) == 0 {
			return buildPartOutcome{}, fmt.Sprintf("part %d's Bazel exit is %d with no failure", part.Part, exit)
		}
	case 4:
		if hasTest {
			return buildPartOutcome{}, fmt.Sprintf("part %d's Bazel exit is 4, and the plan gave it a test", part.Part)
		}
		if len(out.failed) > 0 {
			return buildPartOutcome{}, fmt.Sprintf("part %d's Bazel exit is 4 beside the result of %s", part.Part, out.failed[0])
		}
	default:
		return buildPartOutcome{}, fmt.Sprintf("part %d's Bazel exit is %d", part.Part, exit)
	}
	if run.setupFinish != "" && !roots[run.setupFinish] {
		setupOnly = false
	}
	for label, class := range run.setupActions {
		if root := results[label].buildSetup.class; !roots[class] || (root != "" && root != class) {
			setupOnly = false
			break
		}
	}
	if !setupOnly {
		out.setupClass, out.setupPhase = "", ""
	}
	if len(out.failed) > 0 {
		if data, ok := objects[BuildFailedObject]; ok {
			evidence := DecodeFailedTargets(data)
			if out.setupClass != "" && !agreesWithSetupFailure(evidence, results) {
				out.setupClass, out.setupPhase = "", ""
			}
			out.evidence = checkPartFailedTargets(evidence, out.failed, results, tests, out.setupClass != "")
			if out.setupClass != "" && out.evidence.DecodeError != nil {
				out.setupClass, out.setupPhase = "", ""
				out.evidence = checkPartFailedTargets(evidence, out.failed, results, tests, false)
			}
		} else {
			const reason = "the part stored no failed-target file"
			file := &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true, Reason: reason, Infrastructure: reason}
			for _, label := range out.failed {
				status := "FAILED"
				if results[label].result(tests[label]) == buildTargetBlocked {
					status = "ABORTED"
				}
				file.Targets = append(file.Targets, FailedTarget{Label: label, Status: status})
			}
			out.evidence = FailedTargetEvidence{File: file}
		}
	}
	reports, why := partTargetReports(want, tests, results, objects)
	if why != "" {
		return buildPartOutcome{}, fmt.Sprintf("part %d: %s", part.Part, why)
	}
	out.reports = reports
	return out, ""
}

func agreesWithSetupFailure(e FailedTargetEvidence, results map[string]bepTarget) bool {
	file := e.File
	return file != nil && file.supportedVersion() && !slices.ContainsFunc(file.Targets, func(target FailedTarget) bool {
		class := results[target.Label].buildSetup.class
		return target.Status != "FAILED_TO_BUILD" || target.Exit != 0 || !target.Infrastructure ||
			class == "" || target.Class != class
	})
}

func checkPartFailedTargets(evidence FailedTargetEvidence, failed []string, results map[string]bepTarget, tests map[string]bool, setupOnly bool) FailedTargetEvidence {
	if evidence.File == nil {
		return evidence
	}
	unreported := make(map[string]bool, len(failed))
	for _, label := range failed {
		target := results[label]
		if target.result(tests[label]) == buildTargetFailed {
			// Bazel can post a zero-run summary for a skipped target; the failure writer has
			// no failed action or test attempt to report for that target.
			unreported[label] = !(setupOnly && target.aborted && !target.buildFailed)
		}
	}
	for _, target := range evidence.File.Targets {
		if _, ok := unreported[target.Label]; !ok {
			return FailedTargetEvidence{DecodeError: fmt.Errorf("the part's failed-target file lists an unexpected or repeated target %s", target.Label)}
		}
		delete(unreported, target.Label)
	}
	if !evidence.File.TargetsOnly {
		for _, label := range failed {
			if unreported[label] {
				return FailedTargetEvidence{DecodeError: fmt.Errorf("the part's failed-target file does not account for %s", label)}
			}
		}
	}
	return evidence
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
