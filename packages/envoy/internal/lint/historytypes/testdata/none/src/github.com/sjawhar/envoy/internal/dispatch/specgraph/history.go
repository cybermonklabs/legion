// Package specgraph has a History no type implements.
package specgraph

// History is the paths whose content differs between the trees of two commits.
type History interface { // want `^historytypes: no exported type of the package implements History, so the rule reads none$`
	Changed(from, to string) (paths []string, ok bool, err error)
}

// Input is what a caller of Derive gives.
type Input struct{} // allowed: an input type that is no History
