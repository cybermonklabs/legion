package mergebot

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

const (
	FailedTargetsArtifactPrefix = "bazel-failed-"
	FailedTargetsName           = "failed-targets.json"
	FailedTargetsStep           = "Judge this leg"
	FailedTargetsVersion        = 2
	FailedTargetsVersionOne     = 1
)

var FailedStatuses = []string{"FAILED", "FAILED_TO_BUILD", "FLAKY", "REMOTE_FAILURE", "TIMEOUT"}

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
	Packages           []string       `json:"packages"`
	Targets            []FailedTarget `json:"targets"`
	BazelOptions       []string       `json:"bazel_options,omitempty"`
	LegDefects         *[]string      `json:"leg_defects,omitempty"`
}

type FailedTargetEvidence struct {
	File        *FailedTargetsFile
	DecodeError error
}

func (e FailedTargetEvidence) Present() bool {
	return e.File != nil || e.DecodeError != nil
}

func DecodeFailedTargets(data []byte) FailedTargetEvidence {
	if data == nil {
		return FailedTargetEvidence{}
	}
	file := new(FailedTargetsFile)
	if err := json.Unmarshal(data, file); err != nil {
		return FailedTargetEvidence{DecodeError: err}
	}
	return FailedTargetEvidence{File: file}
}

func (f *FailedTargetsFile) supportedVersion() bool {
	return f.Version == FailedTargetsVersion || f.Version == FailedTargetsVersionOne
}

func (f *FailedTargetsFile) hasGraph() bool {
	return len(f.Packages) != 0 && len(f.GlobalNames) != 0
}

func (f *FailedTargetsFile) usesMemberChanges() bool {
	return f != nil && f.supportedVersion() && !f.TargetsOnly && (f.Infrastructure == "" || f.buildServiceMark()) && f.hasGraph() &&
		slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
			return slices.Contains(FailedStatuses, t.Status) && t.knownFailure()
		})
}

// noResult is whether the writer marked the file for a Bazel exit of the build service's own
// fault: none of 0, 1 and 3, and not 2 (a bad option) or 4 (no test target), which a member's
// options or targets can cause.
func (f *FailedTargetsFile) noResult() bool {
	return !f.TargetsOnly && f.Infrastructure != "" && f.InfrastructureExit != 0 && f.InfrastructureExit != 2 && f.InfrastructureExit != 4
}

// buildServiceMark is whether the writer marked the file only for a target of the file that failed
// to build for a fault of the build service. The writer marks a run for its exit and for an
// out-of-memory kill before any target, so the mark of a target rules both out.
func (f *FailedTargetsFile) buildServiceMark() bool {
	return !f.TargetsOnly && f.Infrastructure != "" && f.InfrastructureExit == 0 && slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
		return slices.Contains(FailedStatuses, t.Status) && t.buildServiceFailure() && t.BuildFailureMark() == f.Infrastructure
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
	Label   string
	Status  string
	Members []int
	Keys    []string
	Log     string
	Unknown string
}

// Cause is why a run failed. UnknownNamesOnlyMembers is whether Unknown is the bot's own words,
// which name no pull request but members of the run. It is false where Unknown copies the name of
// a job, the label of a target or the text of a file, since these can name any pull request.
// NoResult names the failed jobs whose Bazel ended for a fault of the build service: they gave no
// result, so the run goes again.
type Cause struct {
	Unknown                 string
	UnknownNamesOnlyMembers bool
	NoResult                []string
	Complete                bool
	Targets                 []CauseTarget
	Cancelled               bool
	BaseRuns                []BaseRun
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
		if f.Infrastructure != "" && !f.noResult() && !f.buildServiceMark() {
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
		if f.noResult() {
			// A run Bazel ended for the build service's fault shows no member's failure, even in
			// the targets it reported failed.
			c.NoResult = append(c.NoResult, job.Name)
			for _, t := range f.Targets {
				if slices.Contains(FailedStatuses, t.Status) {
					c.Targets = append(c.Targets, CauseTarget{Label: t.Label, Status: t.Status, Log: t.Log, Unknown: t.UnknownBuildFailure()})
				}
			}
			continue
		}
		if !f.hasGraph() {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d names no packages or global files, so a removed or global file could reach a target unseen", i+1), true
			continue
		}
		if len(f.Targets) == 0 {
			c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed-target file %d names no failed target for its failed job", i+1), true
			continue
		}
		// Version 1 did not check whether tests could reach shared state outside the sandbox.
		fileComplete := f.Complete && f.Version == FailedTargetsVersion
		remainingComplete := f.LegDefects != nil && len(*f.LegDefects) == 0
		omitted := false
		var comparison map[string][]baseFailure
		if f.Version == FailedTargetsVersion && (f.Infrastructure == "" || f.buildServiceMark()) && len(base) > 0 {
			comparison = baseFailuresOf(job.Name, f.BazelOptions, base)
		}
		var rule reachRule
		for _, t := range f.Targets {
			if !slices.Contains(FailedStatuses, t.Status) {
				// A target that did not fail (one that never ran has no status) shows nothing a
				// member broke, so it names no member, and the run is not shown whole.
				fileComplete, remainingComplete = false, false
				continue
			}
			if t.Status == "FAILED" && len(t.Records) > 0 {
				known, refs := compareBaseFailure(t.Records, comparison[t.Label])
				c.BaseRuns = append(c.BaseRuns, refs...)
				if known {
					c.Omitted = append(c.Omitted, OmittedTarget{Job: job.Name, Label: t.Label, BaseRuns: refs})
					omitted = true
					continue
				}
			}
			if len(t.Defects) > 0 {
				remainingComplete = false
			}
			if len(t.Inputs) == 0 {
				// Every rule reads its own BUILD file, so a target with no inputs is one whose
				// inputs the writer could not read: it cannot show that no member reaches it.
				fileComplete, remainingComplete = false, false
			}
			ct := CauseTarget{Label: t.Label, Status: t.Status, Keys: slices.Clone(t.FailedInputKeys), Log: t.Log, Unknown: t.UnknownBuildFailure()}
			if ct.Unknown != "" {
				if !t.buildServiceFailure() {
					c.Unknown, c.UnknownNamesOnlyMembers = fmt.Sprintf("failed target %s of file %d failed to build %s, so it names no member", t.Label, i+1, ct.Unknown), false
				}
				c.Targets = append(c.Targets, ct)
				continue
			}
			if len(members) != 0 {
				if rule.packages == nil {
					rule = newReachRule(f)
				}
				if staging && f.Version == FailedTargetsVersion && t.WholeTree && len(t.NamedPaths) > 0 {
					named := rule.namedReach(t)
					for _, m := range members {
						if rule.reachesNamed(m, named) {
							ct.Members = append(ct.Members, m.Number)
						}
					}
				} else {
					inputs := make(map[string]bool, len(t.Inputs))
					for _, p := range t.Inputs {
						inputs[p] = true
					}
					for _, m := range members {
						if rule.reaches(m, inputs) {
							ct.Members = append(ct.Members, m.Number)
						}
					}
				}
				slices.Sort(ct.Members)
				ct.Members = slices.Compact(ct.Members)
			}
			c.Targets = append(c.Targets, ct)
		}
		if omitted {
			fileComplete = remainingComplete
		}
		c.Complete = c.Complete && fileComplete
	}
	if len(c.Targets) == 0 && len(c.Omitted) == 0 && c.Unknown == "" && len(c.NoResult) == 0 {
		return Cause{Unknown: "the failed-target files name no failed target, so the run failed outside them", UnknownNamesOnlyMembers: true}
	}
	c.BaseRuns = uniqueBaseRuns(c.BaseRuns)
	return c
}

const ownBuildFailureClass = "spawn.NON_ZERO_EXIT"

func InfrastructureBuildFailureClass(class string) bool {
	return class != "" && class != ownBuildFailureClass
}

// buildServiceClasses are the failure classes of a build action that only the build service
// causes: a lost cache entry or input, a worker that did not answer, a sandbox's Docker command.
// A timeout, a lack of memory and a class not listed here are ones an action's own work can cause.
var buildServiceClasses = []string{
	"spawn.REMOTE_CACHE_EVICTED", "spawn.EXEC_IO_EXCEPTION", "execution.ACTION_INPUT_LOST", "execution.ACTION_INPUT_READ_IO_EXCEPTION",
	"actionRewinding.LOST_INPUT_TOO_MANY_TIMES", "worker.NO_RESPONSE", "worker.BORROW_FAILURE", "worker.PREPARE_FAILURE",
	"worker.PREFETCH_FAILURE", "sandbox.DOCKER_COMMAND_FAILURE",
}

func (t FailedTarget) buildServiceFailure() bool {
	return t.Status == "FAILED_TO_BUILD" && t.Infrastructure && slices.Contains(buildServiceClasses, t.Class)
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
	globalSuffixes []string
	globalDirs     []string
	packages       map[string]bool
}

func newReachRule(f *FailedTargetsFile) reachRule {
	r := reachRule{globalNames: map[string]bool{}, globalSuffixes: f.GlobalSuffixes, globalDirs: f.GlobalDirs, packages: map[string]bool{}}
	for _, n := range f.GlobalNames {
		r.globalNames[n] = true
	}
	for _, p := range f.Packages {
		r.packages[p] = true
	}
	return r
}

func (r reachRule) global(p string) bool {
	base := path.Base(p)
	if r.globalNames[base] {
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
