package api

import (
	"errors"
	"net/http"
)

const GitHubAppUnconfigured = "GITHUB_APP_UNCONFIGURED"

var errNoAppKey = errors.New("Dispatch has no app key configured")

func getAppInstallation(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, GitHubAppUnconfigured, errNoAppKey.Error()) // allowed: Dispatch-authored sentinel at the allowed site
}

func unrelatedInstallation(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, r, GitHubAppUnconfigured, err.Error()) // want `error text in a refusal message`
}
