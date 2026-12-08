package mergebot

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
)

// The failed-target file: what the cause reader reads (FindCause), one for each failed job of a
// CI run. A job of ci.yaml's shard, browser or lint matrix runs `bazel-shards run` over its entry
// of the shard plan, one Bazel command for each configuration group. Where one failed, the job's
// step "Write each failed target and the files it reads" writes this file for the whole entry
// through `bazel-replay failed-inputs` (tools/bazelci/cmd/bazel-replay/failedinputs.go), and the
// job uploads it alone, through its identity-out check, as the artifact
// FailedTargetsArtifactPrefix + "<job id>": the job's `job.check_run_id`, which is the job's id
// in the run's jobs list (GET /repos/{owner}/{repo}/actions/runs/{run_id}/attempts/{attempt}/jobs,
// each job's "id"). So the caller finds each failed job's file by that id, never by counting, and
// a job with no such artifact wrote none (it failed outside its configuration groups, or before
// the step could run). The artifact's zip holds the one file FailedTargetsName, so the caller
// downloads it with delivery.ReadArtifactFile, which reads the one file of a zip. A job that passed
// writes none.
//
// The file covers the targets of the job's configuration groups, which the step FailedTargetsStep
// runs, and nothing else the job runs (.github/ci-notes/ci.md, "Which pull request a failed target
// names"). So the caller passes a failed job's file only where the job's one failed step, in the
// run's jobs list, is FailedTargetsStep; for any other failed job it passes nil, an unexplained
// failure, whatever artifact the job uploaded.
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
	// FailedTargetsStep is the name of the step of ci.yaml's shard, browser and lint jobs that runs
	// the entry's configuration groups, the one step a failed-target file covers.
	FailedTargetsStep = "Run this entry's configuration groups"
	// FailedTargetsVersion is the version of the file's format this reader reads. A change to
	// what a field means takes a new version, and a file of another version names no cause.
	FailedTargetsVersion = 1
)

// FailedTargetsFile is the failed-target file's JSON object. Its fields:
//
//   - version: FailedTargetsVersion.
//   - complete: true when every target the entry asked for ran to a result, so each target that
//     failed is in targets and every other target passed. Each configuration group then kept build
//     events that post every event they announce (a target the pattern expansion announced among
//     them) and hold the command's start, its finish and the stream's last event; Bazel ended
//     SUCCESS (exit 0) or TESTS_FAILED (exit 3, with a failed test named); every configured target
//     completed, and every test has a test summary of its own result, but a target skipped as
//     incompatible with the platform; no target or pattern was aborted for another reason; every
//     group's canonical command line names the same deleted packages; and each failed target's
//     inputs read and resolve to files of the checkout. A build failure stops the command, so
//     targets after it have no result: false. A missing field reads false.
//   - reason: why complete is false, in words for a person; empty when it is true.
//   - global_names, global_suffixes: the rule for a file that no graph edge reaches and whose
//     change can change every target's actions: a path whose base name is one of global_names, or
//     ends in one of global_suffixes (Bazel's own configuration, the Starlark files that define
//     rules, macros and module extensions, and the files the module extensions read). It is
//     globalFile of tools/bazelci/cmd/bazel-replay/graph.go, written out by the writer, so the rule
//     has one source.
//   - global_dirs: directories each file under which reaches every target: the workflows, which
//     set each job's flags, environment and services and are no input of any target.
//   - packages: every Bazel package of the job's checkout, as the directory, relative to the
//     workspace, that holds its BUILD or BUILD.bazel file; "" is the root package. A directory the
//     command's --deleted_packages names is no package (its files are plain files of the package
//     above it), so it is left out.
//   - targets: each failed target, in the order of the entry's configuration groups and each
//     group's sorted by label (a label two groups failed is listed for each), with label (as
//     Bazel's build events name it), status (the test summary's overall status: FAILED, TIMEOUT,
//     REMOTE_FAILURE or FAILED_TO_BUILD; FAILED_TO_BUILD also for a target that is no test and
//     failed to build) and inputs: the repository files the target reads, sorted, relative to the
//     workspace. They are the walk of tools/bazelci/cmd/bazel-replay/graph.go (Graph.Files) over
//     `bazel query 'deps(<the group's failed targets>)' --output=streamed_jsonproto` at the job's
//     checkout: each source file of the main repository in the target's transitive closure, and
//     the BUILD file of each rule of the main repository in it; each symlink those paths cross and
//     the file each ends at, and each file under a directory among them; the group's run_under
//     wrapper; and the files of the runner of every group (bazel-shards, the wrapper .bazelrc runs
//     each test under, setup-bazel and the configurations file), since a change there changes how
//     the target runs.
//
// A file of 27,000 inputs, as the whole tree of cybermonklabs/legion was in December 2026, is
// about 2 MB of a target's inputs; the caller's limit on the download bounds how many such targets
// a file can hold, and a file past it names no cause.
type FailedTargetsFile struct {
	Version        int            `json:"version"`
	Complete       bool           `json:"complete"`
	Reason         string         `json:"reason,omitempty"`
	GlobalNames    []string       `json:"global_names"`
	GlobalSuffixes []string       `json:"global_suffixes"`
	GlobalDirs     []string       `json:"global_dirs"`
	Packages       []string       `json:"packages"`
	Targets        []FailedTarget `json:"targets"`
}

// FailedTarget is one failed target of a FailedTargetsFile.
type FailedTarget struct {
	Label  string   `json:"label"`
	Status string   `json:"status"`
	Inputs []string `json:"inputs"`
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
// reaches it, ascending: none, one or several.
type CauseTarget struct {
	Label   string
	Status  string
	Members []int
}

// Cause is what the failed-target files of one failed run say of a group. Unknown says why they
// name no cause, and is empty when they do. Complete is true when every file is complete and
// every failed target names its inputs, so a failed target that no member reaches shows a failure
// that is not the group's. Targets holds each failed target of each file, in the files' order.
// Cancelled, which the reader of the run's jobs sets beside FindCause, is whether a job of the run
// was cancelled while another failed: those tests never ran, so the group cannot land on the run.
type Cause struct {
	Unknown   string
	Complete  bool
	Targets   []CauseTarget
	Cancelled bool
}

// FindCause reads the failed-target file of each failed job of a run of the group's commit, and
// finds which members' changes reach each failed target. artifacts holds one entry for each failed
// job of the run: the bytes of its artifact FailedTargetsArtifactPrefix + "<job id>" where the job's
// one failed step is FailedTargetsStep, or nil for any other failed job (a job that runs no
// configuration group, one that failed in another step, or one that wrote no file). The cause is
// unknown, and the group splits, when artifacts is empty (with no build graph no test has inputs to
// read), when an entry is nil or no file this reader reads, and when the files name no failed
// target, since the run then failed outside them.
//
// Unread member changes make the cause unknown. A known member's change reaches a failed
// target when a path it touches is a global file (global_names and global_suffixes) or lies
// under global_dirs; when a path it touches is one of the target's inputs; when a path it removes lies
// under a package (the nearest directory above it that the file's packages name) whose BUILD or
// BUILD.bazel file the target reads, since a glob of that package could have read the removed
// file, and only that package's globs could; and when a BUILD or BUILD.bazel file it adds makes a
// package below one whose BUILD file the target reads, since the new package takes its files out
// of that package's globs.
func FindCause(artifacts [][]byte, members []MemberChange) Cause {
	c := Cause{Complete: true}
	for _, member := range members {
		if member.Truncated {
			c.Unknown = fmt.Sprintf("the changes of member #%d are truncated or unavailable at the tested head", member.Number)
			break
		}
	}
	if len(artifacts) == 0 {
		return Cause{Unknown: "the run has no failed-target file, so no build graph names the inputs of its failed targets"}
	}
	for i, data := range artifacts {
		if data == nil {
			c.Unknown = fmt.Sprintf("failed job %d of the run wrote no failed-target file", i+1)
			continue
		}
		var f FailedTargetsFile
		if err := json.Unmarshal(data, &f); err != nil {
			c.Unknown = fmt.Sprintf("failed-target file %d: %v", i+1, err)
			continue
		}
		if f.Version != FailedTargetsVersion {
			c.Unknown = fmt.Sprintf("failed-target file %d is of version %d, and this reader reads version %d", i+1, f.Version, FailedTargetsVersion)
			continue
		}
		if len(f.Packages) == 0 || len(f.GlobalNames) == 0 || len(f.GlobalDirs) == 0 {
			c.Unknown = fmt.Sprintf("failed-target file %d names no packages, global files or global directories, so a removed or global file could reach a target unseen", i+1)
			continue
		}
		if len(f.Targets) == 0 {
			c.Unknown = fmt.Sprintf("failed-target file %d names no failed target for its failed job", i+1)
			continue
		}
		c.Complete = c.Complete && f.Complete
		rule := newReachRule(f)
		for _, t := range f.Targets {
			if len(t.Inputs) == 0 {
				// Every rule reads its own BUILD file, so a target with no inputs is one whose
				// inputs the writer could not read: it cannot show that no member reaches it.
				c.Complete = false
			}
			inputs := make(map[string]bool, len(t.Inputs))
			for _, p := range t.Inputs {
				inputs[p] = true
			}
			ct := CauseTarget{Label: t.Label, Status: t.Status}
			for _, m := range members {
				if rule.reaches(m, inputs) {
					ct.Members = append(ct.Members, m.Number)
				}
			}
			slices.Sort(ct.Members)
			ct.Members = slices.Compact(ct.Members)
			c.Targets = append(c.Targets, ct)
		}
	}
	if len(c.Targets) == 0 && c.Unknown == "" {
		return Cause{Unknown: "the failed-target files name no failed target, so the run failed outside them"}
	}
	return c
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

func newReachRule(f FailedTargetsFile) reachRule {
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
