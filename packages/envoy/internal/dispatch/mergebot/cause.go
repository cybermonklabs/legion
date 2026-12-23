package mergebot

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// The failed-target format records the build graph a cause can use, with
// one file for each failed job of a CI run. A CI producer step must collect the
// job's failed targets and their input files, then upload the file as the artifact
// FailedTargetsArtifactPrefix + "<check run id>". The attempt's jobs list supplies
// that id in each job's check_run_url (delivery.FetchedJob.CheckRunID). The zip must
// hold only FailedTargetsName, which delivery.ReadArtifactFile reads.
//
// ci.yaml's test legs are the producer: on a merge group and on the bot's staging run, a leg whose
// verdict step failed writes the file (merge-bot-check failed-targets) and uploads it. A run with
// no file leaves its causes unknown. A missing file can also mean that a job
// failed outside the leg's verdict step or before the producer could run.
//
// A file may explain only the targets of the verdict step identified by
// FailedTargetsStep, not other work in the job. The caller passes a file only
// when that step is the job's sole failed step. Every other failed job contributes
// nil, an unexplained failure, whatever artifact it uploaded.
//
// A job GitHub cancelled while another job of the run failed (the matrix's fail-fast) never ran
// its tests, so it is no failed job: it adds no entry and leaves the run explained, but it forbids
// the group to land, since the tests it held did not pass (Cause.Cancelled). Leaving and splitting
// build and test the rest again, so they need only the failed jobs explained: with every failed
// job explained, the one member the failures reach leaves, several split, and with none the group
// runs again (CauseRunsAgain) rather than landing. A cancelled job in a run where no job failed is
// an unexplained failure, a nil entry, and the group splits.
const (
	FailedTargetsArtifactPrefix = "bazel-failed-"
	FailedTargetsName           = "failed-targets.json"
	// FailedTargetsStep identifies the verdict step a failed-target file may explain.
	FailedTargetsStep = "Judge this leg"
	// FailedTargetsVersion is the version of the file's format. A change to what a field means
	// takes a new version. Version 2 holds complete to the sandbox and shared-server limits; the
	// reader reads a version-1 file (FailedTargetsVersionOne) as incomplete, and names no cause
	// from a file of any other version.
	FailedTargetsVersion = 2
	// FailedTargetsVersionOne is the version whose complete did not hold those limits.
	FailedTargetsVersionOne = 1
)

// FailedStatuses are the test-summary statuses of a target that failed: the only statuses a
// failed target of the file may have. A target with another status names no member.
var FailedStatuses = []string{"FAILED", "FAILED_TO_BUILD", "FLAKY", "REMOTE_FAILURE", "TIMEOUT"}

// FailedTargetsFile is the failed-target file's JSON object. Its fields:
//
//   - version: FailedTargetsVersion.
//   - complete: true when every target the leg asked for ran to a result, so each target that
//     failed is in targets and every other target passed, and each failed target's result depends
//     on its declared inputs alone. The ordinary run's build events post every event they announce
//     and hold the command's start, its finish and the stream's last event; Bazel ended SUCCESS
//     (exit 0), TESTS_FAILED (exit 3, with a failed test named) or BUILD_FAILURE (exit 1, with a
//     target that failed to build named); every configured target
//     completed, and every test has a summary of its own result, except a target skipped as
//     incompatible with the platform; no target or pattern was aborted for another reason; the
//     canonical command line names the deleted packages; each failed target's inputs read and
//     resolve to files of the checkout; and no failed target can read a state no input shows: no
//     tag or attribute runs it outside Bazel's sandbox (the tags no-sandbox and local, the rule's
//     local = True), lets it reach the network (requires-network), gives it a server the job's
//     tests share (job-service=<service>), or marks its result as one its inputs do not decide
//     (external). A run cut or crashed before a target leaves it no result: false. Under
//     --config=ci's --keep_going a failed build stops no target it does not reach.
//     A missing field reads false.
//   - targets_only: the Bazel event stream named failures but not their input files.
//     They name no member and cannot show the run's failures are unrelated to its changes.
//   - reason: why complete is false, in words for a person; empty when it is true.
//   - infrastructure: why the leg's failure may be infrastructure's, in words for a person, empty
//     where it is not: Bazel exited with none of 0, 1 and 3, so not every target ran to a result,
//     or a target of the leg's verdict failed to build with a failure that names no member
//     (FailedTarget.UnknownBuildFailure). The writer reads every target of the verdict for it,
//     before it leaves out a target whose inputs did not read whole and before it cuts the file to
//     the reader's limit, so neither drops it. The reader names no member from a file that has it:
//     the cause is unknown.
//   - oom_kills: how many processes the kernel's out-of-memory killer ended while the leg's Bazel
//     run lasted, as machine (the rise of /proc/vmstat's oom_kill, the whole runner's) and cgroup
//     (the rise of the job cgroup's memory.events oom_kill), each null where it could not be read
//     before and after the run, never 0 for one that could not be read. A rise in either marks the
//     file infrastructure: such a kill can end the compiler or linker that rules_go's builder runs,
//     and the builder then exits 1, as it does for a compile error. Absent from a file of a writer
//     that read no counts.
//   - oom_control: what the leg's planted kill, which shows each count can see one, did: `ran`, or
//     `not_run (exit N)` where it could not run (a job container has no systemd) and the counts are
//     used as read, unproven. Where it ran, a count it did not raise reads as null.
//   - global_names, global_suffixes: the rule for a file that no graph edge reaches and whose
//     change can change every target's actions: a path whose base name is one of global_names, or
//     ends in one of global_suffixes (Bazel's own configuration, the Starlark files that define
//     rules, macros and module extensions, and the files the module extensions read).
//   - global_dirs: optional directories whose files reach every target. The producer
//     may write an empty list and add the files actually executed by CI to each target's inputs.
//   - packages: every Bazel package of the job's checkout, as the directory, relative to the
//     workspace, that holds its BUILD or BUILD.bazel file; "" is the root package. A directory the
//     command's --deleted_packages names is no package (its files are plain files of the package
//     above it), so it is left out.
//   - bazel_options: the leg's canonical Bazel command options, omitted when unknown.
//   - leg_defects: reasons the leg's evidence is incomplete, excluding a target's own defects.
//     An empty list says there are no leg defects. Without the list, use complete as written.
//   - targets: each failed target whose inputs the producer read whole (the reader removes a
//     member that a target names alone, so a target with part of its inputs is left out, and
//     complete is then false), and only a target that failed: one that never ran or passed is
//     left out, complete is then false, and the reader names no member from a target whose
//     status is not one of FailedStatuses. Sorted by label, with label (as Bazel's build events name it),
//     status (the test summary's overall status: FLAKY, FAILED, TIMEOUT, REMOTE_FAILURE or
//     FAILED_TO_BUILD; FAILED_TO_BUILD also for a target that is no test and failed to build)
//     and inputs: the repository files the target reads, sorted, relative to the workspace.
//     They must cover `bazel query 'deps(<the leg's failed targets>)' --output=streamed_jsonproto`
//     at the job's checkout: each source file of the main repository in the target's transitive closure, and
//     the BUILD file of each rule of the main repository in it; each symlink those paths cross and
//     the file each ends at, and each file under a directory among them; and the files and tools
//     executed by the staging CI, since changes there change how the target runs. A target whose
//     own build failed also has class (the category and code of Bazel's failure detail, as
//     bazel-cache verdict writes it), infrastructure (whether the writer reads that class as a
//     failure that does not come from the target's own action exiting with an error: every class
//     but spawn.NON_ZERO_EXIT), log (the first line of the failing action's stderr) and exit (the
//     spawn's exit status, where Bazel's detail gives one). The reader names no member from a
//     FAILED_TO_BUILD target that is infrastructure, whose exit is 128 or more (a signal ended
//     the spawn), or that has no class or no log: its cause is unknown. A file of a writer before
//     these fields has none, so the same holds of it.
//     Whole-tree targets, marked whole_tree, depend on //:tree. A target's records are normalized
//     parts of its own failure log, and named_paths are paths Gazelle or Biome names for a
//     whole-tree failure. Its defects list tells why the target alone can make the file incomplete.
type FailedTargetsFile struct {
	Version        int            `json:"version"`
	Complete       bool           `json:"complete"`
	TargetsOnly    bool           `json:"targets_only,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Infrastructure string         `json:"infrastructure,omitempty"`
	OOMKills       *OOMKills      `json:"oom_kills,omitempty"`
	OOMControl     string         `json:"oom_control,omitempty"`
	GlobalNames    []string       `json:"global_names"`
	GlobalSuffixes []string       `json:"global_suffixes"`
	GlobalDirs     []string       `json:"global_dirs"`
	Packages       []string       `json:"packages"`
	Targets        []FailedTarget `json:"targets"`
	BazelOptions   []string       `json:"bazel_options,omitempty"`
	LegDefects     *[]string      `json:"leg_defects,omitempty"`
}

type FailedTargetEvidence struct {
	File        *FailedTargetsFile
	DecodeError error
}

func (e FailedTargetEvidence) Present() bool {
	return e.File != nil || e.DecodeError != nil
}

// DecodeFailedTargets retains malformed JSON as unexplained work, not a transport error.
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
	return f != nil && f.supportedVersion() && !f.TargetsOnly && f.Infrastructure == "" && f.hasGraph() &&
		slices.ContainsFunc(f.Targets, func(t FailedTarget) bool {
			return slices.Contains(FailedStatuses, t.Status) && t.knownFailure()
		})
}

// OOMKills is a FailedTargetsFile's oom_kills: the rise of each out-of-memory kill count over the
// leg's Bazel run, nil where the count could not be read.
type OOMKills struct {
	Machine *int `json:"machine"`
	Cgroup  *int `json:"cgroup"`
}

// OOMReading is the runner's oom-kills.json before/after reading, not a verdict.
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

// FailedTarget is one failed target of a FailedTargetsFile.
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

// MemberChange is one pull request of a group and the files its change touches, as GitHub lists a
// pull request's files (GET /repos/{owner}/{repo}/pulls/{number}/files). Files holds each path the
// change leaves a file at: an added, modified or copied file's filename, and a renamed file's new
// one. Added holds those of Files where no file was before: an added or copied file's filename,
// and a renamed file's new one. Removed holds each path the change takes a file away from: a
// removed file's filename, and a renamed file's previous_filename. Truncated says the list
// was cut short or could not be pinned to the tested head, so it identifies no cause.
type MemberChange struct {
	Number    int
	Files     []string
	Added     []string
	Removed   []string
	Truncated bool
}

// CauseVerdict is what a red group does by its cause: one member a failed target names alone
// leaves, several split the group, and with none the failure is not the group's.
type CauseVerdict string

const (
	// CauseLands: no member's change reaches any failed target of a complete run, so the failures
	// are not the group's. The group lands, and the failures go on main's record.
	CauseLands CauseVerdict = "lands"
	// CauseLeaves: each member that a failed target names alone leaves the group, with no split,
	// and the rest is built and tested again.
	CauseLeaves CauseVerdict = "leaves"
	// CauseSplits: the cause names no single member, or is unknown. The group splits in halves.
	CauseSplits CauseVerdict = "splits"
	// CauseRunsAgain: no member's change reaches a failed target of a complete run, but a job of
	// the run was cancelled while another failed, so the tests it held never ran (Cause.Cancelled).
	// The group is built and tested again, whole, and does not land on this run.
	CauseRunsAgain CauseVerdict = "runs_again"
)

// CauseTarget is one failed target of a run and the numbers of the group's members whose change
// reaches it, ascending: none, one or several. Log is its failed build's log line, empty for none.
// Unknown is why its failed build names no member (FailedTarget.UnknownBuildFailure), empty where
// it does: its reach was not read, and Members is empty.
type CauseTarget struct {
	Label   string
	Status  string
	Members []int
	Keys    []string
	Log     string
	Unknown string
}

// Cause separates unexplained work from a reported failure whose inputs are
// missing: the latter is incomplete, not unknown, and cannot clear the group.
// Targets holds failed targets in the order of the evidence.
// Cancelled, which the reader of the run's jobs sets beside FindCause, is whether a job of the run
// was cancelled while another failed: those tests never ran, so the group cannot land on the run.
type Cause struct {
	Unknown   string
	Complete  bool
	Targets   []CauseTarget
	Cancelled bool
	BaseRuns  []BaseRun
	Omitted   []OmittedTarget
}

// FindCause keeps reported failures even when their inputs are absent and
// the failures cannot be attributed to a member.
//
// Unread member changes make the cause unknown. A known member's change reaches a failed
// target when a path it touches is a global file (global_names and global_suffixes) or lies
// under global_dirs; when a path it touches is one of the target's inputs; when a path it removes lies
// under a package (the nearest directory above it that the file's packages name) whose BUILD or
// BUILD.bazel file the target reads, since a glob of that package could have read the removed
// file, and only that package's globs could; and when a BUILD or BUILD.bazel file it adds makes a
// package below one whose BUILD file the target reads, since the new package takes its files out
// of that package's globs.
func FindCause(jobs []FailedJob, members []MemberChange) Cause {
	return findCause(jobs, members, false, nil)
}

// FindStagingCause restricts whole-tree reach and compares failures with files read at the
// staging's exact base. Other callers use FindCause, which does neither.
func FindStagingCause(jobs []FailedJob, members []MemberChange, base []BaseFile) Cause {
	return findCause(jobs, members, true, validBaseFiles(base))
}

func findCause(jobs []FailedJob, members []MemberChange, staging bool, base []BaseFile) Cause {
	c := Cause{Complete: true}
	for _, member := range members {
		if member.Truncated {
			c.Unknown = fmt.Sprintf("the changes of member #%d are truncated or unavailable at the tested head", member.Number)
			break
		}
	}
	if len(jobs) == 0 {
		return Cause{Unknown: "the run has no failed-target file, so no build graph names the inputs of its failed targets"}
	}
	for i, job := range jobs {
		if err := job.Evidence.DecodeError; err != nil {
			c.Unknown = fmt.Sprintf("failed-target file %d: %v", i+1, err)
			continue
		}
		f := job.Evidence.File
		if f == nil {
			c.Unknown = fmt.Sprintf("failed job %d of the run wrote no failed-target file", i+1)
			continue
		}
		if !f.supportedVersion() {
			c.Unknown = fmt.Sprintf("failed-target file %d is of version %d, and this reader reads versions %d and %d", i+1, f.Version, FailedTargetsVersionOne, FailedTargetsVersion)
			continue
		}
		if f.Infrastructure != "" {
			// The leg may have failed for a cause no member's change made. Its targets are still
			// read, for the run's record, but name no member.
			c.Unknown = fmt.Sprintf("failed-target file %d: %s, so it names no member", i+1, f.Infrastructure)
		}
		if f.TargetsOnly {
			c.Complete = false
			if why := f.OOMKills.unknownCause(); why != "" {
				c.Unknown = why
			}
			before := len(c.Targets)
			for _, target := range f.Targets {
				if slices.Contains(FailedStatuses, target.Status) {
					ct := CauseTarget{Label: target.Label, Status: target.Status, Unknown: target.UnknownBuildFailure()}
					if ct.Unknown == "" && target.Exit >= 128 {
						ct.Unknown = signalFailure(target.Exit)
					}
					if ct.Unknown != "" {
						c.Unknown = fmt.Sprintf("failed target %s of file %d failed %s, so it names no member", target.Label, i+1, ct.Unknown)
					}
					c.Targets = append(c.Targets, ct)
				}
			}
			if len(c.Targets) == before {
				c.Unknown = fmt.Sprintf("failed-target file %d names no failed target for its failed job", i+1)
			}
			continue
		}
		if !f.hasGraph() {
			c.Unknown = fmt.Sprintf("failed-target file %d names no packages or global files, so a removed or global file could reach a target unseen", i+1)
			continue
		}
		if len(f.Targets) == 0 {
			c.Unknown = fmt.Sprintf("failed-target file %d names no failed target for its failed job", i+1)
			continue
		}
		// Version 1 did not check whether tests could reach shared state outside the sandbox.
		fileComplete := f.Complete && f.Version == FailedTargetsVersion
		remainingComplete := f.LegDefects != nil && len(*f.LegDefects) == 0
		omitted := false
		var comparison map[string][]baseFailure
		if f.Version == FailedTargetsVersion && f.Infrastructure == "" && len(base) > 0 {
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
				c.Unknown = fmt.Sprintf("failed target %s of file %d failed to build %s, so it names no member", t.Label, i+1, ct.Unknown)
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
	if len(c.Targets) == 0 && len(c.Omitted) == 0 && c.Unknown == "" {
		return Cause{Unknown: "the failed-target files name no failed target, so the run failed outside them"}
	}
	c.BaseRuns = uniqueBaseRuns(c.BaseRuns)
	return c
}

const ownBuildFailureClass = "spawn.NON_ZERO_EXIT"

// InfrastructureBuildFailureClass reports whether a known class fails to prove a target action exited with an error.
// A missing class is unknown, not an infrastructure diagnosis.
func InfrastructureBuildFailureClass(class string) bool {
	return class != "" && class != ownBuildFailureClass
}

func (t FailedTarget) knownFailure() bool {
	return t.Status != "FAILED_TO_BUILD" || (!t.Infrastructure && t.Exit < 128 && t.Class != "" && t.Log != "")
}

// UnknownBuildFailure says why a target that failed to build shows no failure a member's change
// made, empty where it shows one or did not fail to build: its class is one the writer reads as
// infrastructure, a signal ended its spawn (exit 128 or more), or it has no class or no log line
// to show that its own action exited with an error. FindCause names no member from such a target,
// and merge-bot-check goal reads it as unread.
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

// Verdict is what the group does by the cause, and the members that leave it, ascending. An
// unknown cause splits. Each member that a failed target names alone leaves, and the rest is
// tested again with no split: a target that several members reach may be the work of one that
// leaves. With none named alone, a target that several members reach splits the group. With every
// failed target reached by no member, the group lands, but only when the cause is complete: a run
// that stopped before every target ran cannot show that the group's change breaks nothing, so it
// splits. Nor does it land where a job of the run was cancelled beside the failures (Cancelled):
// it runs again.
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
	if c.Cancelled {
		return CauseRunsAgain, nil
	}
	return CauseLands, nil
}

// reachRule is a failed-target file's rule for which changed paths reach a target beyond its
// inputs: its global files and its packages.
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

// pkg is the package that holds p: the nearest directory above it that is a package.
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
		// A BUILD file added makes a package of its directory, which takes the directory's files
		// out of the globs of the package above it. (A removed one puts them back; the removed
		// path's own rule below already reaches the targets of that package.)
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
