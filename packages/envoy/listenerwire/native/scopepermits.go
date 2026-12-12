package native

import (
	"slices"
	"strings"
)

// ScopePermits reports whether a token of scope, readOnly, approveOnly and projects permits a copy
// whose origin is project originProject, "" for a copy of no project, on subject originSubject,
// with that project's visibility originVisibility. The TypeScript twin is scopePermits in
// packages/contracts/src/envoy-native-token.ts, and fixtures/envoy-native/scope-permits.json holds
// both to the same answers.
//
//   - A read-only or approve-only token permits nothing, and so do the scopes ProjectScopeNone,
//     ProjectScopeResults, ProjectScopeReadNone, ProjectScopeReadNamed and ProjectScopeReadPerson
//     and a scope that is no ProjectScope* word, a copy of no project included. No Envoy verifier
//     accepts such a token as a session's, so one that reaches the predicate anyway opens nothing.
//   - ProjectScopePerson, ProjectScopeConsented and ProjectScopeNamed permit a copy of no project
//     and a copy of a project in projects, so ProjectScopeNamed with no project permits only the
//     first.
//   - ProjectScopePublic permits those too, and a copy of a project outside projects whose
//     visibility is ProjectVisibilityPublic. A private or unknown visibility permits nothing
//     beyond projects.
//
// A copy of no project whose subject is in the GitHub family (notifications.github.) is not
// permitted: a GitHub copy's repository authority is a check its caller keeps, which calls this
// predicate with each project the authority in force names and that project's visibility. Every
// other copy of no project is direct mail. projects may be in any order.
func ScopePermits(scope string, readOnly bool, approveOnly bool, projects []string, originProject string, originSubject string, originVisibility ProjectVisibility) bool {
	if readOnly || approveOnly {
		return false
	}
	switch scope {
	case ProjectScopePerson, ProjectScopeConsented, ProjectScopeNamed, ProjectScopePublic:
	default:
		return false
	}
	if originProject == "" {
		return !strings.HasPrefix(originSubject, githubTopicPrefix)
	}
	return slices.Contains(projects, originProject) || (scope == ProjectScopePublic && originVisibility == ProjectVisibilityPublic)
}

// ScopePermits is ScopePermits of a's Scope, ReadOnly, ApproveOnly and Projects.
func (a TokenAnswer) ScopePermits(originProject, originSubject string, originVisibility ProjectVisibility) bool {
	return ScopePermits(a.Scope, a.ReadOnly, a.ApproveOnly, a.Projects, originProject, originSubject, originVisibility)
}
