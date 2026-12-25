package mergebot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The objects of a run's Jobs, under gs://<bucket>/<prefix><job name>/.
const (
	BuildManifestObject = "run-manifest.json"
	BuildClaimObject    = "one-shot-claim"
	BuildPlanObject     = "plan.json"
	BuildPartObject     = "part.json"
	BuildBEPObject      = "bep.json"
	BuildExitObject     = "group.exit"
	BuildFailedObject   = "failed-targets.json"
)

var (
	buildExitLine     = regexp.MustCompile(`^LEGION_REMOTE_TEST_EXIT=([0-9]+)$`)
	buildManifestLine = regexp.MustCompile(`^LEGION_REMOTE_TEST_MANIFEST_SHA256=([0-9a-f]{64})$`)
)

// buildManifest is run-manifest.json, which a Job's command writes last.
type buildManifest struct {
	Pod           string                `json:"pod"`
	PodUID        string                `json:"pod_uid"`
	JobUID        string                `json:"job_uid"`
	Commit        string                `json:"commit"`
	TargetsSHA256 string                `json:"targets_sha256"`
	Objects       []buildManifestObject `json:"objects"`
}

type buildManifestObject struct {
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
	SHA256     string `json:"sha256"`
}

// buildPlan is the plan Job's plan.json: every target of //... at the commit and its split.
type buildPlan struct {
	Commit        string            `json:"commit"`
	Base          string            `json:"base"`
	BazelOptions  []string          `json:"bazel_options"`
	BaseFiles     map[string]string `json:"base_files"`
	TargetsSHA256 string            `json:"targets_sha256"`
	Targets       []buildTarget     `json:"targets"`
	Parts         []buildPlanPart   `json:"parts"`
}

type buildTarget struct {
	Label string `json:"label"`
	Test  bool   `json:"test"`
}

type buildPlanPart struct {
	Part    int      `json:"part"`
	Arch    string   `json:"arch"`
	Targets []string `json:"targets"`
}

// buildPart is a part Job's part.json: its own listing of //..., its share, its base.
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

// buildTrusted is a Job's objects that Dispatch took as its evidence, by name.
type buildTrusted struct {
	manifest buildManifest
	digest   string
	objects  map[string][]byte
}

// buildRunPod is the pod whose run of the command a Job's objects must tie to: for a native Job
// the pod that its one-shot claim names, for an Arm part, which runs with no claim, the pod
// whose recorded end is success. Each must be a pod that Dispatch saw on the worker, owned by the
// worker copy of its own Job, with its end recorded before cleanup.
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
	claim, found, err := t.Bucket.Read(ctx, t.Settings.object(j.name, BuildClaimObject), 0)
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

// trustJob reads a Complete Job's objects and accepts them only where they tie to the pod that
// Dispatch witnessed: the command container's termination message gives the manifest's digest,
// the manifest names that pod, the worker Job and the staging commit, and each object that the
// run needs is in the manifest and read at its generation with its digest (spec, "What counts as
// a result"). A reason says why the Job is lost.
func (t *BuildTester) trustJob(ctx context.Context, s Staging, j *buildJobState, need, optional []string) (buildTrusted, string, error) {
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
	raw, found, err := t.Bucket.Read(ctx, t.Settings.object(j.name, BuildManifestObject), 0)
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
	for _, name := range append(slices.Clone(need), optional...) {
		i := slices.IndexFunc(m.Objects, func(o buildManifestObject) bool { return o.Name == name })
		if i < 0 {
			if slices.Contains(need, name) {
				return buildTrusted{}, fmt.Sprintf("object %s is not in the manifest", name), nil
			}
			continue
		}
		o := m.Objects[i]
		obj, found, err := t.Bucket.Read(ctx, t.Settings.object(j.name, name), o.Generation)
		if err != nil {
			return buildTrusted{}, "", err
		}
		if !found || obj.Generation != o.Generation || sha256Hex(obj.Data) != o.SHA256 {
			return buildTrusted{}, fmt.Sprintf("object %s at generation %d is not the one its manifest gives", name, o.Generation), nil
		}
		trusted.objects[name] = obj.Data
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

// checkPlan is why a plan is inconsistent, or "".
func checkPlan(s Staging, settings BuildSettings, p buildPlan, parts int) string {
	labels := make([]string, len(p.Targets))
	for i, target := range p.Targets {
		labels[i] = target.Label
	}
	switch {
	case p.Commit != s.SHA:
		return fmt.Sprintf("the plan lists commit %s, not %s", p.Commit, s.SHA)
	case p.Base != s.BaseSHA:
		return fmt.Sprintf("the plan's base is %s, not the staging's %s", p.Base, s.BaseSHA)
	case targetsSHA256(labels) != p.TargetsSHA256:
		return "the plan's list does not have its SHA-256"
	case len(p.Parts) != parts:
		return fmt.Sprintf("the plan splits the list into %d parts, not %d", len(p.Parts), parts)
	case !slices.Equal(p.BazelOptions, settings.BazelOptions):
		return fmt.Sprintf("the plan's Bazel options %q are not the settings' %q", p.BazelOptions, settings.BazelOptions)
	}
	seen := map[string]int{}
	for i, part := range p.Parts {
		if part.Part != i+1 {
			return fmt.Sprintf("the plan's part %d is numbered %d", i+1, part.Part)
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
	return ""
}

// buildTargetResult is one target's result in a part's BEP.
type buildTargetResult int

const (
	buildTargetPassed buildTargetResult = iota + 1
	buildTargetFailed
	// buildTargetBlocked is a target that a failure kept from building or running: its BEP shows it
	// aborted, or not built for a failed dependency. It counts with that failure.
	buildTargetBlocked
)

type bepTargetEvent struct {
	ID struct {
		TargetCompleted *struct {
			Label string `json:"label"`
		} `json:"targetCompleted"`
		TargetConfigured *struct {
			Label string `json:"label"`
		} `json:"targetConfigured"`
		TestSummary *struct {
			Label string `json:"label"`
		} `json:"testSummary"`
	} `json:"id"`
	Completed *struct {
		Success bool `json:"success"`
	} `json:"completed"`
	TestSummary *struct {
		OverallStatus string `json:"overallStatus"`
	} `json:"testSummary"`
	Aborted *struct {
		Reason string `json:"reason"`
	} `json:"aborted"`
}

// bepTargetResults reads each target's result from a BEP in JSON lines: the test summary of a
// test, the completion of a target, and an aborted target as blocked.
func bepTargetResults(data []byte) (map[string]buildTargetResult, error) {
	results := map[string]buildTargetResult{}
	set := func(label string, r buildTargetResult) {
		label = strings.TrimPrefix(label, "@@")
		if old, ok := results[label]; !ok || r > old && old != buildTargetFailed || r == buildTargetFailed {
			results[label] = r
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e bepTargetEvent
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("a BEP event does not decode: %w", err)
		}
		switch {
		case e.Aborted != nil && e.ID.TargetCompleted != nil:
			set(e.ID.TargetCompleted.Label, buildTargetBlocked)
		case e.Aborted != nil && e.ID.TargetConfigured != nil:
			set(e.ID.TargetConfigured.Label, buildTargetBlocked)
		case e.Aborted != nil && e.ID.TestSummary != nil:
			set(e.ID.TestSummary.Label, buildTargetBlocked)
		case e.TestSummary != nil && e.ID.TestSummary != nil:
			if e.TestSummary.OverallStatus == "PASSED" {
				set(e.ID.TestSummary.Label, buildTargetPassed)
			} else {
				set(e.ID.TestSummary.Label, buildTargetFailed)
			}
		case e.Completed != nil && e.ID.TargetCompleted != nil:
			if !e.Completed.Success {
				set(e.ID.TargetCompleted.Label, buildTargetFailed)
			} else if _, ok := results[strings.TrimPrefix(e.ID.TargetCompleted.Label, "@@")]; !ok {
				set(e.ID.TargetCompleted.Label, buildTargetPassed)
			}
		}
	}
	return results, sc.Err()
}

// buildPartOutcome is one consistent part's result.
type buildPartOutcome struct {
	failed   []string
	evidence FailedTargetEvidence
}

// checkPart reads a trusted part against the plan and against itself. A reason says why it is
// inconsistent, which leaves the run with no result (plan task t-build-tester, "Ends of a run").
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
	results, err := bepTargetResults(objects[BuildBEPObject])
	if err != nil {
		return buildPartOutcome{}, fmt.Sprintf("part %d: %v", part.Part, err)
	}
	planned := map[string]bool{}
	for _, target := range p.Targets {
		planned[target.Label] = true
	}
	for label := range results {
		if !planned[label] {
			return buildPartOutcome{}, fmt.Sprintf("the plan left out target %s, which part %d built", label, part.Part)
		}
	}
	var out buildPartOutcome
	hasTest := false
	for _, label := range want {
		hasTest = hasTest || tests[label]
		switch results[label] {
		case 0:
			return buildPartOutcome{}, fmt.Sprintf("target %s of part %d has no result", label, part.Part)
		case buildTargetFailed, buildTargetBlocked:
			out.failed = append(out.failed, label)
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
	if len(out.failed) > 0 {
		if data, ok := objects[BuildFailedObject]; ok {
			out.evidence = DecodeFailedTargets(data)
		} else {
			file := &FailedTargetsFile{Version: FailedTargetsVersion, TargetsOnly: true, Reason: "the part stored no failed-target file"}
			for _, label := range out.failed {
				status := "FAILED"
				if results[label] == buildTargetBlocked {
					status = "ABORTED"
				}
				file.Targets = append(file.Targets, FailedTarget{Label: label, Status: status})
			}
			out.evidence = FailedTargetEvidence{File: file}
		}
	}
	return out, ""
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
