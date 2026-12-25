package mergebot

import (
	"cmp"
	"maps"
	"path"
	"slices"
)

type BaseRun struct {
	Run     int64  `json:"run,omitempty"`
	Attempt int    `json:"attempt,omitempty"`
	Staging string `json:"staging,omitempty"`
	Push    int    `json:"push,omitempty"`
}

type BaseFile struct {
	Run     int64
	Attempt int
	Build   BuildRunRef
	Job     string
	File    *FailedTargetsFile
}

type OmittedTarget struct {
	Job      string
	Label    string
	BaseRuns []BaseRun
}

func validBaseFiles(base []BaseFile) []BaseFile {
	var valid []BaseFile
	for _, b := range base {
		if !b.validRun() || b.Job == "" || b.File == nil || b.File.Version != FailedTargetsVersion || b.File.TargetsOnly || len(b.File.BazelOptions) == 0 {
			continue
		}
		if FindCause([]FailedJob{{Evidence: FailedTargetEvidence{File: b.File}}}, nil).Unknown == "" {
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

type baseFailure struct {
	ref    BaseRun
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
		ref := BaseRun{Run: b.Run, Attempt: b.Attempt}
		if b.Build.valid() {
			ref = BaseRun{Staging: b.Build.Staging.String(), Push: b.Build.Push}
		}
		for _, target := range b.File.Targets {
			failures[target.Label] = append(failures[target.Label], baseFailure{ref, target.Status, target.Records})
		}
	}
	return failures
}

func compareBaseFailure(parts []string, base []baseFailure) (bool, []BaseRun) {
	if len(base) == 0 {
		return false, nil
	}
	refs := make([]BaseRun, len(base))
	baseline := recordCounts(base[0].parts)
	consistent := base[0].status == "FAILED"
	for i, candidate := range base {
		refs[i] = candidate.ref
		if i > 0 && (candidate.status != "FAILED" || !maps.Equal(baseline, recordCounts(candidate.parts))) {
			consistent = false
		}
	}
	if !consistent {
		return false, uniqueBaseRuns(refs)
	}
	for _, part := range parts {
		if baseline[part] == 0 {
			return false, uniqueBaseRuns(refs)
		}
		baseline[part]--
	}
	return true, uniqueBaseRuns(refs)
}

func recordCounts(parts []string) map[string]int {
	counts := make(map[string]int, len(parts))
	for _, part := range parts {
		counts[part]++
	}
	return counts
}

func uniqueBaseRuns(refs []BaseRun) []BaseRun {
	slices.SortFunc(refs, func(a, b BaseRun) int {
		return cmp.Or(cmp.Compare(a.Run, b.Run), cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.Staging, b.Staging), cmp.Compare(a.Push, b.Push))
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
