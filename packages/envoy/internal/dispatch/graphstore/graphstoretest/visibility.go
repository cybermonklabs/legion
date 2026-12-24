package graphstoretest

import (
	"errors"
	"fmt"
)

const (
	visibilityProject = "project"
	visibilityAuthor  = "author"
)

var ErrAuthorNamesNobody = errors.New(
	"this credential names nobody, so a node reserved for its author would be nobody's to read: " +
		"every holder of the deployment's shared bearer presents the same value, and two such " +
		"credentials compare as one credential, so write it project-visible or write it under a " +
		"credential that names a session, a person or a workload")

func VisibilityFor(requested string, proves bool) (string, error) {
	switch requested {
	case "", visibilityProject:
		return visibilityProject, nil
	case visibilityAuthor:
		if !proves {
			return "", ErrAuthorNamesNobody
		}
		return visibilityAuthor, nil
	}
	return "", fmt.Errorf("visibility %q is no visibility this store holds, which are %q and %q",
		requested, visibilityProject, visibilityAuthor)
}
