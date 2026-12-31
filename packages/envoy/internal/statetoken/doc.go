// Package statetoken holds the two string rules a project's Legion state reader token is bound by,
// with no dependency on Dispatch's runtime: the form of a daemon URL (StateURL), which the
// envoy-infra component that writes the binding shares with the Dispatch server, and the form of
// DISPATCH_LEGION_STATE_TOKEN_URLS (Parse), which the server reads.
package statetoken
