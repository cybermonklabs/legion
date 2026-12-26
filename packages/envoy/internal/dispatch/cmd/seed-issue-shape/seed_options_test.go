package seedissueshape

import (
	"fmt"
	"slices"
	"strings"
)

var checkedProjects = []string{"SHAPEA", "SHAPEB"}

func seededProjects(value string, fallback []string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	projects := []string{}
	for _, named := range strings.Split(value, ",") {
		project := strings.TrimSpace(named)
		if !projectKeyPattern.MatchString(project) {
			return nil, fmt.Errorf("%s names the project %q, which is no project key (%s)",
				projectsEnv, project, projectKeyPattern)
		}
		if slices.Contains(projects, project) {
			return nil, fmt.Errorf("%s names the project %s twice, and each project holds one copy of the shape",
				projectsEnv, project)
		}
		projects = append(projects, project)
	}
	return projects, nil
}

func asProjectCopies(shape Shape, projects []string) []Shape {
	copies := make([]Shape, 0, len(projects))
	for _, project := range projects {
		copied := shape
		copied.Key, copied.SourcesProject = project+"-1", project
		copies = append(copies, copied)
	}
	return copies
}
