package searchkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
)

type searchProjectScope int

const (
	searchOneProject searchProjectScope = iota
	searchSeveralProjects
)

const searchFilesLeftOut searchProjectScope = 1 << 1

func (scope searchProjectScope) several() bool { return scope&searchSeveralProjects != 0 }

func (scope searchProjectScope) leavesOutFiles() bool { return scope&searchFilesLeftOut != 0 }

func (scope searchProjectScope) of(column string) string {
	if scope.several() {
		return column + " = any($2::text[])"
	}
	return "($2 = '' or " + column + " = $2)"
}

func (scope searchProjectScope) parameter() string {
	if scope.several() {
		return "$2::text[]"
	}
	return "$2::text"
}

func (scope searchProjectScope) ofReadable(column string) string {
	return scope.ofReadableBy(column, searchViewer)
}

func (scope searchProjectScope) ofReadableBy(column, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.ProjectClause(column, viewer))
}

func (scope searchProjectScope) ofOwnedReadable(column, session string) string {
	return scope.ofOwnedReadableBy(column, session, searchViewer)
}

func (scope searchProjectScope) ofOwnedReadableBy(column, session, viewer string) string {
	return scope.of(column) + " and " + searchPlanNeutral(access.OwnedRowClause(column, session, viewer))
}

const searchViewer = `(select q.viewer from q)`

func searchReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(project, searchViewer))
}

func searchJoinedReadable(project string) string {
	return searchPlanNeutral(access.ProjectClause(`(case when e.id is not null then `+project+` end)`, "q.viewer"))
}

func searchPlanNeutral(test string) string {
	return searchAccessTestMarker + `(nullif(` + test + `, false) is not null)`
}

const searchAccessTestMarker = "/* access test */ "

func searchOwnedReadable(project, session string) string {
	return searchPlanNeutral(access.OwnedRowClause(project, session, searchViewer))
}

func searchLabelReadable(label string, unlabelledPasses bool) string {
	if unlabelledPasses {
		return searchPlanNeutral(`(` + label + ` is null or ` + access.ProjectClause(label, searchViewer) + `)`)
	}
	return `(` + label + ` is not null and ` + searchPlanNeutral(access.ProjectClause(label, searchViewer)) + `)`
}
