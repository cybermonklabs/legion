package mergebot

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

const (
	FailedTargetsArtifactPrefix = "bazel-failed-"
	FailedTargetsName           = "failed-targets.json"
	FailedTargetsStep           = "Judge this leg"
	FailedTargetsVersion        = 2
	FailedTargetsVersionOne     = 1
)

var FailedStatuses = []string{"FAILED", "FAILED_TO_BUILD", "FLAKY", "REMOTE_FAILURE", "TIMEOUT"}

// FailedTargetsFile is a test leg's failed-target file. GlobalFiles names each checkout file that a
// member reaches only by changing that path; the writer keeps its base name among GlobalNames for a
// reader that does not read GlobalFiles, and this reader does not read that base name as global in
// every directory. LeftOut is the count of failed targets the writer left out of the file; a file
// without it, as an older writer writes it, shows a target left out by LeftOutUnread.
type FailedTargetsFile struct {
	Version            int            `json:"version"`
	Complete           bool           `json:"complete"`
	TargetsOnly        bool           `json:"targets_only,omitempty"`
	Reason             string         `json:"reason,omitempty"`
	Infrastructure     string         `json:"infrastructure,omitempty"`
	InfrastructureExit int32          `json:"infrastructure_exit,omitempty"`
	OOMKills           *OOMKills      `json:"oom_kills,omitempty"`
	OOMControl         string         `json:"oom_control,omitempty"`
	GlobalNames        []string       `json:"global_names"`
	GlobalSuffixes     []string       `json:"global_suffixes"`
	GlobalDirs         []string       `json:"global_dirs"`
	GlobalFiles        []string       `json:"global_files,omitempty"`
	Packages           []string       `json:"packages"`
	ExecutedFiles      *[]string      `json:"executed_files,omitempty"`
	Targets            []FailedTarget `json:"targets"`
	BazelOptions       []string       `json:"bazel_options,omitempty"`
	LegDefects         *[]string      `json:"leg_defects,omitempty"`
	LeftOut            *int           `json:"failed_targets_left_out,omitempty"`
}

type FailedTargetEvidence struct {
	File        *FailedTargetsFile
	DecodeError error
}

func (e FailedTargetEvidence) Present() bool {
	return e.File != nil || e.DecodeError != nil
}

// DecodeFailedTargets decodes a failed-target file. It first rewrites each NUL escape of a copy of
// the file as U+FFFD (nuljson.WithoutNul), so that the file's text equals what BuildEvent.MarshalJSON
// journals, and a group's failure compares equal to main's journaled failure with the same text.
func DecodeFailedTargets(data []byte) FailedTargetEvidence {
	if data == nil {
		return FailedTargetEvidence{}
	}
	file := new(FailedTargetsFile)
	if err := json.Unmarshal(nuljson.WithoutNul(slices.Clone(data)), file); err != nil {
		return FailedTargetEvidence{DecodeError: err}
	}
	return FailedTargetEvidence{File: file}
}

func (f *FailedTargetsFile) supportedVersion() bool {
	return f.Version == FailedTargetsVersion || f.Version == FailedTargetsVersionOne
}

// HasGraph is whether the file names the build graph's packages and global files, without which a
// removed or global file could reach a failed target unseen.
func (f *FailedTargetsFile) HasGraph() bool {
	return len(f.Packages) != 0 && len(f.GlobalNames) != 0
}

func (f *FailedTargetsFile) usesMemberChanges() bool {
	if f == nil || !f.supportedVersion() || f.TargetsOnly || !f.HasGraph() {
		return false
	}
	if f.Infrastructure != "" && !f.BuildServiceMark() {
		return slices.Contains(buildServiceExits, f.InfrastructureExit)
	}
	return slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
		return slices.Contains(FailedStatuses, t.Status) && (t.knownFailure() || t.BuildServiceFailure())
	})
}

const interruptedExit = 8

var buildServiceExits = []int32{32, 34, 36, 38, 39}

func (f *FailedTargetsFile) noResult(members []MemberChange, staging bool) bool {
	if f.TargetsOnly || f.Infrastructure == "" {
		return false
	}
	if f.InfrastructureExit == interruptedExit {
		return true
	}
	if !slices.Contains(buildServiceExits, f.InfrastructureExit) || !f.HasGraph() || f.ExecutedFiles == nil || f.leavesOutAFailedTarget() ||
		slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
			return slices.Contains(FailedStatuses, t.Status) && t.UnknownBuildFailure() != "" && !t.BuildServiceFailure()
		}) {
		return false
	}
	rule := newReachRule(f)
	executed := make(map[string]bool, len(*f.ExecutedFiles))
	for _, p := range *f.ExecutedFiles {
		executed[p] = true
	}
	return !slices.ContainsFunc(members, func(m MemberChange) bool { return rule.reaches(m, executed) }) &&
		!slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
			return slices.Contains(FailedStatuses, t.Status) && !t.inputLost() && rule.reachedBy(members, t, f.byNamedPaths(t, staging))
		})
}

func (f *FailedTargetsFile) byNamedPaths(t FailedTarget, staging bool) bool {
	return staging && f.Version == FailedTargetsVersion && t.Status == "FAILED" && t.WholeTree && len(t.NamedPaths) > 0
}

// LeftOutUnread ends the leg defect the failed-target writer records for a failed target it leaves
// out of the file because the files the target reads did not read whole. The reader reads it only
// in a file with no count of the failed targets left out, as an older writer writes it.
const LeftOutUnread = " is left out, as the files it reads did not read whole"

func (f *FailedTargetsFile) leavesOutAFailedTarget() bool {
	if f.LeftOut != nil {
		return *f.LeftOut != 0
	}
	return f.LegDefects == nil || slices.ContainsFunc(*f.LegDefects, func(d string) bool { return strings.HasSuffix(d, LeftOutUnread) })
}

// BuildServiceMark is whether the file's infrastructure mark is the one the writer gives a target
// that failed for a fault of the build service, so that the mark names no other fault.
func (f *FailedTargetsFile) BuildServiceMark() bool {
	return !f.TargetsOnly && f.Infrastructure != "" && f.InfrastructureExit == 0 && slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
		return slices.Contains(FailedStatuses, t.Status) && t.BuildServiceFailure() && t.BuildFailureMark() == f.Infrastructure
	})
}

type OOMKills struct {
	Machine *int `json:"machine"`
	Cgroup  *int `json:"cgroup"`
}

type OOMReading struct {
	VMStat  OOMCounter `json:"vmstat"`
	Cgroup  OOMCounter `json:"cgroup"`
	Control string     `json:"control"`
}

type OOMCounter struct {
	Before *int `json:"before"`
	After  *int `json:"after"`
}

func (c OOMCounter) Rise() *int {
	if c.Before == nil || c.After == nil || *c.Before < 0 || *c.After < *c.Before {
		return nil
	}
	n := *c.After - *c.Before
	return &n
}

func (o OOMReading) Kills() *OOMKills {
	return &OOMKills{Machine: o.VMStat.Rise(), Cgroup: o.Cgroup.Rise()}
}

func (o *OOMKills) unknownCause() string {
	if o == nil {
		return "the artifact has no readable out-of-memory kill counts"
	}
	for _, n := range []*int{o.Machine, o.Cgroup} {
		if n != nil && *n > 0 {
			return "an out-of-memory kill count rose while Bazel ran"
		}
	}
	if o.Machine != nil && *o.Machine == 0 || o.Cgroup != nil && *o.Cgroup == 0 {
		return ""
	}
	return "no out-of-memory kill count read before and after Bazel ran"
}

type FailedTarget struct {
	Label           string   `json:"label"`
	Status          string   `json:"status"`
	Inputs          []string `json:"inputs"`
	FailedInputKeys []string `json:"failed_input_keys,omitempty"`
	Class           string   `json:"class,omitempty"`
	Infrastructure  bool     `json:"infrastructure,omitempty"`
	Log             string   `json:"log,omitempty"`
	Exit            int32    `json:"exit,omitempty"`
	WholeTree       bool     `json:"whole_tree,omitempty"`
	Records         []string `json:"records,omitempty"`
	NamedPaths      []string `json:"named_paths,omitempty"`
	Defects         []string `json:"defects,omitempty"`
}

type MemberChange struct {
	Number    int
	Files     []string
	Added     []string
	Removed   []string
	Truncated bool
}

type CauseVerdict string

const (
	CauseLands     CauseVerdict = "lands"
	CauseLeaves    CauseVerdict = "leaves"
	CauseSplits    CauseVerdict = "splits"
	CauseRunsAgain CauseVerdict = "runs_again"
)

type CauseTarget struct {
	Label        string
	Status       string
	Members      []int
	Keys         []string
	Log          string
	Unknown      string
	BuildService bool
	NoResult     bool
}

// Cause is why a run failed. UnknownNamesOnlyMembers is whether Unknown is the bot's own words,
// which name no pull request but members of the run. It is false where Unknown copies the name of
// a job, the label of a target or the text of a file, since these can name any pull request.
// NoResult names the failed jobs that gave no result, so the run goes again: a job whose Bazel
// ended for a fault of the build service, where no member's change can have caused that end, and a
// job where the build service lost an input of a failed target that a member's change reaches. A
// failure of the build service has no member as its cause, so that target names no member; it is
// a CauseTarget with BuildService and NoResult both set.
type Cause struct {
	Unknown                 string
	UnknownNamesOnlyMembers bool
	NoResult                []string
	Complete                bool
	Targets                 []CauseTarget
	Cancelled               bool
	BaseRuns                []BaseRun
	BaseBuilds              []BuildRunRef
	Omitted                 []OmittedTarget
}

func FindCause(jobs []FailedJob, members []MemberChange) Cause {
	return findCause(jobs, members, false, nil)
}

func FindStagingCause(jobs []FailedJob, members []MemberChange, base []BaseFile) Cause {
	return findCause(jobs, members, true, validBaseFiles(base))
}

func findCause(jobs []FailedJob, members []MemberChange, staging bool, base []BaseFile) Cause {
	c := Cause{Complete: true}
	for _, member := range members {
		if member.Truncated {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("the changes of member #%d are truncated or unavailable at the tested head", member.Number), true
			break
		}
	}
	if len(jobs) == 0 {
		return Cause{Unknown: "the run has no failed-target file, so no build graph names the inputs of its failed targets", UnknownNamesOnlyMembers: true}
	}
	for i, job := range jobs {
		if err := job.Evidence.DecodeError; err != nil {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d: %v", i+1, err), false
			continue
		}
		f := job.Evidence.File
		if f == nil {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed job %d of the run wrote no failed-target file", i+1), true
			continue
		}
		if !f.supportedVersion() {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d is of version %d, and this reader reads versions %d and %d", i+1, f.Version, FailedTargetsVersionOne, FailedTargetsVersion), true
			continue
		}
		noResult := f.noResult(members, staging)
		marked := f.Infrastructure != "" && !noResult && !f.BuildServiceMark()
		if marked {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d: %s, so it names no member", i+1, f.Infrastructure), false
		}
		if f.TargetsOnly {
			c.Complete = false
			if why := f.OOMKills.unknownCause(); why != "" && f.Infrastructure == "" {
				c.Unknown, c.UnknownNamesOnlyMembers = why, true
			}
			before := len(c.Targets)
			for _, target := range f.Targets {
				if slices.Contains(FailedStatuses, target.Status) {
					ct := CauseTarget{Label: target.Label, Status: target.Status, Log: target.Log, Unknown: target.UnknownBuildFailure()}
					if ct.Unknown == "" && target.Exit >= 128 {
						ct.Unknown = signalFailure(target.Exit)
					}
					if ct.Unknown != "" && f.Infrastructure == "" {
						c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed target %s of file %d failed %s, so it names no member", target.Label, i+1, ct.Unknown), false
					}
					c.Targets = append(c.Targets, ct)
				}
			}
			if len(c.Targets) == before && f.Infrastructure == "" {
				c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d names no failed target for its failed job", i+1), true
			}
			continue
		}
		if noResult {
			c.NoResult = append(c.NoResult, job.Name)
			for _, t := range f.Targets {
				if slices.Contains(FailedStatuses, t.Status) {
					c.Targets = append(c.Targets, CauseTarget{Label: t.Label, Status: t.Status, Log: t.Log, Unknown: t.UnknownBuildFailure(), NoResult: true})
				}
			}
			continue
		}
		if !f.HasGraph() {
			if !marked {
				c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d names no packages or global files, so a removed or global file could reach a target unseen", i+1), true
			}
			continue
		}
		if len(f.Targets) == 0 {
			if !marked {
				c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d names no failed target for its failed job", i+1), true
			}
			continue
		}
		// Version 1 did not check whether tests could reach shared state outside the sandbox.
		fileComplete := f.Complete && f.Version == FailedTargetsVersion
		remainingComplete := f.LegDefects != nil && len(*f.LegDefects) == 0
		omitted, service, lost := false, false, false
		var comparison map[string][]baseFailure
		if f.Version == FailedTargetsVersion && (f.Infrastructure == "" || f.BuildServiceMark()) && len(base) > 0 {
			comparison = baseFailuresOf(job.Name, f.BazelOptions, base)
		}
		var rule reachRule
		if len(members) != 0 {
			rule = newReachRule(f)
		}
		for _, t := range f.Targets {
			if !slices.Contains(FailedStatuses, t.Status) {
				// A target that did not fail (one that never ran has no status) shows nothing a
				// member broke, so it names no member, and the run is not shown whole.
				fileComplete, remainingComplete = false, false
				continue
			}
			if t.Status == "FAILED" && len(t.Records) > 0 {
				known, refs := compareBaseFailure(t.Records, comparison[t.Label])
				runs, builds := splitBaseRefs(refs)
				c.BaseRuns = append(c.BaseRuns, runs...)
				c.BaseBuilds = append(c.BaseBuilds, builds...)
				if known {
					c.Omitted = append(c.Omitted, OmittedTarget{Job: job.Name, Label: t.Label, BaseRuns: runs, BaseBuilds: builds})
					omitted = true
					continue
				}
			}
			ct := CauseTarget{Label: t.Label, Status: t.Status, Keys: slices.Clone(t.FailedInputKeys), Log: t.Log, Unknown: t.UnknownBuildFailure()}
			if t.BuildServiceFailure() && !rule.reachedBy(members, t, f.byNamedPaths(t, staging)) {
				ct.BuildService, service = true, true
				c.Targets = append(c.Targets, ct)
				continue
			}
			if t.inputLost() {
				ct.BuildService, ct.NoResult, lost = true, true, true
				c.Targets = append(c.Targets, ct)
				continue
			}
			if len(t.Defects) > 0 {
				remainingComplete = false
			}
			if len(t.Inputs) == 0 {
				// Every rule reads its own BUILD file, so a target with no inputs is one whose
				// inputs the writer could not read: it cannot show that no member reaches it.
				fileComplete, remainingComplete = false, false
			}
			if ct.Unknown != "" {
				c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed target %s of file %d failed to build %s, so it names no member", t.Label, i+1, ct.Unknown), false
				c.Targets = append(c.Targets, ct)
				continue
			}
			if len(members) != 0 {
				ct.Members = rule.causers(members, t, f.byNamedPaths(t, staging))
			}
			c.Targets = append(c.Targets, ct)
		}
		if lost {
			c.NoResult = append(c.NoResult, job.Name)
		}
		if omitted {
			fileComplete = remainingComplete
		} else if (service || lost) && f.IncompleteOnlyForBuildService() {
			fileComplete = true
		}
		c.Complete = c.Complete && fileComplete
	}
	if len(c.Targets) == 0 && len(c.Omitted) == 0 && c.Unknown == "" && len(c.NoResult) == 0 {
		return Cause{Unknown: "the failed-target files name no failed target, so the run failed outside them", UnknownNamesOnlyMembers: true}
	}
	c.BaseRuns = uniqueBaseRuns(c.BaseRuns)
	c.BaseBuilds = uniqueBaseBuilds(c.BaseBuilds)
	return c
}

const ownBuildFailureClass = "spawn.NON_ZERO_EXIT"

func InfrastructureBuildFailureClass(class string) bool {
	return class != "" && class != ownBuildFailureClass
}

var lostInputClasses = []string{"execution.ACTION_INPUT_LOST", "actionRewinding.LOST_INPUT_TOO_MANY_TIMES"}

var buildServiceClasses = append([]string{"spawn.REMOTE_CACHE_EVICTED"}, lostInputClasses...)

// BuildServiceFailure is whether the target failed to build with a class Bazel gives for a blob or
// an input the remote cache lost. Bazel gives spawn.REMOTE_CACHE_EVICTED also where it cannot write
// a parameter file whose name the rule decides, so such a target names no member only where no
// member's change reaches it; where one does, its cause is unknown. An input the cache lost names
// no member wherever it is: where a member's change reaches its target, the job has no result, and
// the run goes again.
func (t FailedTarget) BuildServiceFailure() bool {
	return t.Status == "FAILED_TO_BUILD" && t.Infrastructure && slices.Contains(buildServiceClasses, t.Class)
}

func (t FailedTarget) inputLost() bool {
	return t.BuildServiceFailure() && slices.Contains(lostInputClasses, t.Class)
}

// IncompleteOnlyForBuildService is whether a version 2 file is incomplete only for the defects of
// targets that failed for a fault of the build service, whose rules gave no result to judge: the
// writer found no leg defect, and every other target failed with its inputs read and no defect.
func (f *FailedTargetsFile) IncompleteOnlyForBuildService() bool {
	if f.Complete || f.Version != FailedTargetsVersion || f.LegDefects == nil || len(*f.LegDefects) != 0 {
		return false
	}
	service := false
	for _, t := range f.Targets {
		switch {
		case t.BuildServiceFailure():
			service = true
		case !slices.Contains(FailedStatuses, t.Status) || len(t.Defects) > 0 || len(t.Inputs) == 0:
			return false
		}
	}
	return service
}

// BuildFailureMark is the infrastructure mark the failed-target writer gives a file for this
// target's failure, or "" for a failure that is its action's own.
func (t FailedTarget) BuildFailureMark() string {
	if why := t.UnknownBuildFailure(); why != "" {
		return fmt.Sprintf("%s failed to build %s", t.Label, why)
	}
	return ""
}

func (t FailedTarget) knownFailure() bool {
	return t.Status != "FAILED_TO_BUILD" || (!t.Infrastructure && t.Exit < 128 && t.Class != "" && t.Log != "")
}

func (t FailedTarget) UnknownBuildFailure() string {
	switch {
	case t.knownFailure():
		return ""
	case t.Infrastructure:
		return fmt.Sprintf("for a cause of infrastructure (%s)", t.Class)
	case t.Exit >= 128:
		return signalFailure(t.Exit)
	case t.Class == "":
		return "with no failure class"
	default:
		return fmt.Sprintf("with no log (%s)", t.Class)
	}
}

func signalFailure(exit int32) string {
	if exit > 128 && exit <= 128+64 {
		return fmt.Sprintf("when a signal ended it (signal %d, exit %d)", exit-128, exit)
	}
	return fmt.Sprintf("with exit %d, 128 or more, as a signal or a crash leaves it", exit)
}

func (c Cause) Verdict() (CauseVerdict, []int) {
	if c.Unknown != "" {
		return CauseSplits, nil
	}
	var leave []int
	several := false
	for _, t := range c.Targets {
		switch len(t.Members) {
		case 0:
		case 1:
			leave = append(leave, t.Members[0])
		default:
			several = true
		}
	}
	if len(leave) > 0 {
		slices.Sort(leave)
		return CauseLeaves, slices.Compact(leave)
	}
	if several || !c.Complete {
		return CauseSplits, nil
	}
	if c.Cancelled || len(c.NoResult) > 0 {
		return CauseRunsAgain, nil
	}
	return CauseLands, nil
}

type reachRule struct {
	globalNames    map[string]bool
	globalFiles    map[string]bool
	globalSuffixes []string
	globalDirs     []string
	packages       map[string]bool
}

func newReachRule(f *FailedTargetsFile) reachRule {
	r := reachRule{globalNames: map[string]bool{}, globalFiles: map[string]bool{}, globalSuffixes: f.GlobalSuffixes, globalDirs: f.GlobalDirs, packages: map[string]bool{}}
	for _, n := range f.GlobalNames {
		r.globalNames[n] = true
	}
	for _, p := range f.GlobalFiles {
		r.globalFiles[p] = true
		delete(r.globalNames, path.Base(p))
	}
	for _, p := range f.Packages {
		r.packages[p] = true
	}
	return r
}

func (r reachRule) global(p string) bool {
	base := path.Base(p)
	if r.globalFiles[p] || r.globalNames[base] {
		return true
	}
	for _, s := range r.globalSuffixes {
		if s != "" && strings.HasSuffix(base, s) {
			return true
		}
	}
	for _, d := range r.globalDirs {
		if d != "" && strings.HasPrefix(p, strings.TrimSuffix(d, "/")+"/") {
			return true
		}
	}
	return false
}

func (r reachRule) pkg(p string) (string, bool) {
	for dir := path.Dir(p); ; dir = path.Dir(dir) {
		key := dir
		if dir == "." {
			key = ""
		}
		if r.packages[key] {
			return key, true
		}
		if dir == "." || dir == "/" {
			return "", false
		}
	}
}

func (r reachRule) reaches(m MemberChange, inputs map[string]bool) bool {
	readsBuildOf := func(pkg string) bool {
		return inputs[path.Join(pkg, "BUILD.bazel")] || inputs[path.Join(pkg, "BUILD")]
	}
	for _, list := range [][]string{m.Files, m.Added, m.Removed} {
		for _, p := range list {
			if r.global(p) || inputs[p] {
				return true
			}
		}
	}
	for _, p := range m.Added {
		if base := path.Base(p); base == "BUILD" || base == "BUILD.bazel" {
			if pkg, ok := r.pkg(path.Dir(p)); ok && readsBuildOf(pkg) {
				return true
			}
		}
	}
	for _, p := range m.Removed {
		if pkg, ok := r.pkg(p); ok && readsBuildOf(pkg) {
			return true
		}
	}
	return false
}

func (r reachRule) causers(members []MemberChange, t FailedTarget, named bool) []int {
	var found []int
	if named {
		paths := r.namedReach(t)
		for _, m := range members {
			if r.reachesNamed(m, paths) {
				found = append(found, m.Number)
			}
		}
	} else {
		inputs := make(map[string]bool, len(t.Inputs))
		for _, p := range t.Inputs {
			inputs[p] = true
		}
		for _, m := range members {
			if r.reaches(m, inputs) {
				found = append(found, m.Number)
			}
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func (r reachRule) reachedBy(members []MemberChange, t FailedTarget, named bool) bool {
	return len(members) > 0 && (len(t.Inputs) == 0 && !named || len(r.causers(members, t, named)) > 0)
}
