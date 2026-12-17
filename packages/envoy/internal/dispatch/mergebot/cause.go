package mergebot

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"
)

// The failed-target file (cievidence.FailedTargetsFile) is the cause reader's input (FindCause),
// one for each failed job of a CI run, uploaded as the artifact
// cievidence.FailedTargetsArtifactPrefix + "<check run id>". The attempt's jobs list supplies that
// id in each job's check_run_url (delivery.FetchedJob.CheckRunID). The zip must hold only
// cievidence.FailedTargetsName, which delivery.ReadArtifactFile reads.
//
// The producer is a step of each test leg of ci.yaml (.github/scripts/ci-leg.sh attribute), which
// runs tools/bazelci/cmd/failed-targets on the group route after a failed ordinary run, and a step
// of each native envoy-go leg (.github/scripts/native-attribute.sh), which runs it over the leg's
// go test events after a failed test step. A missing file means that the job failed outside the
// step its file may explain or before its tests ran, or that the writer failed, and it leaves the
// cause unknown.
//
// A file may explain only the targets of the step FailedTargetsStepOf names for its job, not other
// work in the job. The caller passes a file only when that step is the job's sole failed step.
// Every other failed job contributes nil, an unexplained failure, whatever artifact it uploaded.
//
// A job GitHub cancelled while another job of the run failed (the matrix's fail-fast) never ran
// its tests, so it is no failed job: it adds no entry and leaves the run explained, but it forbids
// the group to land, since the tests it held did not pass (Cause.Cancelled). Leaving and splitting
// build and test the rest again, so they need only the failed jobs explained: with every failed
// job explained, the one member the failures reach leaves, several split, and with none the group
// runs again (CauseRunsAgain) rather than landing. A cancelled job in a run where no job failed is
// an unexplained failure, a nil entry, and the group splits.
const (
	ExecutedTargetsArtifactPrefix = "bazel-executed-"
	ExecutedTargetsName           = "executed-targets.json"
	// FailedTargetsStep identifies the verdict step of a Bazel test leg, the step a failed-target
	// file may explain.
	FailedTargetsStep = "Judge this leg"
	// EnvoyGoTestStep and RaceDocsTestStep are the test steps of the native envoy-go and race-docs
	// legs (.github/workflows/ci-job-envoy-go.yaml and ci-job-envoy-go-race-docs.yaml), which run go
	// test themselves, so a failed test fails that step and no verdict step of its own.
	EnvoyGoTestStep  = "Unit test envoy Go package"
	RaceDocsTestStep = "Race-test the document service"
)

// FailedTargetsStepOf is the step whose failure job's failed-target file may explain, by the job's
// name as GitHub lists it: a native leg of ci.yaml's envoy-go or envoy-go-race-docs call, named
// "<calling job> / <called job>", its test step, and every other job FailedTargetsStep. A native
// leg holds no step of that name, and no other job runs a native test step.
func FailedTargetsStepOf(job string) string {
	switch {
	case numberedLeg(job, "envoy-go / envoy-go (leg "):
		return EnvoyGoTestStep
	case numberedLeg(job, "envoy-go-race-docs / envoy-go-race-docs (leg "):
		return RaceDocsTestStep
	}
	return FailedTargetsStep
}

// numberedLeg is whether job is prefix, a leg number and ")".
func numberedLeg(job, prefix string) bool {
	number, ok := strings.CutPrefix(job, prefix)
	if !ok {
		return false
	}
	number, ok = strings.CutSuffix(number, ")")
	return ok && number != "" && strings.Trim(number, "0123456789") == ""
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
	Keys    []string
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
// job of the run: the bytes of its artifact cievidence.FailedTargetsArtifactPrefix + "<job id>" where the job's
// one failed step is the step FailedTargetsStepOf names for it, or nil for any other failed job
// (one that failed in another step or wrote no file). The cause is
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
func FindCause(artifacts []FailedJob, members []MemberChange) Cause {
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
	for i, job := range artifacts {
		data := job.TargetsFile
		if data == nil {
			c.Unknown = fmt.Sprintf("failed job %d of the run wrote no failed-target file", i+1)
			continue
		}
		var f cievidence.FailedTargetsFile
		if err := json.Unmarshal(data, &f); err != nil {
			c.Unknown = fmt.Sprintf("failed-target file %d: %v", i+1, err)
			continue
		}
		if f.Version != cievidence.FailedTargetsVersion {
			c.Unknown = fmt.Sprintf("failed-target file %d is of version %d, and this reader reads version %d", i+1, f.Version, cievidence.FailedTargetsVersion)
			continue
		}
		if len(f.Packages) == 0 || len(f.GlobalNames) == 0 {
			c.Unknown = fmt.Sprintf("failed-target file %d names no packages or global files, so a removed or global file could reach a target unseen", i+1)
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
			ct := CauseTarget{Label: t.Label, Status: t.Status, Keys: slices.Clone(t.FailedInputKeys)}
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

func newReachRule(f cievidence.FailedTargetsFile) reachRule {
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
