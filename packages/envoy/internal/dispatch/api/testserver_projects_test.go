package api

// projectsTestOptions holds the projects module's part of testServerOptions.
type projectsTestOptions struct {
	// projectRepositoryReaders is Deps.ProjectRepositoryReaders; none refuses every caller of the
	// project repositories read.
	projectRepositoryReaders []ServiceSubject
}

func projectsTestInput(options projectsTestOptions, input *DepsInput) {
	input.ProjectRepositoryReaders = options.projectRepositoryReaders
}
