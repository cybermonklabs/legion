package api

import (
	"errors"
	"net/http"
)

const GitHubAppUnconfigured = "GITHUB_APP_UNCONFIGURED"

var errNoAppKey = errors.New("Dispatch has no app key configured")

func getAppInstallation(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, GitHubAppUnconfigured, errNoAppKey.Error())                                  // allowed: Dispatch-authored sentinel at the allowed site
	writeHandlerError(w, r, &apiError{code: GitHubAppUnconfigured, message: errNoAppKey.Error()}) // allowed: a literal names its code in its code field
	refused := &apiError{code: GitHubAppUnconfigured, message: "fixed"}
	refused.message = errNoAppKey.Error() // allowed: the literal that defines refused names its code
	writeHandlerError(w, r, refused)
}

func unrelatedInstallation(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, r, GitHubAppUnconfigured, err.Error())                                  // want `error text in a refusal message`
	writeHandlerError(w, r, &apiError{code: GitHubAppUnconfigured, message: err.Error()}) // want `error text in a refusal message`
}
