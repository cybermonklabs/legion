package api

import (
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

type githubTestOptions struct {
	app                      *auth.AppConfig
	githubAPIBase            string
	resultsGitHubTokenSource githubapp.RepositoryTokenSource
	githubOAuth              *githuboauth.Client
	githubRate               *githubrate.Counter
}

func githubTestInput(options githubTestOptions) GitHubDepsInput {
	return GitHubDepsInput{
		App:                      options.app,
		GitHubAPIBase:            options.githubAPIBase,
		ResultsGitHubTokenSource: options.resultsGitHubTokenSource,
		GitHubTokenKeys:          testSigningKey,
		GitHubOAuth:              options.githubOAuth,
		GitHubRate:               options.githubRate,
	}
}
