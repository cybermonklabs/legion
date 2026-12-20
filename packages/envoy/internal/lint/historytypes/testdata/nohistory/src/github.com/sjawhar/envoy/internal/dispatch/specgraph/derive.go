// Package specgraph has no History.
package specgraph // want `^historytypes: package specgraph declares no interface History in a non-test file, so the rule reads no history$`

// Input is what a caller of Derive gives.
type Input struct{} // allowed: an input type that is no History
