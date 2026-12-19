package api

// serverGitHubState holds the github module's part of server.
type serverGitHubState struct {
	// githubSnippets keeps the files the snippet route (github_snippet.go) reads of GitHub, by
	// repository, commit and path, and shares its reads in flight, for the life of the process.
	githubSnippets gitHubSnippetFiles
}
