// Package linktest links the static archive of the lakebuild fixture's Lean package into a Go test
// through cgo. Only the leanlink build tag, with cgo on, compiles its cgo (answer.go), whose
// headers and archives come from the lake_library target in its cdeps.
package linktest
