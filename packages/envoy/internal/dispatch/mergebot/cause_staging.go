package mergebot

import (
	"cmp"
	"maps"
	"path"
	"slices"
)

type BaseRun struct {
	Run     int64 `json:"run"`
	Attempt int   `json:"attempt"`
}

type BaseFile struct {
	Run     int64
	Attempt int
	Build   BuildRunRef
	Job     string
	File    *FailedTargetsFile
}

type OmittedTarget struct {
	Job        string
	Label      string
	BaseRuns   []BaseRun
	BaseBuilds []BuildRunRef
}

// Comparable is whether a base run's failed-target file can show that the base already fails a
// target: it names its job and either its run and attempt or its build-service run, is a version
// 2 file that names more than targets and holds the leg's Bazel options, and reads as a cause of
// its own, with no unknown cause and no job that gave no result. So a file marked for a Bazel exit
// that gives no result (8, or a fault of the build service that no change can have caused) or for
// any other exit is not compared.
func (b BaseFile) Comparable() bool {
	if !b.validRun() || b.Job == "" || b.File == nil || b.File.Version != FailedTargetsVersion || b.File.TargetsOnly || len(b.File.BazelOptions) == 0 {
		return false
	}
	cause := FindCause([]FailedJob{{Evidence: FailedTargetEvidence{File: b.File}}}, nil)
	return cause.Unknown == "" && len(cause.NoResult) == 0
}

func validBaseFiles(base []BaseFile) []BaseFile {
	var valid []BaseFile
	for _, b := range base {
		if b.Comparable() {
			valid = append(valid, b)
		}
	}
	return valid
}

func (b BaseFile) validRun() bool {
	if b.Build.valid() {
		return b.Run == 0 && b.Attempt == 0
	}
	return b.Build == (BuildRunRef{}) && b.Run > 0 && b.Attempt > 0
}

type baseRef struct {
	run   BaseRun
	build BuildRunRef
}

type baseFailure struct {
	ref    baseRef
	status string
	parts  []string
}

func baseFailuresOf(job string, options []string, base []BaseFile) map[string][]baseFailure {
	if job == "" || len(options) == 0 {
		return nil
	}
	var failures map[string][]baseFailure
	for _, b := range base {
		if (!b.Build.valid() && b.Job != job) || !slices.Equal(b.File.BazelOptions, options) {
			continue
		}
		if failures == nil {
			failures = make(map[string][]baseFailure)
		}
		ref := baseRef{run: BaseRun{Run: b.Run, Attempt: b.Attempt}}
		if b.Build.valid() {
			ref = baseRef{build: b.Build}
		}
		for _, target := range b.File.Targets {
			if target.BuildServiceFailure() {
				continue
			}
			failures[target.Label] = append(failures[target.Label], baseFailure{ref, target.Status, target.Records})
		}
	}
	return failures
}

func compareBaseFailure(parts []string, base []baseFailure) (bool, []baseRef) {
	if len(base) == 0 {
		return false, nil
	}
	refs := make([]baseRef, len(base))
	baseline := recordCounts(base[0].parts)
	consistent := base[0].status == "FAILED"
	for i, candidate := range base {
		refs[i] = candidate.ref
		if i > 0 && (candidate.status != "FAILED" || !maps.Equal(baseline, recordCounts(candidate.parts))) {
			consistent = false
		}
	}
	if !consistent {
		return false, uniqueBaseRefs(refs)
	}
	for _, part := range parts {
		if baseline[part] == 0 {
			return false, uniqueBaseRefs(refs)
		}
		baseline[part]--
	}
	return true, uniqueBaseRefs(refs)
}

func recordCounts(parts []string) map[string]int {
	counts := make(map[string]int, len(parts))
	for _, part := range parts {
		counts[part]++
	}
	return counts
}

func uniqueBaseRefs(refs []baseRef) []baseRef {
	slices.SortFunc(refs, func(a, b baseRef) int {
		return cmp.Or(cmp.Compare(a.run.Run, b.run.Run), cmp.Compare(a.run.Attempt, b.run.Attempt),
			cmp.Compare(a.build.Staging.String(), b.build.Staging.String()), cmp.Compare(a.build.Push, b.build.Push))
	})
	return slices.Compact(refs)
}

func splitBaseRefs(refs []baseRef) ([]BaseRun, []BuildRunRef) {
	var runs []BaseRun
	var builds []BuildRunRef
	for _, ref := range refs {
		if ref.build.valid() {
			builds = append(builds, ref.build)
			continue
		}
		runs = append(runs, ref.run)
	}
	return runs, builds
}

func uniqueBaseRuns(refs []BaseRun) []BaseRun {
	slices.SortFunc(refs, func(a, b BaseRun) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Attempt, b.Attempt))
	})
	return slices.Compact(refs)
}

func uniqueBaseBuilds(refs []BuildRunRef) []BuildRunRef {
	slices.SortFunc(refs, func(a, b BuildRunRef) int {
		return cmp.Or(cmp.Compare(a.Staging.String(), b.Staging.String()), cmp.Compare(a.Push, b.Push))
	})
	return slices.Compact(refs)
}

type namedReach struct {
	files, packages, dirs map[string]bool
}

func (r reachRule) namedReach(target FailedTarget) namedReach {
	named := namedReach{files: make(map[string]bool, len(target.NamedPaths)), packages: make(map[string]bool), dirs: make(map[string]bool)}
	for _, p := range target.NamedPaths {
		named.files[p] = true
		if pkg, found := r.pkg(p); found {
			named.packages[pkg] = true
		}
		for dir := path.Dir(p); !named.dirs[dir]; dir = path.Dir(dir) {
			named.dirs[dir] = true
			if dir == "." || dir == "/" {
				break
			}
		}
	}
	return named
}

func (r reachRule) reachesNamed(member MemberChange, named namedReach) bool {
	for _, paths := range [][]string{member.Files, member.Added, member.Removed} {
		for _, p := range paths {
			if r.global(p) || named.files[p] {
				return true
			}
			if base := path.Base(p); named.dirs[path.Dir(p)] && (base == "BUILD" || base == "BUILD.bazel") {
				return true
			}
			if pkg, found := r.pkg(p); found && named.packages[pkg] {
				return true
			}
		}
	}
	return false
}
