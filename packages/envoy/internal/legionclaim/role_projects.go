package legionclaim

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// RoleProjects lists each project that the name of a role gives, once: before the dot of a claim key, after
// legion-, and as the project of the issue in a worker's name. It reads the name alone, so a project in it need
// not exist.
func RoleProjects(claim string) []string {
	project, role := contracts.ParseRoleClaimKey(claim)
	named := []string{project, contracts.RoleProject(role)}
	if _, issue, _, worker := CutClaimToken(role); worker {
		if project, valid := contracts.IssueProject(issue); valid {
			named = append(named, project)
		}
	}
	return slices.Compact(slices.DeleteFunc(named, func(project string) bool { return project == contracts.NoProject }))
}
