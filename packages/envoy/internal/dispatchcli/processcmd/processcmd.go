// Package processcmd holds the dispatch commands of the closed local list that run a process or
// serve one: proxy serve, envoy-request sign, and the hidden envoy-credential, which runs as today
// for the Bash envoy until that script is gone.
package processcmd

import "github.com/sjawhar/envoy/internal/dispatchcli"

// Add registers envoy-request sign and the hidden envoy-credential.
func Add(r dispatchcli.Registrar) {
	addEnvoyRequestSign(r)
	addEnvoyCredential(r)
}
