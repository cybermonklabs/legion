package api

import "github.com/sjawhar/envoy/internal/metrics"

type serverGitHubState struct {
	githubSnippets           gitHubSnippetFiles
	gitHubSnippetWaitSeconds *metrics.FixedHistogram
}
