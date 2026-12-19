package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
)

// githubTestOptions holds the github module's part of testServerOptions.
type githubTestOptions struct {
	// app and githubAPIBase wire the GitHub App access-check client at a fake
	// GitHub; both nil/empty leaves the client in its "no app credentials"
	// state (every check answers ErrNoAppKey).
	app           *auth.AppConfig
	githubAPIBase string
	// githubOAuth is the GitHub App's OAuth client of the account link (DepsInput.GitHubOAuth); nil
	// is the deployment with none, which refreshes no linked account's token and revokes none.
	githubOAuth *githuboauth.Client
}

func githubTestInput(options githubTestOptions, input *DepsInput) {
	input.App = options.app
	input.GitHubAPIBase = options.githubAPIBase
	input.GitHubTokenKeys = testSigningKey
	input.GitHubOAuth = options.githubOAuth
}
