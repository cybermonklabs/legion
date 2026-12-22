package api

import (
	"net/http"
	"strings"
)

// namesAStoredObject reports whether the wildcard of route's path names a row Dispatch stores,
// whose absence the route answers with that object's 404 (decision 11): every wildcard but a
// {session_id} (ruling A), the {owner}/{repo} of the app-installation and forward-merge reads
// (ruling A), of the snippet read and of a PUT that creates the repository row, the {id} of a
// plan's PUT, which creates the plan whatever id it names (a plan write names its whole identity,
// so no plan is missing to it), the key below the issue of an attestation's PUT, which creates the
// attestation whatever key it names for the same reason, and a mark's {kind}. The snippet read
// answers a repository no project of the reader's names 200 with no snippet, as it answers every
// link it draws no lines of, so that no answer tells a reader which repositories Dispatch's
// projects name (github_snippet.go).
// The {id} of a deploy run names a run Dispatch mirrors from the deployment's deploy repository,
// which answers DEPLOY_RUN_NOT_FOUND where Dispatch holds none (R7).
func namesAStoredObject(route apiRoute, wildcard string) bool {
	switch {
	case wildcard == "session_id":
		return false
	case (wildcard == "owner" || wildcard == "repo") && (strings.HasSuffix(route.Pattern, "/app-installation") ||
		strings.HasSuffix(route.Pattern, "/forward-merge") || strings.HasSuffix(route.Pattern, "/snippet") ||
		route.Method == http.MethodPut):
		return false
	case wildcard == "id" && route.Method == http.MethodPut && strings.HasSuffix(route.Pattern, "/plans/{id}"):
		return false
	case wildcard != "key" && route.Method == http.MethodPut && strings.Contains(route.Pattern, "/attestations/{generation}/"):
		return false
	case wildcard == "kind" && strings.Contains(route.Pattern, "/marks/{kind}/{id}"):
		return false
	// A project's list names a person by email whether or not Dispatch holds them yet: the PUT names
	// one who has never signed in, and the DELETE of one the list does not name changes nothing.
	case wildcard == "email" && strings.HasSuffix(route.Pattern, "/access/persons/{email}"):
		return false
	}
	return true
}
