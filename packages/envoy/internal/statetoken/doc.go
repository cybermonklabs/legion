// Package statetoken holds the two string rules a project's Legion state reader token is bound by,
// with no dependency on Dispatch's runtime, so the envoy-infra component that writes the binding
// and the Dispatch server that reads it share them: the form of a daemon URL (StateURL) and the
// form of DISPATCH_LEGION_STATE_TOKEN_URLS (Parse, Format).
package statetoken
