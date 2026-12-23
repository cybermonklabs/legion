// Package model holds the acting person.
package model

// Actor is the person or session a request acts for.
type Actor struct {
	Kind, ID string
}

// Viewer is the request's resolved access.
type Viewer struct{}
