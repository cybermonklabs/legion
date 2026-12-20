package api

type projectsTestOptions struct {
	// projectRepositoryReaders is Deps.ProjectRepositoryReaders; none refuses every caller of the
	// project repositories read.
	projectRepositoryReaders []ServiceSubject
}

func projectsTestInput(options projectsTestOptions) ProjectsDepsInput {
	return ProjectsDepsInput{ProjectRepositoryReaders: options.projectRepositoryReaders}
}
