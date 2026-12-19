// Package model stands in for the server's stored rows.
package model

type Issue struct {
	Key    string
	Closed bool
	Labels []string
}

type Artifact struct {
	ID       string
	IssueKey *string
}

type Viewer struct {
	All  bool
	Sees []string
}
